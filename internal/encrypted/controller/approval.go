//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/checkout/host"
	"github.com/ontopix/engram/internal/encrypted/keyfile"
	"github.com/ontopix/engram/internal/encrypted/securestate"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/pubkeys"
	"github.com/ontopix/engram/internal/snapshot"
)

func declarations(tree *snapshot.Tree) map[string][]byte {
	files := map[string][]byte{}
	for p, f := range tree.Files {
		if f.Role == snapshot.RolePubkey {
			files[p] = bytes.Clone(f.Data)
		}
	}
	return files
}

// ApproveKeys binds an explicit operator request to the exact declaration
// paths and bytes already selected, never to the generic permission to run
// hooks. It deliberately returns no private material. Capture precedes the
// operation lease, so rechecking the base, branch and contents is mandatory.
func ApproveKeys(ctx context.Context, home, root string, key *keyfile.Material, init bool) (KeyApproval, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if !host.TrustedGit() {
		return nil, ErrCapability
	}
	dir, err := filepath.Abs(root)
	if err != nil {
		return nil, ErrConflict
	}
	state, err := securestate.Open(ctx, home)
	if err != nil {
		return nil, ErrCapability
	}
	defer state.Close()
	age, err := ageprovider.Open(ctx, os.Getenv("ENGRAM_AGE_DIR"))
	if err != nil {
		return nil, ErrCapability
	}
	if key == nil {
		return nil, ErrTrust
	}
	master, err := keyfile.StateKey(*key)
	if err != nil {
		return nil, ErrTrust
	}
	defer clear(master)
	keys, err := credential{master: master, key: key}.open(ctx, age)
	if err != nil {
		return nil, err
	}
	defer keys.Destroy()
	s := session{keys: keys, master: master, store: state}
	if err = s.load(); err != nil || s.state.Pending != nil || s.state.Install != nil || s.state.Replay != nil {
		return nil, ErrTrust
	}
	var before, after map[string][]byte
	var base, branch, physical string
	if init {
		if s.old != nil {
			return nil, ErrTrust
		}
		input, err := snapshot.OpenFS(dir)
		if err != nil {
			return nil, ErrConflict
		}
		defer input.Close()
		tree, err := snapshot.Load(input)
		if err != nil {
			return nil, ErrTrust
		}
		after = declarations(tree)
	} else {
		store, err := managedread.Open(ctx, dir)
		if err != nil || store.Repository().Head == nil {
			return nil, ErrConflict
		}
		repo := store.Repository()
		dir = repo.Root
		base = repo.Head.String()
		branch = repo.HeadRef
		if s.old != nil && (s.state.Root != dir || s.state.Branch != branch || !s.bound(ctx)) {
			return nil, ErrTrust
		}
		physical = identity(dir)
		if physical == "" {
			return nil, ErrConflict
		}
		current, err := store.Accepted(ctx)
		if err != nil || current.Snapshot == nil {
			return nil, ErrTrust
		}
		staged, err := store.Staged(ctx)
		if err != nil || staged.Snapshot == nil {
			return nil, ErrTrust
		}
		before = declarations(current.Snapshot.Tree)
		after = declarations(staged.Snapshot.Tree)
	}
	if !canAuthorize(before, after, s.member(), s.old != nil) {
		return nil, ErrAccess
	}
	var consumed atomic.Bool
	return func(ctx context.Context, actual, ref, parent string, from, to map[string][]byte) error {
		if consumed.Swap(true) || parent != base || !maps.EqualFunc(before, from, bytes.Equal) || !maps.EqualFunc(after, to, bytes.Equal) {
			return ErrTrust
		}
		if !init && (actual != dir || ref != branch || identity(actual) != physical) {
			return ErrTrust
		}
		return ctx.Err()
	}, nil
}

func canAuthorize(before, after map[string][]byte, operator signer, bound bool) bool {
	old, err := pubkeys.Build(before)
	if err != nil {
		return false
	}
	next, err := pubkeys.Build(after)
	if err != nil || len(next.Effective("")) == 0 {
		return false
	}
	// Only a completely undeclared, unbound store may bootstrap from
	// the independently unlocked operator. A child-only base is already
	// configured and has no root that can authorize a promotion.
	if len(before) == 0 {
		return !bound && slices.Contains(writers(next), operator)
	}
	return slices.Contains(writers(old), operator)
}
