//go:build darwin && arm64 && !ios && ed25519lab

package sharedview_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/cloneflow"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/sharedview"
	"github.com/ontopix/engram/internal/gitraw"
)

// Keep this adapter in the composition root. sharedview itself must never
// import cloneflow, even when cloneflow tests exercise the controller.
func bind(reader *cloneflow.Reader, material cloneflow.Material) sharedview.Receive {
	return func(ctx context.Context, j clonejournal.Journal, g uint64) (clonejournal.State, sharedview.Received, error) {
		s, r, err := reader.Receive(ctx, j, g, material, nil)
		return s, sharedview.Received(r), err
	}
}

// An independent invitation cannot make a missing branch observable.
// Exercise the real receiver against an empty, isolated local endpoint.
func TestHReaderReceiveMissingBranch(t *testing.T) {
	if os.Getenv("ENGRAM_TEST_NATIVE_CROSS") != "1" {
		t.Skip("requires explicit native laboratory opt-in")
	}
	t.Setenv("PATH", "/usr/bin:/bin")
	ctx := t.Context()
	pin, err := hex.DecodeString(os.Getenv("ENGRAM_ED25519_LAB_SHA256"))
	if err != nil || len(pin) != 32 {
		t.Fatal("missing approved point checker digest")
	}
	root, key, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	clear(key)
	dir := private(t)
	b := evidence.Binding{Channel: hash("absent")[:32], Root: hash(string(root)), Destination: hash(dir), Ref: "refs/heads/outer", Inner: "sha1", Outer: "sha256"}
	id, err := localbare.Create(ctx, dir, outergit.Binding{Format: gitraw.SHA256, Destination: sha256.Sum256([]byte(dir)), Ref: b.Ref})
	must(t, err)
	reader, err := cloneflow.Open(ctx, cloneflow.Config{Binding: b, Root: root, Bare: dir, Identity: id, Scratch: private(t),
		AgeDir: os.Getenv("ENGRAM_TEST_AGE_DIR"), PointHelper: os.Getenv("ENGRAM_ED25519_LAB_HELPER"), PointPin: [32]byte(pin)})
	must(t, err)
	h := evidence.Checkpoint{Binding: b, Sequence: 3, Commit: hash("D1"), Record: hash("data"), Policy: hash("policy"), Revision: 1, Epoch: 1, Tip: hash("inner")[:40]}
	p := clonejournal.Pin{Binding: b, Branch: "refs/heads/local", Checkout: hash("clone"), Approval: hash("invitation"), Minimum: h,
		Grant: evidence.Grant{Recipient: hash("reader"), Access: "reader"}}
	f := fixture{expires: 600, j: clonejournal.Journal{Pin: p, Dir: private(t), Anchor: &slot{}, Now: func(ctx context.Context) (int64, error) { return 100, ctx.Err() }}}
	initial, err := f.j.Create(ctx, func(ctx context.Context, actual clonejournal.Pin) error {
		if actual != p {
			return failure
		}
		return ctx.Err()
	})
	must(t, err)
	c := sharedview.New(f.j, f.approve)
	_, err = c.Refresh(ctx, bind(reader, cloneflow.Material{}))
	want(t, err, sharedview.ErrRefresh)
	s, err := c.Status(ctx)
	must(t, err)
	if s.Generation != initial.Generation {
		t.Fatal("mismatched grant reached acquisition")
	}
	_, err = c.Refresh(ctx, bind(reader, cloneflow.Material{Grant: p.Grant}))
	want(t, err, sharedview.ErrRefresh)
	s, err = c.Status(ctx)
	must(t, err)
	if s.Generation <= initial.Generation || s.ObservedAt != 0 || s.IntegratedAt != 0 || s.ReadCommit != "" || s.Restriction != "refresh-required" {
		t.Fatal("missing branch advanced evidence")
	}
}
