//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/keyvault"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/securestate"
)

func TestCheckpointRequestIsolation(t *testing.T) {
	backup := Request{Action: "encrypted.backup", Home: "h", Out: "f", Checkpoint: true}
	restore := Request{Action: "encrypted.restore", Home: "h", In: "f", Checkpoint: true, ExpectBackup: strings.Repeat("a", 64)}
	for _, req := range []Request{backup, restore} {
		if _, err := Run(t.Context(), req, nil); err != ErrTrust {
			t.Fatal("valid form did not reach unlock", err)
		}
		for _, change := range []func(*Request){
			func(r *Request) { r.To = "checkout" },
			func(r *Request) { r.Pending = true },
			func(r *Request) { r.Remote = "other" },
			func(r *Request) { r.Pin = "pin" },
			func(r *Request) { r.Queue = true },
			func(r *Request) { r.Drain = true },
			func(r *Request) { r.Action = "encrypted.identity" },
			func(r *Request) { r.ExpectBackup = strings.Repeat("A", 64) },
		} {
			bad := req
			change(&bad)
			if _, err := Run(t.Context(), bad, nil); err != ErrConflict {
				t.Fatal("bad checkpoint request", err)
			}
		}
	}
}

func TestCheckpointArchiveFields(t *testing.T) {
	a := checkpointArchive{Remote: "git@github.com:synthetic-owner/example.git", Ref: "refs/heads/main",
		Anchor: signing(sampleKey(t, "alice")), Member: signing(sampleKey(t, "bob")),
		Pin: strings.Repeat("a", 40), Digest: strings.Repeat("c", 64)}
	if !a.valid() {
		t.Fatal("refused GitHub binding")
	}
	a.Remote = "https://github.com/synthetic-owner/example.git"
	if !a.valid() {
		t.Fatal("refused HTTPS checkpoint")
	}
	for _, change := range []func(*checkpointArchive){
		func(x *checkpointArchive) { x.Remote = "https://github.com/synthetic-owner/example.git?query" },
		func(x *checkpointArchive) { x.Remote = "https://user@github.com/synthetic-owner/example.git" },
		func(x *checkpointArchive) { x.Anchor = signer{} },
		func(x *checkpointArchive) { x.Member = signer{} },
		func(x *checkpointArchive) { x.Ref = "refs/tags/main" },
		func(x *checkpointArchive) { x.Remote = "/private/other" },
		func(x *checkpointArchive) { x.Pin = strings.Repeat("0", 40) },
		func(x *checkpointArchive) { x.Digest = "" }, func(x *checkpointArchive) { x.Physical[0] = 1 },
		func(x *checkpointArchive) { x.OuterSHA256 = true; x.Pin = strings.Repeat("a", 64) },
	} {
		x := a
		change(&x)
		if x.valid() {
			t.Fatal("malformed floor accepted")
		}
	}
	a.Remote = "/private/outer"
	a.Physical[0] = 1
	if !a.valid() {
		t.Fatal("refused local SHA-1")
	}
	a.OuterSHA256 = true
	a.Pin = strings.Repeat("a", 64)
	if !a.valid() {
		t.Fatal("refused local SHA-256")
	}
}

func TestCheckpointRefusesObligations(t *testing.T) {
	ctx := t.Context()
	k := sampleKey(t, "alice")
	store, err := securestate.Open(ctx, replayDir(t))
	replayOK(t, err)
	defer store.Close()
	s := &session{store: store, master: bytes.Repeat([]byte{7}, 32), keys: &keyvault.Keys{Public: keyvault.Public{Recipient: k.Recipient, Writer: k.Signing}},
		req: Request{Home: store.Root(), Out: filepath.Join(replayDir(t), "out")}}
	if _, err := s.backupCheckpoint(ctx); err != ErrConflict {
		t.Fatal("unbound", err)
	}
	for _, st := range []checkpoint{{Pending: &flight{}}, {Install: &installation{}}, {Replay: &retainedReplay{}}} {
		st.Remote, st.Ref, st.Anchor = "/private/outer", "refs/heads/main", signing(k)
		s.state = st
		replayOK(t, s.save())
		if _, err := s.backupCheckpoint(ctx); err != ErrPending {
			t.Fatal("forgot pending obligation", err)
		}
		if _, err := os.Lstat(s.req.Out); !os.IsNotExist(err) {
			t.Fatal("partial archive")
		}
	}
}

func TestCheckpointCrossedMember(t *testing.T) {
	path := os.Getenv("ENGRAM_TEST_AGE_DIR")
	if path == "" {
		t.Skip("requires pinned age")
	}
	ctx := t.Context()
	provider, err := ageprovider.Open(ctx, path)
	replayOK(t, err)
	master := bytes.Repeat([]byte{2}, 32)
	vault := filepath.Join(replayDir(t), "identity")
	_, err = keyvault.Create(ctx, vault, master, provider, "member")
	replayOK(t, err)
	image, err := keyvault.Backup(ctx, vault, master, provider)
	replayOK(t, err)
	// An authentic member image and an authentic journal seal must still
	// describe the same public identity.
	m := checkpointArchive{Identity: image, Remote: "/private/outer", Ref: "refs/heads/main",
		Physical: localbare.Identity{1}, Member: signing(sampleKey(t, "bob")), Anchor: signing(sampleKey(t, "alice")),
		Pin: strings.Repeat("a", 40), Digest: strings.Repeat("b", 64)}
	raw, err := json.Marshal(m)
	replayOK(t, err)
	sealed, err := keyvault.Seal(master, checkpointPurpose, raw)
	replayOK(t, err)
	in := filepath.Join(replayDir(t), "crossed")
	replayOK(t, securestate.WritePrivate(in, sealed))
	home := replayDir(t)
	store, err := securestate.Open(ctx, home)
	replayOK(t, err)
	defer store.Close()
	_, err = restoreCheckpoint(ctx, store, provider, master, Request{Home: home, In: in, ExpectBackup: hash(sealed)})
	if err != ErrTrust {
		t.Fatal("substituted identity", err)
	}
	entries, err := os.ReadDir(home)
	replayOK(t, err)
	if len(entries) != 0 {
		t.Fatal("partial restore")
	}
}
