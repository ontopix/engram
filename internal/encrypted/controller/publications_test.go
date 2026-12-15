//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"compress/zlib"
	"crypto/rand"
	"crypto/sha1" // Synthetic Git SHA-1 object and pack identities.
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/keyvault"
	"github.com/ontopix/engram/internal/encrypted/labsign"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/gitraw"
)

// Construct an independent v3 incremental fixture. Each step replaces
// a random attachment in a conforming tree and produces three new Git
// objects. The actual reader must validate every bundle and transition.
func publicationBundle(t *testing.T, tree []byte, base string, n int) ([]byte, string, []byte) {
	t.Helper()
	var pack bytes.Buffer
	pack.WriteString("PACK")
	binary.Write(&pack, binary.BigEndian, uint32(2))
	binary.Write(&pack, binary.BigEndian, uint32(3))
	add := func(kind string, code byte, data []byte) []byte {
		h := sha1.New()
		fmt.Fprintf(h, "%s %d\x00", kind, len(data))
		h.Write(data)
		size := len(data)
		b := code<<4 | byte(size&15)
		for size >>= 4; size > 0; size >>= 7 {
			pack.WriteByte(b | 128)
			b = byte(size & 127)
		}
		pack.WriteByte(b)
		z := zlib.NewWriter(&pack)
		_, err := z.Write(data)
		replayOK(t, err)
		replayOK(t, z.Close())
		return h.Sum(nil)
	}
	payload := make([]byte, 100<<10)
	rand.Read(payload)
	next := append(bytes.Clone(tree), []byte("100644 z.bin\x00")...)
	next = append(next, add("blob", 3, payload)...)
	id := add("tree", 2, next)
	identity := "A <a@example.invalid> 1700000000 +0000\n"
	commit := fmt.Sprintf("tree %x\nparent %s\nauthor %scommitter %s\nchange %d\n", id, base, identity, identity, n)
	tip := hex.EncodeToString(add("commit", 1, []byte(commit)))
	trailer := sha1.Sum(pack.Bytes())
	header := fmt.Sprintf("# v3 git bundle\n@object-format=sha1\n-%s engram\n%s refs/heads/engram\n\n", base, tip)
	return append(append([]byte(header), pack.Bytes()...), trailer[:]...), tip, payload
}

// Run explicitly with ENGRAM_TEST_PUBLICATIONS=1001 and the pinned
// providers. Bulk fixture construction skips per-step Git ref updates.
// Clone, subsequent incremental writes and readback use real controllers.
func TestNativeLongPublications(t *testing.T) {
	if os.Getenv("ENGRAM_TEST_PUBLICATIONS") == "" {
		t.Skip("long scoped rehearsal")
	}
	count, err := strconv.Atoi(os.Getenv("ENGRAM_TEST_PUBLICATIONS"))
	replayOK(t, err)
	if count < 2 || count > 1100 {
		t.Fatal("expected 2..1100 synthetic publications")
	}
	t.Setenv("PATH", "/usr/bin:/bin")
	ctx := t.Context()
	master := make([]byte, 32)
	rand.Read(master)
	defer clear(master)
	home, root, remote := replayDir(t), replayDir(t), replayDir(t)
	pub := filepath.Join(replayDir(t), "key.pub")
	_, err = Run(ctx, Request{Action: "encrypted.identity", Home: home, Out: pub}, master)
	replayOK(t, err)
	age, err := ageprovider.Open(ctx, os.Getenv("ENGRAM_AGE_DIR"))
	replayOK(t, err)
	keys, err := keyvault.Open(ctx, filepath.Join(home, "identity"), master, age)
	replayOK(t, err)
	defer keys.Destroy()
	pin, err := hex.DecodeString(os.Getenv("ENGRAM_ED25519_SHA256"))
	replayOK(t, err)
	if len(pin) != 32 {
		t.Fatal("missing helper pin")
	}
	profile, err := labsign.NewNative(ctx, keys.Public.Writer, os.Getenv("ENGRAM_ED25519_HELPER"), [32]byte(pin), 5*time.Second)
	replayOK(t, err)
	ref := "refs/heads/main"
	s := session{age: age, profile: profile, keys: keys, state: checkpoint{Remote: remote, Ref: ref}, codec: bundle.Codec{Scratch: replayDir(t), Limits: bundle.ScopedLimits()}}
	s.state.Anchor = s.member()
	replayOK(t, s.connect(ctx, true))
	replayGit(t, root, "init", "-q", "--template=", "--object-format=sha1", "-b", "main")
	replayOK(t, os.CopyFS(root, os.DirFS("../../../examples/minimal")))
	replayOK(t, os.Mkdir(filepath.Join(root, ".engram/pubkeys"), 0700))
	replayOK(t, os.WriteFile(filepath.Join(root, ".engram/pubkeys/a.pub"), public(keys.Public).Bytes(), 0600))
	replayGit(t, root, "add", "--all")
	replayGit(t, root, "-c", "user.name=A", "-c", "user.email=a@example.invalid", "commit", "-qm", "seed")
	base := replayGit(t, root, "rev-parse", "HEAD")
	oid, err := gitraw.ParseOID(gitraw.SHA1, base)
	replayOK(t, err)
	v, err := s.codec.Export(ctx, root, gitraw.OID{}, oid)
	replayOK(t, err)
	m, err := materialize(ctx, v)
	replayOK(t, err)
	run := func(dir string, in io.Reader, args ...string) []byte {
		cmd := exec.CommandContext(ctx, "/usr/bin/git", append([]string{"-c", "protocol.allow=never", "-c", "core.hooksPath=/dev/null", "-c", "gc.auto=0"}, args...)...)
		cmd.Dir = dir
		cmd.Stdin = in
		cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1"}
		out, err := cmd.Output()
		replayOK(t, err)
		return out
	}
	tree := run(root, nil, "cat-file", "tree", "HEAD^{tree}")
	scratch := replayDir(t)
	replayGit(t, scratch, "init", "--bare", "--template=", "--object-format=sha1", "-q")
	input, err := os.CreateTemp(replayDir(t), "ciphertext")
	replayOK(t, err)
	defer input.Close()
	var h history
	var grant *ring
	var latest []byte
	var first string
	var packetBytes int64
	for i := 1; i <= count; i++ {
		r, err := h.next(s.binding(), s.member(), m.keys)
		replayOK(t, err)
		var e outergit.Envelope
		if i == 1 {
			e, err = s.seal(ctx, r, m, v, nil)
			replayOK(t, err)
		} else {
			raw, tip, payload := publicationBundle(t, tree, base, i)
			latest = payload
			bind := r.binding()
			op := [16]byte{}
			rand.Read(op[:])
			header := fmt.Sprintf("engram-data/v1-draft.2\nchannel %s\npolicy %s\nwriter %s\noperation %x\ninner sha1\nbase %s\ntip %s\nbundle %d %s\n\n", bind.Channel, bind.Policy, bind.Writer, op, base, tip, len(raw), hash(raw))
			secret, to, err := age.Generate(ctx)
			replayOK(t, err)
			data, err := age.Encrypt(ctx, ageprovider.Data, []string{to}, io.NopCloser(io.MultiReader(strings.NewReader(header), bytes.NewReader(raw))))
			replayOK(t, err)
			fresh := &ring{Channel: r.Channel}
			archive, err := fresh.appendChapter(chapter{i, []section{{"", 0, secret}}}, grant)
			replayOK(t, err)
			wrap, err := s.wrap(ctx, fresh, m.keys.Effective(""))
			replayOK(t, err)
			grant = fresh
			e, err = s.sign(r, []box{{wrap, data, archive}})
			replayOK(t, err)
			base = tip
		}
		id, err := outergit.CommitID(gitraw.SHA1, r.Parent, e)
		replayOK(t, err)
		p := publication{record: r, id: id, digest: hash(append(bytes.Clone(e.Record), e.Signature...))}
		if i == 1 {
			first = id
			p.boxes, err = decodePacket(e.Payloads[part(0)])
			replayOK(t, err)
			grant, err = s.unwrap(ctx, history{p}, 0)
			replayOK(t, err)
		}
		h = history{p}
		const msg = "Engram encrypted transport\n"
		who := "Engram <transport@example.invalid> 946684800 +0000\n"
		fmt.Fprintf(input, "commit %s\nauthor %scommitter %sdata %d\n%s\n", ref, who, who, len(msg), msg)
		for name, data := range map[string][]byte{"parts/00000000": e.Payloads[part(0)], "record": e.Record, "signature": e.Signature} {
			fmt.Fprintf(input, "M 100644 inline %s\ndata %d\n", name, len(data))
			_, err = input.Write(data)
			replayOK(t, err)
			fmt.Fprint(input, "\n")
			packetBytes += int64(len(data))
		}
		fmt.Fprint(input, "\n")
		if i%250 == 0 {
			t.Log("generated", i)
		}
	}
	_, err = input.Seek(0, 0)
	replayOK(t, err)
	run(scratch, input, "fast-import", "--quiet")
	if replayGit(t, scratch, "rev-parse", ref) != h.last().id {
		t.Fatal("fixture commit mismatch")
	}
	bare := filepath.Join(remote, "outer.git")
	pack := run(scratch, strings.NewReader(ref+"\n"), "pack-objects", "--stdout", "--revs")
	run(bare, bytes.NewReader(pack), "unpack-objects", "-q")
	run(bare, nil, "update-ref", ref, h.last().id, strings.Repeat("0", 40))
	t.Log("publications", count, "record, signature and payload bytes", packetBytes)
	dest := filepath.Join(replayDir(t), "clone")
	req := Request{Action: "encrypted.clone", Home: home, RootKey: pub, Pin: first, Ref: ref, Remote: remote, To: dest, Name: "A", Email: "a@example.invalid", Registry: filepath.Join(replayDir(t), "trust.json")}
	start := time.Now()
	result, err := Run(ctx, req, master)
	replayOK(t, err)
	if result.Pin != h.last().id || base != replayGit(t, dest, "rev-parse", "HEAD") || !bytes.Equal(latest, replayRead(t, dest, "z.bin")) {
		t.Fatal("wrong clone")
	}
	t.Log("cold clone", time.Since(start))
	replayOK(t, os.WriteFile(filepath.Join(dest, "z.bin"), []byte("live"), 0600))
	replayGit(t, dest, "add", "z.bin")
	replayGit(t, dest, "commit", "-qm", "live")
	req = Request{Home: home, Action: "encrypted.sync", Registry: req.Registry}
	start = time.Now()
	result, err = Run(ctx, req, master)
	replayOK(t, err)
	if result.State != "published" || result.Pin == h.last().id {
		t.Fatal("missing live write")
	}
	t.Log("published", count+1, "after", time.Since(start))
	result, err = Run(ctx, req, master)
	replayOK(t, err)
	if result.State != "up-to-date" {
		t.Fatal("second sync")
	}
	// No observation cache or checkout from the old home may be used
	// to acquire the successor, including a new window at a boundary.
	backup := filepath.Join(replayDir(t), "offline")
	_, err = Run(ctx, Request{Action: "encrypted.backup", Home: home, Out: backup}, master)
	replayOK(t, err)
	fresh := replayDir(t)
	_, err = Run(ctx, Request{Action: "encrypted.restore", Home: fresh, In: backup}, master)
	replayOK(t, err)
	after := filepath.Join(replayDir(t), "independent")
	start = time.Now()
	final, err := Run(ctx, Request{Action: "encrypted.clone", Home: fresh, To: after, RootKey: pub,
		Pin: result.Pin, Remote: remote, Ref: ref}, master)
	replayOK(t, err)
	if final.Pin != result.Pin || replayGit(t, dest, "rev-parse", "HEAD") != replayGit(t, after, "rev-parse", "HEAD") ||
		string(replayRead(t, after, "z.bin")) != "live" {
		t.Fatal("cold successor recovery")
	}
	t.Log("fresh recovery", count+1, time.Since(start))
}
