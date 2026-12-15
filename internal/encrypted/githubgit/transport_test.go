//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package githubgit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/gitraw"
)

const testURL = "git@github.com:synthetic-owner/outer.git"

func binding() outergit.Binding {
	return outergit.Binding{Destination: sha256.Sum256([]byte(testURL)), Ref: "refs/heads/main", Format: gitraw.SHA1}
}

// Replace only the SSH process with the two Git services on a disposable
// bare. All packet parsing, pack processing and CAS handling are unchanged.
type remote string

func fixture(t *testing.T) remote {
	t.Helper()
	r := remote(t.TempDir())
	r.git(t, nil, "init", "--quiet", "--bare", "--template=", "--object-format=sha1", "--initial-branch=main", ".")
	return r
}

func (r remote) git(t *testing.T, data []byte, args ...string) []byte {
	t.Helper()
	cmd := gitCommand(t.Context(), string(r), args...)
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s failed: %v", args[0], err)
	}
	return out
}

func (r remote) command(ctx context.Context, verb string) (*exec.Cmd, error) {
	switch verb {
	case "upload-pack", "receive-pack":
		return gitCommand(ctx, string(r), verb, "."), nil
	}
	return nil, outergit.ErrInvalid
}

func (r remote) transport(create bool) *transport {
	tr := &transport{binding: binding(), command: r.command}
	tr.creation.Store(create)
	return tr
}

func client(tr outergit.Transport) outergit.Client {
	return outergit.Client{Binding: binding(), Transport: tr, Verify: func(ctx context.Context, _ outergit.Binding, line []outergit.Entry) error {
		for _, e := range line {
			if !reflect.DeepEqual(e.Envelope, envelope(e.Kind, string(e.Record))) {
				return outergit.ErrUnverified
			}
		}
		return ctx.Err()
	}}
}

func envelope(kind outergit.Kind, label string) outergit.Envelope {
	e := outergit.Envelope{Kind: kind, Record: []byte(label), Signature: bytes.Repeat([]byte{label[0]}, 64), Payloads: map[string][]byte{}}
	switch kind {
	case outergit.Policy:
		e.Payloads["access.age"] = []byte("opaque-access-" + label)
		e.Payloads["keys.age"] = []byte("opaque-keys-" + label)
	case outergit.Data:
		e.Payloads["parts/00000000"] = []byte(strings.Repeat("opaque-", 500) + label)
	}
	return e
}

func allow(ctx context.Context, _ outergit.Update) error { return ctx.Err() }

func create(t *testing.T, c outergit.Client) outergit.Evidence {
	t.Helper()
	a, err := c.Create(t.Context(), envelope(outergit.Authorize, "A1"), allow)
	if err != nil || !a.ExactReadback || !a.Local.CASAttempted || !a.Local.Closed || a.Expected != "" {
		t.Fatalf("create: %v, local %+v", err, a.Local)
	}
	return a
}

func pair(t *testing.T, c outergit.Client, a outergit.Evidence) outergit.Evidence {
	t.Helper()
	p, d := envelope(outergit.Policy, "P1"), envelope(outergit.Data, "D1")
	id, err := outergit.CommitID(c.Format, a.Tip, p)
	if err != nil {
		t.Fatal(err)
	}
	g, err := c.Advance(t.Context(), a.Tip, allow, p, d)
	if err != nil || !g.ExactReadback || !g.PairAttempted() || g.Intermediate != id || g.Expected != a.Tip {
		t.Fatalf("pair: %v, local %+v", err, g.Local)
	}
	return g
}

func TestRoundTrip(t *testing.T) {
	ctx := t.Context()
	r := fixture(t)
	tr := r.transport(true)
	c := client(tr)
	ad, err := tr.Advertise(ctx, c.Binding)
	if err != nil || !ad.VerifiedEmpty || ad.Binding != c.Binding || ad.Refs != "" {
		t.Fatal("empty", err)
	}
	a := create(t, c)
	if files := string(r.git(t, nil, "ls-tree", "-r", "--name-only", a.Tip)); files != "record\nsignature\n" {
		t.Fatal("A1 files")
	}
	if objects := bytes.Count(r.git(t, nil, "cat-file", "--batch-all-objects", "--batch-check"), []byte("\n")); objects != 4 {
		t.Fatal("extra authorization objects", objects)
	}
	if tip, err := client(r.transport(false)).Observe(ctx, a.Tip); err != nil || tip != a.Tip {
		t.Fatal("A1 read", err)
	}
	g := pair(t, c, a)
	d, err := c.Advance(ctx, g.Tip, allow, envelope(outergit.Data, "D2"))
	if err != nil || !d.ExactReadback || d.Intermediate != "" || d.Expected != g.Tip {
		t.Fatal("D2", err)
	}
	if refs := string(r.git(t, nil, "for-each-ref", "--format=%(objectname)%09%(refname)")); refs != d.Tip+"\t"+c.Ref+"\n" {
		t.Fatal("wrong inventory")
	}
	if out := r.git(t, nil, "fsck", "--strict", "--no-reflogs", "--unreachable"); len(out) != 0 {
		t.Fatal("unreachable objects")
	}
	// Repack to exercise server-side deltas and reuse of identical blobs.
	r.git(t, nil, "repack", "-adf")
	var ids []string
	tip, err := client(r.transport(false)).Receive(ctx, a.Tip, func(_ context.Context, b outergit.Binding, floor string) (outergit.Step, error) {
		if b != c.Binding || floor != a.Tip {
			t.Fatal("wrong receive floor")
		}
		return func(_ context.Context, e outergit.Entry) error { ids = append(ids, e.ID); return nil }, nil
	})
	if err != nil || tip != d.Tip || !reflect.DeepEqual(ids, []string{a.Tip, g.Intermediate, g.Tip, d.Tip}) {
		t.Fatal("receive", err)
	}
	if _, err := tr.Objects(ctx, c.Binding, a.Tip); !errors.Is(err, outergit.ErrChanged) {
		t.Fatal("old tip served", err)
	}
	if _, err := client(r.transport(true)).Create(ctx, envelope(outergit.Authorize, "Anew"), allow); err == nil {
		t.Fatal("replaced existing destination")
	}
	r.git(t, nil, "update-ref", "-d", c.Ref, d.Tip)
	if ad, err := tr.Advertise(ctx, c.Binding); err == nil || ad.VerifiedEmpty {
		t.Fatal("recreated deleted destination")
	}
}

func TestStreamClosure(t *testing.T) {
	r := fixture(t)
	tr := r.transport(true)
	a := create(t, client(tr))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s, err := tr.Objects(ctx, binding(), a.Tip)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := s.Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation")
	}
	if s.Close() != nil || s.Close() != nil {
		t.Fatal("close")
	}
	if _, err := s.Read(make([]byte, 1)); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("read after close")
	}
}

func TestOneWinner(t *testing.T) {
	r := fixture(t)
	c := client(r.transport(true))
	g := pair(t, c, create(t, c))
	// Let each contender independently observe and prepare the same old
	// tip before either is allowed to start the conditional operation.
	ready := make(chan struct{}, 2)
	start := make(chan struct{})
	type outcome struct {
		e   outergit.Evidence
		err error
	}
	done := make(chan outcome, 2)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for _, name := range []string{"left", "right"} {
		go func() {
			tr := r.transport(false)
			tr.command = func(ctx context.Context, verb string) (*exec.Cmd, error) {
				if verb == "receive-pack" {
					ready <- struct{}{}
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-start:
					}
				}
				return r.command(ctx, verb)
			}
			e, err := client(tr).Advance(ctx, g.Tip, allow, envelope(outergit.Data, name))
			done <- outcome{e, err}
		}()
	}
	for range 2 {
		select {
		case <-ctx.Done():
			t.Fatal("writers did not reach CAS")
		case <-ready:
		}
	}
	close(start)
	var winner string
	for range 2 {
		o := <-done
		if !o.e.Local.Closed || o.e.Dispatch != outergit.TransferPossible {
			t.Fatal("missing local evidence")
		}
		if o.err == nil {
			if winner != "" || !o.e.ExactReadback || !o.e.Local.CASAttempted {
				t.Fatal("two winners or unconfirmed update")
			}
			winner = o.e.Tip
		} else if !errors.Is(o.err, outergit.ErrUncertain) || o.e.ExactReadback {
			t.Fatal("lost race treated as safe", o.err)
		}
	}
	if tip, err := c.Observe(ctx, g.Tip); err != nil || winner == "" || tip != winner {
		t.Fatal("wrong winner", err)
	}
}

func TestExtraRefAndChangedBinding(t *testing.T) {
	ctx := t.Context()
	r := fixture(t)
	tr := r.transport(true)
	c := client(tr)
	if ad, err := r.transport(false).Advertise(ctx, c.Binding); err == nil || ad.VerifiedEmpty {
		t.Fatal("unattested creation")
	}
	a := create(t, c)
	r.git(t, nil, "update-ref", "refs/tags/extra", a.Tip)
	if _, err := tr.Advertise(ctx, c.Binding); err == nil {
		t.Fatal("extra tag accepted")
	}
	if _, err := tr.Objects(ctx, c.Binding, a.Tip); err == nil {
		t.Fatal("read from unexpected inventory")
	}
	tr.command = func(context.Context, string) (*exec.Cmd, error) {
		t.Fatal("started service on invalid input")
		return nil, nil
	}
	b := c.Binding
	b.Destination[0] ^= 1
	if _, err := tr.Advertise(ctx, b); !errors.Is(err, outergit.ErrChanged) {
		t.Fatal("different destination")
	}
	b = c.Binding
	b.Ref = "refs/heads/another"
	if _, err := tr.Objects(ctx, b, a.Tip); !errors.Is(err, outergit.ErrChanged) {
		t.Fatal("different branch")
	}
	b = c.Binding
	b.Format = gitraw.SHA256
	if res, err := tr.CompareAndSwap(ctx, outergit.Update{Binding: b}, nil); !errors.Is(err, outergit.ErrChanged) || res.CASAttempted {
		t.Fatal("different format")
	}
	if _, err := tr.Objects(ctx, c.Binding, zeroID); !errors.Is(err, outergit.ErrInvalid) {
		t.Fatal("zero ID")
	}
	if _, err := tr.CompareAndSwap(ctx, a.Update, strings.NewReader("unbounded")); !errors.Is(err, outergit.ErrUnavailable) {
		t.Fatal("unbounded handoff")
	}
}

func TestReceiveKeepsRestrictionBeforeBadSuffix(t *testing.T) {
	ctx := t.Context()
	r := fixture(t)
	c := client(r.transport(true))
	g := pair(t, c, create(t, c))
	a, err := c.Advance(ctx, g.Tip, allow, envelope(outergit.Authorize, "A2"))
	if err != nil {
		t.Fatal(err)
	}
	// Bypass publication to append data directly after A2. The raw
	// closure is intact but the line violates the activation rules.
	raw := r.git(t, nil, "cat-file", "commit", g.Tip)
	raw = bytes.Replace(raw, []byte("parent "+g.Intermediate), []byte("parent "+a.Tip), 1)
	bad := strings.TrimSpace(string(r.git(t, raw, "hash-object", "-w", "-t", "commit", "--stdin")))
	r.git(t, nil, "update-ref", c.Ref, bad, a.Tip)
	held := false
	tip, err := client(r.transport(false)).Receive(ctx, g.Tip, func(_ context.Context, _ outergit.Binding, _ string) (outergit.Step, error) {
		return func(_ context.Context, e outergit.Entry) error {
			if e.ID == a.Tip && e.Kind == outergit.Authorize {
				held = true
			}
			return nil
		}, nil
	})
	if tip != "" || err == nil || !held {
		t.Fatal("lost earlier restriction or accepted illegal line", err)
	}
}

// Use the real smart v0 exchange and pack decoder, substituting only a
// disposable local service for the SSH channel. Crypto is tested separately.
func TestScopedPublicationUnits(t *testing.T) {
	ctx := t.Context()
	r := fixture(t)
	c := client(r.transport(true))
	scoped := func(label string) outergit.Envelope {
		return envelope(outergit.Data, outergit.ScopedProfile+"\n"+label)
	}
	first, err := c.Create(ctx, scoped("genesis"), allow)
	if err != nil || !first.ExactReadback || first.Intermediate != "" {
		t.Fatal("genesis", err)
	}
	c = client(r.transport(false))
	second, err := c.Advance(ctx, first.Tip, allow, scoped("second"))
	if err != nil || !second.ExactReadback || second.Expected != first.Tip {
		t.Fatal("advance", err)
	}
	denied := func(context.Context, outergit.Update) error { t.Fatal("crossed dispatch boundary"); return nil }
	if _, err = c.Advance(ctx, first.Tip, denied, scoped("stale")); err == nil {
		t.Fatal("accepted stale parent")
	}
	if _, err = c.Advance(ctx, second.Tip, denied, envelope(outergit.Data, "legacy")); err == nil {
		t.Fatal("accepted mixed formats")
	}
	if id, err := c.Observe(ctx, first.Tip); err != nil || id != second.Tip {
		t.Fatal("readback", err)
	}
}

// Use Git's real smart services. The only replacement is the SSH process.
func TestScopedIncrementalSessions(t *testing.T) {
	ctx := t.Context()
	r := fixture(t)
	tr := r.transport(true)
	var reads, writes int
	tr.command = func(ctx context.Context, verb string) (*exec.Cmd, error) {
		if verb == "upload-pack" {
			reads++
		} else {
			writes++
		}
		return r.command(ctx, verb)
	}
	c := client(tr)
	scoped := func(name string) outergit.Envelope { return envelope(outergit.Data, outergit.ScopedProfile+"\n"+name) }
	_, base, err := c.PublishScoped(ctx, nil, scoped("genesis"), allow)
	if err != nil {
		t.Fatal(err)
	}
	reads, writes = 0, 0
	got, err := c.ObserveScoped(ctx, base.Tip(), base)
	if err != nil || got != base || reads != 1 || writes != 0 {
		t.Fatal("warm observation", reads, writes, err)
	}
	for i, name := range []string{"second", "third", "fourth"} {
		ev, next, err := c.PublishScoped(ctx, base, scoped(name), allow)
		if err != nil || !ev.ExactReadback || next.Tip() != ev.Tip || len(next.Entries()) != i+2 || reads != 3 || writes != 1 {
			t.Fatal("increment", i, reads, writes, err)
		}
		if ev, _, err := c.PublishScoped(ctx, base, scoped("stale"), func(context.Context, outergit.Update) error { t.Fatal("stale preparation"); return nil }); !errors.Is(err, outergit.ErrChanged) || !errors.Is(err, outergit.ErrMoved) ||
			ev.Dispatch != outergit.BeforeHandoff || ev.Local.CASAttempted || !ev.Local.Closed || writes != 2 || reads != 3 {
			t.Fatal("stale parent", ev, err)
		}
		reads, writes = 0, 0
		fresh, err := c.ObserveScoped(ctx, base.Tip(), base)
		if err != nil || fresh.Tip() != ev.Tip || reads != 2 || writes != 0 {
			t.Fatal("read suffix", reads, writes, err)
		}
		base = next
		reads = 0
		if got, err = c.ObserveScoped(ctx, base.Tip(), base); err != nil || got != base || reads != 1 {
			t.Fatal("warm reread", err)
		}
	}
}

// A single new publication may not have any delta candidates. Fetching
// several at once exercises upload-pack's compression across publications.
func TestScopedRepackedDownloads(t *testing.T) {
	ctx := t.Context()
	r := fixture(t)
	tr := r.transport(true)
	c := client(tr)
	var seed, last *outergit.ScopedBase
	for _, name := range []string{"genesis", "second", "third", "fourth"} {
		e := envelope(outergit.Data, outergit.ScopedProfile+"\n"+strings.Repeat("common-", 200)+name)
		_, next, err := c.PublishScoped(ctx, last, e, allow)
		if err != nil {
			t.Fatal("publish", name, err)
		}
		if seed == nil {
			seed = next
		}
		last = next
	}
	r.git(t, nil, "repack", "-adf", "--window=10", "--depth=10")
	for name, have := range map[string]*outergit.ScopedBase{"cold": nil, "behind": seed} {
		t.Run(name, func(t *testing.T) {
			tip, pack, err := tr.readRemote(ctx, readRequest{scoped: true, have: have.Tip()})
			if err != nil || tip != last.Tip() {
				t.Fatal("download", err)
			}
			if _, err := preflight(ctx, pack, true); err != nil {
				t.Fatal("incoming pack", err)
			}
			if _, err := preflight(ctx, pack, false); !errors.Is(err, outergit.ErrInvalid) {
				t.Fatal("expected deltas forbidden on upload", err)
			}
			got, err := c.ObserveScoped(ctx, seed.Tip(), have)
			if err != nil || got.Tip() != last.Tip() || !last.Matches(got.Entries()) {
				t.Fatal("repacked history", err)
			}
		})
	}
}

func TestScopedDeepening(t *testing.T) {
	ctx := t.Context()
	r := fixture(t)
	tr := r.transport(true)
	c := client(tr)
	var base *outergit.ScopedBase
	for _, label := range []string{"a", "b", "c", "d", "e"} {
		_, next, err := c.PublishScoped(ctx, base, envelope(outergit.Data, outergit.ScopedProfile+"\n"+label), allow)
		if err != nil {
			t.Fatal(err)
		}
		base = next
	}
	r.git(t, nil, "repack", "-adf")
	prev := ""
	for i := 0; i < 5; i += 2 {
		cursor := base.Entries()[4-i].ID
		q := outergit.Page{Tip: base.Tip(), Cursor: cursor, Offset: i, Depth: 2, Shallow: prev}
		raw, err := tr.ScopedPage(ctx, c.Binding, q)
		if err != nil || len(raw) == 0 {
			t.Fatal("page", i, err)
		}
		if i < 4 {
			prev = base.Entries()[3-i].ID
		}
	}
}

func TestScopedFinalGateAndReadback(t *testing.T) {
	ctx := t.Context()
	r := fixture(t)
	tr := r.transport(true)
	c := client(tr)
	e := func(label string) outergit.Envelope {
		return envelope(outergit.Data, outergit.ScopedProfile+"\n"+label)
	}
	_, base, err := c.PublishScoped(ctx, nil, e("first"), allow)
	if err != nil {
		t.Fatal(err)
	}
	for _, cancel := range []bool{false, true} {
		child, stop := context.WithCancel(ctx)
		calls := 0
		ev, _, err := c.PublishScoped(child, base, e("denied"), func(context.Context, outergit.Update) error {
			calls++
			if cancel {
				stop()
				return nil
			}
			return outergit.ErrBlocked
		})
		stop()
		if err == nil || calls != 1 || ev.Dispatch != outergit.BeforeHandoff || ev.Local.CASAttempted || !ev.Local.Closed {
			t.Fatal("handed off after denial", cancel, ev, err)
		}
		got, err := c.ObserveScoped(ctx, base.Tip(), base)
		if err != nil || got != base {
			t.Fatal("denied publication advanced", err)
		}
	}
	// Lose the return path after one real CAS. The transport must neither
	// try again nor claim success. Only a separate verified observation
	// may establish whether this candidate was included.
	writes := 0
	tr.command = func(ctx context.Context, verb string) (*exec.Cmd, error) {
		if verb == "receive-pack" {
			writes++
		} else if writes > 0 {
			return peer(ctx, "", "", "", "error"), nil
		}
		return r.command(ctx, verb)
	}
	ev, _, err := c.PublishScoped(ctx, base, e("second"), allow)
	if !errors.Is(err, outergit.ErrUncertain) || writes != 1 || !ev.Local.CASAttempted || !ev.Local.Closed || ev.ExactReadback || ev.Dispatch != outergit.TransferPossible {
		t.Fatal("incorrect delivery evidence", ev, err)
	}
	fresh, err := client(r.transport(false)).ObserveScoped(ctx, base.Tip(), base)
	if err != nil || fresh.Tip() != ev.Tip || len(fresh.Entries()) != 2 {
		t.Fatal("lost signed child", err)
	}
}
