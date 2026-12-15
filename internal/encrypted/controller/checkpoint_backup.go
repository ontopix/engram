//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/keyvault"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/securestate"
)

const checkpointPurpose = "engram-scoped/v1/checkpoint-backup/v1"

// Preserve the trusted origin and the signed observation, never clone
// paths, author configuration, draft state, privileges or cached history.
// The replacement must verify the whole chain before installation.
type checkpointArchive struct {
	Identity    []byte
	Member      signer
	Remote, Ref string
	Anchor      signer
	Physical    localbare.Identity
	Pin, Digest string
	OuterSHA256 bool
}

func (a *checkpointArchive) valid() bool {
	local := filepath.IsAbs(a.Remote) && filepath.Clean(a.Remote) == a.Remote
	width := 40
	if a.OuterSHA256 {
		width = 64
	}
	return (local || strings.HasPrefix(a.Remote, "git@github.com:") && !a.OuterSHA256) &&
		local == (a.Physical != (localbare.Identity{})) &&
		strings.HasPrefix(a.Ref, "refs/heads/") && len(a.Ref) > len("refs/heads/") &&
		identifier(a.Anchor.Pair, 64) && a.Anchor.Key != ([32]byte{}) &&
		identifier(a.Member.Pair, 64) && a.Member.Key != ([32]byte{}) &&
		identifier(a.Pin, width) && identifier(a.Digest, 64)
}

func (s *session) backupCheckpoint(ctx context.Context) (Result, error) {
	if err := s.load(); err != nil {
		return Result{}, err
	}
	st := s.state
	if s.old == nil || !outsideHome(s.req.Home, s.req.Out) {
		return Result{}, ErrConflict
	}
	if st.Pending != nil || st.Install != nil || st.Replay != nil {
		return Result{}, ErrPending
	}
	a := checkpointArchive{Member: s.member(), Remote: st.Remote, Ref: st.Ref, Anchor: st.Anchor, Physical: st.Physical,
		Pin: st.Pin, Digest: st.Digest, OuterSHA256: st.OuterSHA256}
	if !a.valid() {
		return Result{}, ErrTrust
	}
	var err error
	a.Identity, err = keyvault.CheckpointImage(ctx, filepath.Join(s.req.Home, "identity"), s.master, s.age, s.keys)
	if err != nil {
		return Result{}, ErrTrust
	}
	raw, err := json.Marshal(a)
	if err != nil {
		return Result{}, ErrConflict
	}
	defer clear(raw)
	sealed, err := keyvault.Seal(s.master, checkpointPurpose, raw)
	if err != nil {
		return Result{}, ErrCapability
	}
	if ctx.Err() != nil || securestate.WritePrivate(s.req.Out, sealed) != nil {
		return Result{}, ErrConflict
	}
	out := s.status("backed-up-checkpoint")
	out.BackupSHA256 = hash(sealed)
	return out, nil
}

func restoreCheckpoint(ctx context.Context, store *securestate.Store, age *ageprovider.Provider, master []byte, req Request) (Result, error) {
	// Refuse any populated home before publishing state, even one containing
	// an identity with no journal. State and vault publication are exclusive.
	entries, err := os.ReadDir(req.Home)
	if err != nil || len(entries) != 0 || !outsideHome(req.Home, req.In) {
		return Result{}, ErrConflict
	}
	sealed, err := securestate.ReadPrivate(req.In)
	if err != nil || hash(sealed) != req.ExpectBackup {
		return Result{}, ErrTrust
	}
	raw, err := keyvault.Unseal(master, checkpointPurpose, sealed)
	if err != nil {
		return Result{}, ErrTrust
	}
	defer clear(raw)
	var a checkpointArchive
	if !canonical(raw, &a) || !a.valid() {
		return Result{}, ErrTrust
	}
	s := session{master: master, store: store, state: checkpoint{Remote: a.Remote, Ref: a.Ref, Anchor: a.Anchor, Physical: a.Physical,
		Pin: a.Pin, Digest: a.Digest, OuterSHA256: a.OuterSHA256}}
	attempted := false
	err = keyvault.RestoreCheckpoint(ctx, filepath.Join(req.Home, "identity"), master, age, a.Identity,
		func(p keyvault.Public, binding [32]byte) error {
			s.keys = &keyvault.Keys{Public: p, StateBinding: binding}
			if s.member() != a.Member {
				return ErrTrust
			}
			attempted = true
			return s.save()
		})
	if err != nil {
		if attempted {
			return Result{}, ErrPending
		}
		return Result{}, ErrTrust
	}
	out := s.status("restored-checkpoint")
	out.BackupSHA256 = req.ExpectBackup
	return out, nil
}
