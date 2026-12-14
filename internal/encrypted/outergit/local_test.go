package outergit

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ontopix/engram/internal/gitraw"
)

// The only adapter in this experiment uses local plumbing, a disposable
// receiver, and no URLs. Capture the actual pack even on receiver rejection.
type receiver struct {
	*bare
	Binding
	identity    os.FileInfo
	mu          sync.Mutex
	packs       []string
	afterPack   func(Update) error
	afterUpdate func(Update) error
}

func fixture(t *testing.T, format gitraw.ObjectFormat) (Client, *receiver) {
	t.Helper()
	r, err := newBare(t.Context(), format)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.close(); err != nil {
			t.Error(err)
		}
	})
	info, err := os.Lstat(r.root)
	if err != nil {
		t.Fatal(err)
	}
	b := Binding{Destination: sha256.Sum256([]byte(r.root)), Ref: "refs/heads/synthetic/one", Format: format}
	dst := &receiver{bare: r, Binding: b, identity: info}
	return Client{b, dst, verifyFixture}, dst
}

func (r *receiver) bound(b Binding) bool {
	info, err := os.Lstat(r.root)
	return err == nil && b == r.Binding && os.SameFile(info, r.identity)
}

func (r *receiver) Advertise(ctx context.Context, b Binding) (Advertisement, error) {
	if !r.bound(b) {
		return Advertisement{}, errPrivate
	}
	out, err := r.run(ctx, nil, 4096, "for-each-ref", "--format=%(objectname)%09%(refname)%(symref)")
	if err != nil {
		return Advertisement{}, err
	}
	a := Advertisement{Binding: r.Binding, Refs: string(out)}
	if len(out) == 0 {
		ids, err := r.run(ctx, nil, maxObjects*65, "cat-file", "--batch-all-objects", "--batch-check=%(objectname)")
		if err != nil {
			return Advertisement{}, err
		}
		head, err := r.run(ctx, nil, 128, "symbolic-ref", "HEAD")
		a.VerifiedEmpty = err == nil && string(head) == "refs/heads/unused\n" && len(ids) == 0
	}
	return a, nil
}

func (r *receiver) Objects(ctx context.Context, b Binding, tip string) (io.ReadCloser, error) {
	if !r.bound(b) || !validID(b.Format, tip) {
		return nil, errPrivate
	}
	ids, err := r.run(ctx, nil, maxObjects*65, "rev-list", "--objects", "--no-object-names", tip, "--")
	if err != nil {
		return nil, err
	}
	data, err := r.run(ctx, bytes.NewReader(ids), maxFrames, "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (r *receiver) CompareAndSwap(ctx context.Context, u Update, pack io.Reader) (LocalResult, error) {
	local := LocalResult{Closed: true}
	if !r.bound(u.Binding) {
		return local, errPrivate
	}
	// The receiver can retain this pack before *any* ref check succeeds.
	out, err := r.run(ctx, pack, 128, "index-pack", "--strict", "--stdin")
	if err != nil {
		return local, err
	}
	id := strings.TrimSpace(strings.TrimPrefix(string(out), "pack\t"))
	if !validID(r.Format, id) {
		return local, errPrivate
	}
	r.mu.Lock()
	r.packs = append(r.packs, id)
	r.mu.Unlock()
	if r.afterPack != nil {
		if err := r.afterPack(u); err != nil {
			return local, err
		}
	}
	expected := u.Expected
	if expected == "" {
		expected = strings.Repeat("0", r.Format.HexWidth())
	}
	if !r.bound(u.Binding) {
		return local, errPrivate
	}
	cmd := r.command(ctx, "update-ref", "--no-deref", u.Ref, u.Tip, expected)
	if err := cmd.Start(); err != nil {
		return local, err
	}
	local.CASAttempted = true
	if err := cmd.Wait(); err != nil {
		return local, err
	}
	if r.afterUpdate != nil {
		return local, r.afterUpdate(u)
	}
	return local, nil
}

func (r *receiver) must(t *testing.T, input string, args ...string) string {
	t.Helper()
	out, err := r.run(t.Context(), strings.NewReader(input), maxFrames, args...)
	if err != nil {
		t.Fatal(args[0], err)
	}
	return string(out)
}

// Inspect every decompressed object listed by the actual pack index,
// independently of the ref, success, and reachability on the receiver.
func (r *receiver) inventory(t *testing.T, n int) objectSet {
	t.Helper()
	idx := filepath.Join("objects", "pack", "pack-"+r.packs[n]+".idx")
	listing := r.must(t, "", "verify-pack", "-v", idx)
	var ids strings.Builder
	for line := range strings.SplitSeq(listing, "\n") {
		id, _, _ := strings.Cut(line, " ")
		if validID(r.Format, id) {
			ids.WriteString(id + "\n")
		}
	}
	raw := r.must(t, ids.String(), "cat-file", "--batch")
	s, err := readObjects(t.Context(), r.Format, strings.NewReader(raw))
	if err != nil || len(s) == 0 {
		t.Fatalf("pack inventory: %v", err)
	}
	return s
}

func (r *receiver) all(t *testing.T) objectSet {
	t.Helper()
	raw := r.must(t, "", "cat-file", "--batch-all-objects", "--batch")
	s, err := readObjects(t.Context(), r.Format, strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

var errPrivate = errors.New("SYNTHETIC-PRIVATE-DIAGNOSTIC")

// Synthetic opaque signed bytes, deliberately outside the wire grammar. No
// identity provider, actual keys, encryption or membership policy is used.
func syntheticSigner(kind Kind) ed25519.PrivateKey {
	role := "fixture admin"
	if kind == Data {
		role = "fixture writer"
	}
	seed := sha256.Sum256([]byte(role))
	return ed25519.NewKeyFromSeed(seed[:])
}

func digest(files map[string][]byte) []byte {
	h := sha256.New()
	for _, path := range slices.Sorted(maps.Keys(files)) {
		fmt.Fprintf(h, "%s %d %x\n", path, len(files[path]), sha256.Sum256(files[path]))
	}
	return h.Sum(nil)
}

func signed(kind Kind, parent string, files map[string][]byte) Envelope {
	record := []byte(fmt.Sprintf("synthetic %s %s %x\n", kind, parent, digest(files)))
	if kind == Authorize {
		files = nil // commit only the target digest
	}
	return Envelope{kind, record, ed25519.Sign(syntheticSigner(kind), record), files}
}

func controls(label string) map[string][]byte {
	return map[string][]byte{"access.age": []byte("directory-" + label), "keys.age": []byte("ring-" + label)}
}

func data(parent, label string) Envelope {
	return signed(Data, parent, map[string][]byte{"parts/00000000": []byte("package-" + label)})
}

func verifyFixture(ctx context.Context, _ Binding, line []Entry) error {
	var previous Entry
	for _, e := range line {
		if err := verifyFixtureEntry(previous, e); err != nil {
			return err
		}
		previous = e
	}
	return ctx.Err()
}

func verifyFixtureEntry(previous, e Entry) error {
	key := syntheticSigner(e.Kind).Public().(ed25519.PublicKey)
	if previous.ID != e.Parent || !ed25519.Verify(key, e.Record, e.Signature) ||
		!bytes.HasPrefix(e.Record, []byte(fmt.Sprintf("synthetic %s %s ", e.Kind, e.Parent))) {
		return errPrivate
	}
	if e.Kind != Authorize && !bytes.Equal(e.Record, signed(e.Kind, e.Parent, e.Payloads).Record) {
		return errPrivate
	}
	if e.Kind == Policy && !bytes.Equal(previous.Record, signed(Authorize, previous.Parent, e.Payloads).Record) {
		return errPrivate
	}
	return nil
}

func allow(ctx context.Context, _ Update) error { return ctx.Err() }

func create(t *testing.T, c Client) Evidence {
	t.Helper()
	a, err := c.Create(t.Context(), signed(Authorize, "", controls("one")), allow)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func pair(t *testing.T, c Client, a string) (Envelope, Envelope) {
	t.Helper()
	p := signed(Policy, a, controls("one"))
	id, err := CommitID(c.Format, a, p)
	if err != nil {
		t.Fatal(err)
	}
	return p, data(id, "one")
}

func genesis(t *testing.T, c Client) Evidence {
	t.Helper()
	a := create(t, c)
	p, d := pair(t, c, a.Tip)
	u, err := c.Advance(t.Context(), a.Tip, allow, p, d)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
