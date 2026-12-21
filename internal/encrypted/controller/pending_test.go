//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/keyvault"
)

func TestPendingDomain(t *testing.T) {
	a, b := sampleKey(t, "alice"), sampleKey(t, "bob")
	newSession := func() session {
		return session{master: bytes.Repeat([]byte{7}, 32),
			keys: &keyvault.Keys{Public: keyvault.Public{Recipient: a.Recipient, Writer: a.Signing}},
			state: checkpoint{Anchor: signing(b), Remote: "transport", Ref: "refs/heads/main",
				Checked: &checkedPrefix{Proof: bundle.Proof{Source: bundle.Binding{Channel: strings.Repeat("a", 32)}}}}}
	}
	s := newSession()
	m := pendingManifest{Base: s.state.Checked.Proof, Outer: strings.Repeat("a", 40), Digest: strings.Repeat("b", 64)}
	header, err := keyvault.Seal(s.master, s.pendingPurpose(), []byte("synthetic"))
	if err != nil {
		t.Fatal(err)
	}
	for test, change := range map[string]func(*session){
		"writer":      func(x *session) { x.keys.Public.Writer = b.Signing },
		"recipient":   func(x *session) { x.keys.Public.Recipient = b.Recipient },
		"anchor":      func(x *session) { x.state.Anchor = signing(a) },
		"destination": func(x *session) { x.state.Remote += "2" },
		"branch":      func(x *session) { x.state.Ref += "2" },
		"format":      func(x *session) { x.state.OuterSHA256 = true },
		"channel":     func(x *session) { x.state.Checked.Proof.Source.Channel = strings.Repeat("b", 32) },
	} {
		x := newSession()
		change(&x)
		if _, err := keyvault.Unseal(x.master, x.pendingPurpose(), header); err == nil || s.pendingBinding(m) == x.pendingBinding(m) {
			t.Errorf("%s substitution admitted", test)
		}
	}
	if _, err := keyvault.Unseal(s.master, s.purpose(), header); err == nil {
		t.Fatal("archive accepted as a checkpoint")
	}
	x := newSession()
	x.state.Pin = "later"
	x.state.Root = "another physical checkout"
	x.state.Checked.Outer = x.state.Pin
	if _, err := keyvault.Unseal(x.master, x.pendingPurpose(), header); err != nil || s.pendingBinding(m) != x.pendingBinding(m) {
		t.Fatal("replacement checkout rejected")
	}
	for _, sibling := range []pendingManifest{{Base: m.Base, Outer: m.Outer, Digest: "other"}, {Base: m.Base, Outer: "other", Digest: m.Digest}} {
		if x.pendingBinding(sibling) == x.pendingBinding(m) {
			t.Fatal("unbound publication")
		}
	}
}

func TestPendingExchangeOutsideHome(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "home")
	if err = os.MkdirAll(filepath.Join(home, "subdir"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(dir, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"relative", dir + "/home/../file", dir + "/home/file", dir + "/home/subdir/file", dir + "/link/file"} {
		if outsideHome(home, name) {
			t.Error("allowed unsafe exchange path")
		}
	}
	if !outsideHome(home, filepath.Join(dir, "file")) {
		t.Fatal("excluded sibling archive")
	}
}

func TestPendingRequestIsolation(t *testing.T) {
	pin := strings.Repeat("a", 64)
	for _, req := range []Request{
		{Action: "encrypted.backup", Home: "h", Out: "f", Pending: true, Store: "other"},
		{Action: "encrypted.backup", Home: "h", Out: "f", Pending: true, ExpectBackup: pin},
		{Action: "encrypted.restore", Home: "h", In: "f", To: "new", Pending: true},
		{Action: "encrypted.restore", Home: "h", In: "f", To: "new", ExpectBackup: pin},
		{Action: "encrypted.restore", Home: "h", In: "f", To: "new", Pending: true, ExpectBackup: pin, Remote: "other"},
		{Action: "encrypted.sync", Home: "h", Pending: true},
	} {
		if _, err := Run(t.Context(), req, nil); err != ErrConflict {
			t.Fatal("bad archive request reached unlock")
		}
	}
}

func TestPendingPacketLengths(t *testing.T) {
	payload := []byte("firstsecond")
	m := pendingManifest{Commits: 2}
	p, err := m.split(payload)
	if err != nil || len(p) != 1 || !bytes.Equal(p[0], payload) {
		t.Fatal("single-packet archive rejected")
	}
	m.Packets = []int{5, 6}
	p, err = m.split(payload)
	if err != nil || len(p) != 2 || string(p[0]) != "first" || string(p[1]) != "second" || cap(p[0]) != 5 {
		t.Fatal("bad packet boundaries")
	}
	for _, sizes := range [][]int{{}, {11}, {5, 0, 6}, {0, 11}, {6, -1}, {5, 5}, {5, 7}, {1, int(^uint(0) >> 1)}, {1, 1, 9}} {
		m.Packets = sizes
		if p, err := m.split(payload); err != ErrTrust || p != nil {
			t.Fatalf("accepted invalid lengths %v", sizes)
		}
	}
}

func TestPartialQueuePreservesSubtreeProjections(t *testing.T) {
	frame := func(scope, value string) *image {
		return &image{
			files:   map[string][]byte{".engram/pubkeys/key.pub": []byte("stable")},
			byScope: map[string]map[string][]byte{scope: {"file": []byte(value)}},
		}
	}
	a, same := frame("notes", "old"), frame("notes", "old")
	same.files["root"] = []byte("root change")
	if !sameProjections(a, same) || sameProjections(a, nil) || sameProjections(a, frame("other", "old")) ||
		sameProjections(a, frame("notes", "intermediate")) || sameProjections(a, &image{files: a.files}) {
		t.Fatal("projection comparison")
	}
	same.files[".engram/pubkeys/key.pub"] = []byte("moved")
	if sameProjections(a, same) {
		t.Fatal("allowed different keys")
	}
}
