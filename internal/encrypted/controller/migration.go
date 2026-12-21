//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"context"
	"path/filepath"
	"time"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/keyfile"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/gitraw"
)

// GitHubRootPlan authorizes only an offline rehearsal or staging operation.
// The host independently pins the existing plaintext main, its reviewed
// one-commit extension and the single owner's public file fingerprint.
type GitHubRootPlan struct {
	Store, Home, Directory             string
	Remote, Plaintext, Accepted, Owner string
}

// StagedRoot names local bytes, never a remote observation. Retain the
// candidate and its digest separately from the directory and the key.
type StagedRoot struct {
	Candidate string `json:"candidate"`
	Digest    string `json:"digest"`
}

type rootStage struct {
	GitHubRootPlan
	receipt StagedRoot
}

// StageGitHubRoot writes a detached, signed root into an empty private
// local reservation. No GitHub transport is opened. An unbound writer in
// its final location acquires a pending flight, never a confirmed pin.
// Publishing the exact reviewed candidate under a lease is a separate
// operator decision. Only authenticated remote recovery can settle it.
func StageGitHubRoot(ctx context.Context, plan GitHubRootPlan, key *keyfile.Material) (StagedRoot, error) {
	if key == nil || !githubRemote(plan.Remote) ||
		!identifier(plan.Plaintext, 40) || !identifier(plan.Accepted, 40) || plan.Accepted == plan.Plaintext ||
		!identifier(plan.Owner, 64) || !filepath.IsAbs(plan.Store) || filepath.Clean(plan.Store) != plan.Store ||
		!filepath.IsAbs(plan.Home) || plan.Home == plan.Directory || !outsideHome(plan.Home, plan.Directory) {
		return StagedRoot{}, ErrConflict
	}
	master, err := keyfile.StateKey(*key)
	if err != nil {
		return StagedRoot{}, ErrTrust
	}
	defer clear(master)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	stage := &rootStage{GitHubRootPlan: plan}
	req := Request{Action: "stage-offline", Home: plan.Home, Store: plan.Store, Remote: plan.Remote, Ref: "refs/heads/main"}
	state, err := runCycle(ctx, req, credential{master: master, key: key}, nil, stage)
	if err != nil {
		return StagedRoot{}, err
	}
	if state.State != "staged" || !state.Recovery || state.Pin != "" || stage.receipt.Candidate == "" {
		return StagedRoot{}, ErrPending
	}
	return stage.receipt, nil
}

func (m *rootStage) run(ctx context.Context, s *session) (Result, error) {
	if s.old != nil || s.keys.StateBinding != ([32]byte{}) || s.member().Pair != m.Owner {
		return Result{}, ErrTrust
	}
	s.state = checkpoint{Root: m.Store, Remote: m.Remote, Ref: s.req.Ref, Anchor: s.member()}
	return s.publish(ctx, nil, nil, nil, m)
}

// Prove that the only raw tree change is an added .engram/pubkeys/owner.pub.
// Comparing raw entries also covers modes, ignored names and empty trees.
func (m *rootStage) validate(ctx context.Context, s *session, v *bundle.Verified, view *image) error {
	tip := v.Range().Tip
	if tip.String() != m.Accepted || s.state.Branch != s.req.Ref || len(view.keys.Scopes()) != 1 ||
		!bytes.Equal(view.files[".engram/pubkeys/owner.pub"], public(s.keys.Public).Bytes()) {
		return ErrTrust
	}
	commit := func(id gitraw.OID) (*gitraw.Commit, error) {
		obj, err := v.ReadObject(ctx, id)
		if err != nil || obj.Type != gitraw.TypeCommit {
			return nil, ErrTrust
		}
		return gitraw.ParseCommit(id.Format(), obj.Data)
	}
	after, err := commit(tip)
	if err != nil || len(after.Parents) != 1 || after.Parents[0].String() != m.Plaintext {
		return ErrConflict
	}
	before, err := commit(after.Parents[0])
	if err != nil {
		return ErrTrust
	}
	return onlyOwnerAdded(ctx, v, before.Tree, after.Tree)
}

func onlyOwnerAdded(ctx context.Context, reader gitraw.Reader, old, next gitraw.OID) error {
	read := func(id gitraw.OID) ([]gitraw.TreeEntry, error) {
		obj, err := reader.ReadObject(ctx, id)
		if err != nil || obj.Type != gitraw.TypeTree {
			return nil, ErrTrust
		}
		return gitraw.ParseTree(id.Format(), obj.Data)
	}
	for _, name := range []string{".engram", "pubkeys"} {
		a, err := read(old)
		if err != nil {
			return ErrTrust
		}
		b, err := read(next)
		if err != nil {
			return ErrTrust
		}
		var left, right gitraw.OID
		i := 0
		for _, entry := range b {
			if string(entry.Name) == name {
				if entry.Mode != gitraw.ModeDirectory {
					return ErrTrust
				}
				right = entry.OID
				if name == "pubkeys" {
					continue
				}
				if i >= len(a) || string(a[i].Name) != name || a[i].Mode != entry.Mode {
					return ErrTrust
				}
				left = a[i].OID
			} else if i >= len(a) || !bytes.Equal(a[i].Name, entry.Name) || a[i].OID != entry.OID || a[i].Mode != entry.Mode {
				return ErrTrust
			}
			i++
		}
		if i != len(a) || !right.Valid() {
			return ErrTrust
		}
		old, next = left, right
	}
	files, err := read(next)
	if err != nil || len(files) != 1 || files[0].Mode != gitraw.ModeRegular || string(files[0].Name) != "owner.pub" {
		return ErrTrust
	}
	return nil
}

func (m *rootStage) open(ctx context.Context, s *session) error {
	b := s.binding()
	id, err := localbare.CreatePersistent(ctx, m.Directory, b)
	if err != nil {
		return err
	}
	tr, err := localbare.OpenPersistent(ctx, m.Directory, b, id)
	if err != nil {
		return err
	}
	// The local reservation is disposable. Never write its physical ID
	// into the pending GitHub checkpoint.
	s.client = outergit.Client{Binding: b, Transport: tr, Verify: func(call context.Context, b outergit.Binding, line []outergit.Entry) error {
		_, err := s.verify(call, b, line)
		return err
	}}
	return nil
}

func (m *rootStage) review(ctx context.Context, s *session, p publication, source *bundle.Verified) (Result, error) {
	line, err := s.reacquire(ctx, p)
	if err != nil || len(line) != 1 {
		return Result{}, ErrPending
	}
	rs := make(rings)
	defer rs.clear()
	verified, _, err := s.full(ctx, line, rs, 0)
	if err != nil || verified.Range() != source.Range() || verified.CheckLocal(ctx, m.Store) != nil {
		return Result{}, ErrPending
	}
	current, err := s.accepted(ctx, false)
	if err != nil || current != source.Range().Tip || ctx.Err() != nil {
		return Result{}, ErrPending
	}
	m.receipt = StagedRoot{Candidate: p.id, Digest: p.digest}
	return s.status("staged"), nil
}
