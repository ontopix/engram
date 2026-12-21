//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/keyvault"
	"github.com/ontopix/engram/internal/encrypted/labsign"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/pubkeys"
)

func sampleKey(t *testing.T, name string) pubkeys.Key {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "snapshot", "testdata", name+".pub"))
	if err != nil {
		t.Fatal(err)
	}
	k, err := pubkeys.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestPublicResolution(t *testing.T) {
	a, b := sampleKey(t, "alice"), sampleKey(t, "bob")
	onlyChild := map[string][]byte{"notes/.engram/pubkeys/b.pub": b.Bytes()}
	promoted := map[string][]byte{".engram/pubkeys/b.pub": b.Bytes()}
	if canAuthorize(onlyChild, promoted, signing(b), false) || canAuthorize(nil, promoted, signing(b), true) ||
		!canAuthorize(nil, promoted, signing(b), false) || canAuthorize(nil, promoted, signing(a), false) {
		t.Fatal("only independent, unbound bootstrap of a completely undeclared store is allowed")
	}
	dir := t.TempDir()
	write := func(name string, k pubkeys.Key) {
		full := filepath.Join(dir, name)
		if os.MkdirAll(filepath.Dir(full), 0700) != nil || os.WriteFile(full, k.Bytes(), 0600) != nil {
			t.Fatal("fixture")
		}
	}
	write("notes/.engram/pubkeys/same.pub", b)
	write("notes/deep/.engram/pubkeys/copy.pub", b)
	req := Request{Action: "encrypted.keys", Store: dir}
	result, err := Run(t.Context(), req, nil)
	if err != nil || result.Keys == nil || len(*result.Keys) != 0 {
		t.Fatal("missing root", err)
	}
	tree, err := pubkeys.Build(map[string][]byte{"notes/.engram/pubkeys/same.pub": b.Bytes()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := history(nil).next(outergit.Binding{}, signing(b), tree); err != ErrAccess {
		t.Fatal("rootless publish", err)
	}
	write(".engram/pubkeys/same.pub", a)
	req.Path = "notes/deep"
	result, err = Run(t.Context(), req, nil)
	if err != nil || result.Keys == nil || len(*result.Keys) != 2 {
		t.Fatal("inheritance", err)
	}
	for _, d := range []string{"..", "notes/../other", "/", "notes//deep", ".engram", "notes\\.git"} {
		req.Path = d
		if _, err = Run(t.Context(), req, nil); err == nil {
			t.Fatalf("accepted %q", d)
		}
	}
	tree, err = pubkeys.Build(map[string][]byte{".engram/pubkeys/b.pub": b.Bytes()})
	if err != nil {
		t.Fatal(err)
	}
	h := history{{record: record{Roots: []signer{signing(a)}}}}
	if _, err = h.next(outergit.Binding{}, signing(b), tree); err != ErrAccess {
		t.Fatal("new key signed its own admission")
	}
	if _, err = h.next(outergit.Binding{}, signing(a), tree); err != nil {
		t.Fatal("old member could not sign removal", err)
	}
}

func TestPrivateViewContainment(t *testing.T) {
	for _, name := range []string{"", ".", "..", ".Git/HEAD", "../note.md", "ok/.git/HEAD", "ok/../../b", ".git ", "a\x00b", "a:b", "a\\b"} {
		if safeFile(name) {
			t.Fatalf("admitted %q", name)
		}
	}
	for _, raw := range [][]byte{nil, {0, 0, 0, 0}, {0, 0, 1, 1}, {0, 0, 0, 1, 0, 0, 0, 20}, {0, 0, 0, 1, 0xff, 0xff, 0xff, 0xff}} {
		if _, err := decodePacket(raw); err == nil {
			t.Fatal("accepted invalid packet")
		}
	}
	var r record
	for _, data := range []string{"{}", `{"channel":"abc"}`, `{"Channel":"a","Channel":"b"}`} {
		if canonical([]byte(data), &r) {
			t.Fatal("accepted noncanonical record")
		}
	}
}

func TestNativeScopedChain(t *testing.T) {
	dir := os.Getenv("ENGRAM_TEST_AGE_DIR")
	helper := os.Getenv("ENGRAM_ED25519_LAB_HELPER")
	if dir == "" || helper == "" {
		t.Skip("requires pinned native providers")
	}
	pin, err := hex.DecodeString(os.Getenv("ENGRAM_ED25519_LAB_SHA256"))
	if err != nil || len(pin) != 32 {
		t.Fatal("invalid provider pin")
	}
	ctx := t.Context()
	age, err := ageprovider.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	newMember := func() *keyvault.Keys {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		id, recipient, err := age.Generate(ctx)
		if err != nil {
			t.Fatal(err)
		}
		k := &keyvault.Keys{Public: keyvault.Public{Writer: pub, Recipient: recipient}, Writer: priv, Identity: id}
		t.Cleanup(k.Destroy)
		return k
	}
	a, b := newMember(), newMember()
	profile, err := labsign.NewNative(ctx, a.Public.Writer, helper, [32]byte(pin), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	s := session{keys: a, age: age, profile: profile, state: checkpoint{Remote: replayDir(t), Ref: "refs/heads/main", Anchor: signing(public(a.Public))}}
	root := func(k *keyvault.Keys) *pubkeys.Tree {
		tree, err := pubkeys.Build(map[string][]byte{".engram/pubkeys/main.pub": public(k.Public).Bytes()})
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
	build := func(h history, who *keyvault.Keys) outergit.Entry {
		r, err := h.next(s.binding(), s.member(), root(who))
		if err != nil {
			t.Fatal(err)
		}
		key, to, err := age.Generate(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer clear(key)
		kr := &ring{Channel: r.Channel, History: []chapter{{r.Number, []section{{"", 0, key}}}}}
		wrap, err := s.wrap(ctx, kr, root(who).Effective(""))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := age.Encrypt(ctx, ageprovider.Data, []string{to}, io.NopCloser(strings.NewReader("private payload")))
		if err != nil {
			t.Fatal(err)
		}
		e, err := s.sign(r, []box{{ring: wrap, data: raw}})
		if err != nil {
			t.Fatal(err)
		}
		id, err := outergit.CommitID(s.binding().Format, r.Parent, e)
		if err != nil {
			t.Fatal(err)
		}
		return outergit.Entry{ID: id, Parent: r.Parent, Envelope: e}
	}
	first := build(nil, a)
	good := []outergit.Entry{first}
	h, err := s.verify(ctx, s.binding(), good)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.unwrap(ctx, h, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rings{"": r}.clear()
	s.keys = b
	if _, err := s.unwrap(ctx, h, 0); err != ErrAccess {
		t.Fatal("unauthorized ring", err)
	}
	s.keys = a
	second := build(h, b)
	good = append(good, second)
	h, err = s.verify(ctx, s.binding(), good)
	if err != nil || hasRoot(h, s.member()) {
		t.Fatal("replacement", err)
	}
	t.Run("sealed outer prefix", func(t *testing.T) { testOuterCache(t, s, first, second, [32]byte(pin)) })
	deny := func(candidate []outergit.Entry) {
		if out, err := s.verify(ctx, s.binding(), candidate); err == nil || out != nil {
			t.Fatal("invalid update admitted")
		}
	}
	forged := second
	// A valid B signature still cannot authorize B's own admission.
	var changed record
	if !canonical(second.Record[len(prefix):], &changed) {
		t.Fatal("record")
	}
	changed.Author = signing(public(b.Public))
	s.keys = b
	forged.Envelope, err = s.sign(changed, h.last().boxes)
	if err != nil {
		t.Fatal(err)
	}
	deny([]outergit.Entry{first, forged})
	tampered := second
	tampered.Signature = bytes.Clone(second.Signature)
	tampered.Signature[0] ^= 1
	deny([]outergit.Entry{first, tampered})
	tampered = second
	part0 := bytes.Clone(second.Payloads[part(0)])
	part0[len(part0)-1] ^= 1
	tampered.Payloads = map[string][]byte{part(0): part0}
	deny([]outergit.Entry{first, tampered})
	s.state.Anchor = signing(public(b.Public))
	deny(good)
	testHistoricalChapters(t, &s)
}

// Keep the newest scope valid and change only a historical chapter.
// The old secret would otherwise travel to a newly admitted member.
func testHistoricalChapters(t *testing.T, s *session) {
	ctx := t.Context()
	a, b := sampleKey(t, "alice"), sampleKey(t, "bob")
	tree, err := pubkeys.Build(map[string][]byte{".engram/pubkeys/a.pub": a.Bytes(), "notes/.engram/pubkeys/b.pub": b.Bytes()})
	if err != nil {
		t.Fatal(err)
	}
	m := &image{keys: tree, byScope: map[string]map[string][]byte{"notes": {"notes/README.md": []byte("notes only")}}}
	rs := rings{"": {Members: members(tree.Effective(""))}, "notes": {Scope: "notes", Members: members(tree.Effective("notes"))}}
	defer rs.clear()
	h := history{}
	for n := 1; n <= 2; n++ {
		key, to, err := s.age.Generate(ctx)
		if err != nil {
			t.Fatal(err)
		}
		r := record{Channel: strings.Repeat("c", 32), Number: n}
		raw, err := json.Marshal(projection{r.Channel, n, "notes", m.byScope["notes"]})
		if err != nil {
			t.Fatal(err)
		}
		data, err := s.age.Encrypt(ctx, ageprovider.Data, []string{to}, io.NopCloser(bytes.NewReader(raw)))
		if err != nil {
			t.Fatal(err)
		}
		h = append(h, publication{record: r, boxes: []box{{}, {data: data}}})
		rs["notes"].History = append(rs["notes"].History, chapter{n, []section{{"notes", 1, key}}})
	}
	for i := range h {
		if err := s.validateChapters(ctx, h, rs, m, i); err != nil {
			t.Fatal(err)
		}
	}
	old := rs["notes"].History[0].Sections[0]
	defer clear(old.Secret)
	for _, change := range []section{{"sibling", 1, old.Secret}, {"notes", 0, old.Secret}, {"notes", 1, rs["notes"].History[1].Sections[0].Secret}} {
		rs["notes"].History[0].Sections[0] = change
		if err := s.validateChapters(ctx, h, rs, m, 0); err != ErrTrust {
			t.Fatal("historical substitution admitted", err)
		}
	}
	rs["notes"].History[0].Sections = nil
	if err := s.validateChapters(ctx, h, rs, m, 0); err != ErrTrust {
		t.Fatal("incomplete historical view")
	}
}
