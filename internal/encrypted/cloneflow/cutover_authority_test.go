//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/journalstore"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/pullflow"
)

// R models a single operator and two managed writers. The old publication
// endpoint, job scheduler, credential retirement and writer acknowledgments
// are synthetic local authority records. No remote is configured in Git.
type cutoverWriter struct {
	Owner, Grant, Job, Tip          string
	LocalCommit, Transfer, Recovery string
}

type cutoverInventory struct {
	Endpoint, Branch, Tip, History          string
	Writers                                 [2]cutoverWriter
	Backup, RecoveryOwner, DisclosureReview string
}

func (i cutoverInventory) settled(reported cutoverInventory) bool {
	if reported != i || i.Endpoint == "" || i.Branch != "refs/heads/local" || i.Tip == "" ||
		i.History == "" || i.Backup == "" || i.RecoveryOwner == "" || i.DisclosureReview == "" {
		return false
	}
	for _, w := range i.Writers {
		if w.Owner == "" || w.Grant == "" || w.Job == "" || w.Tip != i.Tip ||
			w.LocalCommit != "" || w.Transfer != "" || w.Recovery != "" {
			return false
		}
	}
	a, b := i.Writers[0], i.Writers[1]
	return a.Owner != b.Owner && a.Grant != b.Grant && a.Job != b.Job
}

// One durable operator decision controls both routes. A crash while frozen
// leaves an owner but no publication capability. There is no reverse edge.
type cutoverPhase uint64

const (
	cutoverOld cutoverPhase = iota + 1
	cutoverFrozen
	cutoverSeeded
	cutoverVerified
	cutoverSwitched
	cutoverPilot
	cutoverBound
	cutoverExposed
	cutoverChecking
	cutoverLive
)

type cutoverState struct {
	Phase          cutoverPhase
	Source         cutoverInventory
	Seed           cutoverSeed
	Plan           evidence.Plan
	Request, Reply []byte
	Comparison     string
	Permit         cutoverPermit
	Decision       datajournal.Request
	Flight         datajournal.Attempt
	Pilot          datajournal.Receipt
}

type cutoverSeed struct {
	Physical                                  localbare.Identity
	Head, A1                                  evidence.Checkpoint
	Span                                      datajournal.Span
	Operation, CreationReceipt, Audit, Roster string
	Writers                                   [2]string
	Signers                                   [2]string
	Verifier                                  string
	PolicyExpires                             int64
}

// A full D1 has no base. Spell out both OIDs since gitraw.OID deliberately
// keeps its representation private, and RangeOf is for incremental D only.
func cutoverSpan(r bundle.Range) datajournal.Span {
	return datajournal.Span{Format: string(r.Format()), Base: r.Base.String(), Tip: r.Tip.String(), Length: r.Length, Digest: r.Digest}
}

func (s cutoverSeed) covers(source cutoverInventory, r bundle.Range) bool {
	return r.Base == (gitraw.OID{}) && r.Tip.Valid() && r.Tip.String() == source.Tip &&
		r.Length > 0 && r.Length <= min(1<<30, bundle.SyntheticLimits().PackageBytes) &&
		s.Span == cutoverSpan(r) && s.Head.Inner == s.Span.Format && s.Head.Tip == source.Tip &&
		s.Head.Sequence == 3 && s.Head.Record != s.Head.Policy && s.Head.Target == "" &&
		s.Head.Destination != source.Endpoint && s.A1.Sequence == 1 && s.A1.Binding == s.Head.Binding &&
		s.Physical != (localbare.Identity{}) && s.Operation != "" && s.CreationReceipt != "" &&
		s.Audit != "" && s.Roster != "" && s.Verifier != "" && s.Writers[0] != s.Writers[1] &&
		s.Signers[0] != "" && s.Signers[1] != "" && s.Signers[0] != s.Signers[1]
}

func (s cutoverState) owner() string {
	if s.Phase >= cutoverSwitched {
		return s.Seed.Head.Destination
	}
	return s.Source.Endpoint
}

// Phase and evidence are one CAS image. Neither a grant nor a bare phase
// number can stand in for the preceding verification and pilot receipts.
func (s cutoverState) valid() bool {
	if s.Phase < cutoverOld || s.Phase > cutoverLive || !s.Source.settled(s.Source) {
		return false
	}
	if s.Phase >= cutoverSeeded {
		if len(s.Request) == 0 || s.Seed.Head.Destination == s.Source.Endpoint ||
			s.Plan.Subject != s.Seed.Head || s.Seed.Head.Tip != s.Source.Tip ||
			s.Seed.Span.Tip != s.Source.Tip || s.Seed.Span.Base != "" ||
			s.Plan.Scope != membershipDigest("cutover final", s.Source, s.Seed) {
			return false
		}
	} else if s.Seed != (cutoverSeed{}) || s.Plan != (evidence.Plan{}) || len(s.Request) != 0 {
		return false
	}
	if (s.Phase >= cutoverVerified) != (len(s.Reply) != 0) ||
		(s.Phase >= cutoverSwitched) != (s.Comparison != "") {
		return false
	}
	if !s.validFlight() {
		return false
	}
	if s.Phase < cutoverChecking {
		return s.Pilot == (datajournal.Receipt{})
	}
	return s.Pilot.Attempt == s.Flight.Attempt && s.Pilot.Operation == s.Flight.Child.Operation &&
		s.Pilot.Child == s.Flight.Child && s.Pilot.Parent == s.Seed.Head && s.Pilot.Head == s.Pilot.Child.Head &&
		s.Pilot.Head.Binding == s.Seed.Head.Binding && s.Pilot.Head.Sequence == s.Seed.Head.Sequence+1 &&
		s.Pilot.Child.Range.Base == s.Source.Tip && s.Pilot.Occurrences == 1
}

// The old grants/jobs remain in the audit inventory, never in the new ACL.
// The pilot has no standing permission. Only its original in-process
// capability can drive the reserved request before exposure.
func (s cutoverState) allows(endpoint, principal string) bool {
	if endpoint == "" || endpoint != s.owner() || principal == "" {
		return false
	}
	switch s.Phase {
	case cutoverOld:
		return principal == s.Source.Writers[0].Grant || principal == s.Source.Writers[1].Grant
	case cutoverLive:
		return principal == s.Seed.Writers[0] || principal == s.Seed.Writers[1]
	}
	return false
}

// Every read reopens the private on-disk CAS store. Only the independent
// synthetic witness survives outside it. Interruptions drop controller
// handles in process, not the operator's slot, approval records or keys.
type cutoverAuthority struct {
	dir  string
	slot *witness
}

func cutoverImage(s cutoverState) ([]byte, datajournal.Seal) {
	if s.Phase == 0 {
		return nil, datajournal.Seal{}
	}
	b, err := json.Marshal(s)
	if err != nil {
		panic("invalid synthetic authority image")
	}
	return b, datajournal.Seal{Generation: uint64(s.Phase), Digest: sha256.Sum256(b)}
}

func (a cutoverAuthority) advance(ctx context.Context, before, after cutoverState) error {
	if after.Phase != before.Phase+1 || !after.valid() ||
		before.Phase != 0 && before.Source != after.Source ||
		before.Phase >= cutoverSeeded && (before.Seed != after.Seed || before.Plan != after.Plan || !bytes.Equal(before.Request, after.Request)) ||
		before.Phase >= cutoverVerified && !bytes.Equal(before.Reply, after.Reply) ||
		before.Phase >= cutoverSwitched && before.Comparison != after.Comparison ||
		before.Phase >= cutoverPilot && before.Permit != after.Permit ||
		before.Phase >= cutoverBound && before.Decision != after.Decision ||
		before.Phase >= cutoverExposed && before.Flight != after.Flight ||
		before.Phase >= cutoverChecking && before.Pilot != after.Pilot {
		return ErrTrust
	}
	store, _, err := journalstore.Data(a.dir, a.slot)
	if err != nil {
		return err
	}
	_, old := cutoverImage(before)
	raw, next := cutoverImage(after)
	return store.CompareAndSwap(ctx, old, next, raw)
}

func (a cutoverAuthority) read(ctx context.Context) (cutoverState, error) {
	var s cutoverState
	store, anchor, err := journalstore.Data(a.dir, a.slot)
	if err != nil {
		return s, err
	}
	raw, err := store.Load(ctx)
	if err != nil || json.Unmarshal(raw, &s) != nil || !s.valid() {
		return cutoverState{}, ErrTrust
	}
	seal, err := anchor.Load(ctx)
	want, key := cutoverImage(s)
	if err != nil || seal != key || !bytes.Equal(raw, want) {
		return cutoverState{}, ErrTrust
	}
	return s, nil
}

func (a cutoverAuthority) check(t *testing.T, phase cutoverPhase, old cutoverInventory, target string, writers [2]string) cutoverState {
	t.Helper()
	s, err := a.read(t.Context())
	must(t, err)
	if s.Phase != phase || s.Source != old || old.Endpoint == target ||
		(phase < cutoverSwitched && s.owner() != old.Endpoint) || (phase >= cutoverSwitched && s.owner() != target) {
		t.Fatal("wrong authoritative destination after reopen")
	}
	for n, w := range old.Writers {
		plain, encrypted := s.allows(old.Endpoint, w.Grant), s.allows(target, writers[n])
		if plain != (phase == cutoverOld) || encrypted != (phase == cutoverLive) ||
			s.allows(target, w.Grant) || s.allows(old.Endpoint, writers[n]) || plain && encrypted {
			t.Fatal("wrong publication authority or reused grant")
		}
	}
	return s
}

func cutoverLock(t *testing.T, dir string) *os.File {
	t.Helper()
	fd, err := os.Open(dir)
	must(t, err)
	t.Cleanup(func() { fd.Close() })
	must(t, syscall.Flock(int(fd.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	return fd
}

// Require both the original physical directory and actual exclusion. All
// synthetic operators cooperate with flock. This cannot fence a rogue Git.
func cutoverLocked(fd *os.File, path string) bool {
	held, err := fd.Stat()
	if err != nil || !held.IsDir() {
		return false
	}
	named, err := os.Lstat(path)
	if err != nil || !named.IsDir() || !os.SameFile(held, named) {
		return false
	}
	other, err := os.Open(path)
	if err != nil {
		return false
	}
	defer other.Close()
	info, err := other.Stat()
	if err != nil || !os.SameFile(held, info) ||
		syscall.Flock(int(other.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != syscall.EWOULDBLOCK {
		return false
	}
	// A conflicting lock alone says nothing about its owner. Only the
	// original open file description can reaffirm the exclusive lock.
	return syscall.Flock(int(fd.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}

// The source, backup restoration and independent checkout must reproduce
// the same complete audit, ordered commit IDs, index and object inventory.
func cutoverHistory(t *testing.T, dir, tip string) string {
	t.Helper()
	ctx := t.Context()
	checkClean(t, dir, tip)
	store, err := managedread.Open(ctx, dir)
	must(t, err)
	must(t, pullflow.RequireIdle(store.Repository()))
	a, err := store.AuditAccepted(ctx)
	must(t, err)
	if !a.Raw.Complete || len(a.Raw.Findings) != 0 || a.Tip != tip || len(a.Audits) != 4 ||
		len(a.Snapshots) != len(a.Audits) || a.Validation.Status != checker.StatusComplete || a.Validation.HasErrors() ||
		len(git(t, dir, "--no-optional-locks", "status", "--porcelain", "--ignored", "--untracked-files=all")) != 0 {
		t.Fatal("incomplete or dirty synthetic history")
	}
	for _, step := range a.Audits {
		if step.Validation.Status != checker.StatusComplete || step.Validation.HasErrors() {
			t.Fatal("unaudited transition")
		}
	}
	return membershipDigest("cutover history", tip, a.Audits, a.Validation,
		git(t, dir, "rev-list", "--objects", "--no-object-names", "HEAD"), git(t, dir, "ls-files", "-s", "-z"))
}

// A single-branch offline backup. Unbundle directly into a new private
// repository with no alternates, remote configuration or network protocol.
func cutoverBackup(t *testing.T, source string, tip gitraw.OID) (string, string) {
	t.Helper()
	path := filepath.Join(private(t), "offline.bundle")
	git(t, source, "bundle", "create", "--version=3", path, "refs/heads/local")
	dest := private(t)
	git(t, dest, "init", "-q", "--template=", "--object-format="+string(tip.Format()), "-b", "local")
	git(t, dest, "bundle", "verify", path)
	if string(git(t, dest, "bundle", "unbundle", path)) != tip.String()+" refs/heads/local\n" {
		t.Fatal("unexpected backup ref")
	}
	git(t, dest, "update-ref", "refs/heads/local", tip.String(), "")
	git(t, dest, "read-tree", tip.String())
	git(t, dest, "checkout-index", "--all")
	compareCheckouts(t, source, dest)
	return path, dest
}
