//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

// Package offlinepull performs experimental draft.2 integration on isolated
// worktrees. It has no transport, key material, credentials or grants.
//
// # Local capabilities
//
// Use a dedicated, host-owned 0700 root on a local volume on Darwin arm64
// or Linux amd64/arm64. The host must ensure local backing for every mount.
// The canonical checkout must have its own .git directory, a born local
// branch, loose objects and refs, a normal index and E4-compatible local
// configuration. PATH must select the trusted system Git. The host provides
// exclusive custody, private temporary space and resource limits. No other
// writers, configuration changes or direct replay commands may intervene.
// The bridge creates the usual advisory lock metadata even for a no-op.
//
// E4 readers and dedicated managed stores without remotes need no writer
// for fast-forward, equality or local-ahead. Run never provisions one.
// For replay use the standard pre-commit guard, no hooksPath override,
// a local identity and an external hooks.Registry. To provision a new E4
// writer call pullflow.PrepareEncryptedWriter immediately after verifying
// the installation receipt and before Run creates lock metadata. Never
// provision an existing user checkout. The ed25519lab profile retains
// its synthetic .invalid email restriction. Replay admits only empty
// preparation-hook sets. Abort needs no writer.
//
// # Host contract
//
// Inject pullflow.EncryptedLab{Registry: registry} as Bridge.Local in the
// composition root. Pass the last received bundle.Verified and
// independently pinned Target to Run with Integrate and a zero replay ID.
// Authorize verifies the exact binding, checkpoint, operation, range,
// original branch, live policy and local action against protected state.
// Guard checks the whole binding and original ordered range for holds.
// Each check sequence runs Authorize, Guard, checkout isolation, index and
// presentation checks, the adapter's blocking recheck, then Final. Final
// must revalidate the exact Decision using a fresh protected host clock
// sample. Reject unavailable time, a sample below any applicable protected
// floor, or a sample at or beyond expiry. Never reuse an earlier sample.
// All three callbacks are mandatory, local, repeatable and fail closed.
// Keep host policy and holds serialized across all clones for the entire
// call. Run acquires the clone lock and never changes the host checkpoint.
//
// The sequence runs before object comparison, again immediately before
// importing a missing batch, and after the installed audit and any replay
// inspection, immediately before dispatch (including a no-op). Unrelated
// histories stop after the first sequence. Final authorizes entry to one
// local operation. It does not sample time inside each object write, replay
// step or ref update. A refusal at dispatch leaves any imported objects
// unreachable from the accepted branch and returns ErrAuthority.
//
// For a conflict or rejected draft retain Result.Replay with Target in
// protected host state. Scoped controllers also retain Result.Inventory
// for local Resume without another acquisition. Independently
// approve the exact SHA-256 of the live index for the requested action.
// Continue accepts the complete staged resolution. Abort discards the
// authorized draft. Neither action releases holds. Interrupted operations,
// lost replay evidence and ErrUncertain require independent inspection.
// A late refusal can leave audited unreachable objects. Never infer
// completion, permission to retry or publication from object presence.
package offlinepull

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ontopix/engram/internal/advisorylock"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/offlinepull/localrepo"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/syncstate"
)

var (
	ErrInvalid   = errors.New("offline integration: invalid input")
	ErrAuthority = errors.New("offline integration: authority unavailable")
	ErrGuard     = errors.New("offline integration: protected or uncertain range")
	ErrBlocked   = errors.New("offline integration: local state blocked")
	ErrAudit     = errors.New("offline integration: incomplete object audit")
	ErrUncertain = errors.New("offline integration: inspect local effects before retry")
)

type Action string

const (
	Integrate Action = "integrate"
	Continue  Action = "continue"
	Abort     Action = "abort"
)

// Target is an independent host expectation. Original always names the
// accepted branch tip before integration, even while HEAD is private.
type Target struct {
	// Scoped identifies the single-record scoped profile. Its sequence
	// counts data publications directly, without draft.2 A/P entries.
	Scoped       bool
	Root, Branch string
	Original     gitraw.OID
	Checkpoint   evidence.Checkpoint
	OperationID  string
	Span         bundle.Range
}

// Decision is private. Transform contains EVERY original local source in
// order before any changeset computation, including satisfied and previously
// replayed sources. Abort checks the same range and never releases a hold.
// Index identifies the exact staged resolution or draft to be discarded.
type Decision struct {
	Target
	Action        Action
	Replay, Index [32]byte
	Common        gitraw.OID
	Transform     []gitraw.OID
}

// Check runs synchronously under the clone operation lock. Only nil permits
// proceeding. The host must serialize binding changes across clones, pin the
// checkout and received record, and check live policy, clock, recovery,
// outstanding intents, holds and explicit resolution authority locally.
type Check func(context.Context, Decision) error

// Adapter is implemented by pullflow.EncryptedLab. The composition root
// injects it so this package never imports a network-capable controller.
// The gate controls both the import of missing objects and final dispatch.
type Adapter interface {
	ApplyLab(ctx context.Context, store *managedread.Store, action string, original managedread.GitState,
		raw *gitraw.Audit, binding, replay [32]byte,
		gate func(common gitraw.OID, sources []gitraw.OID, importMissing bool, recheck func() error) error,
	) (state string, replayed int, conflicts []string, retained [32]byte, err error)
}

type scopedAdapter interface {
	ApplyScoped(context.Context, *managedread.Store, string, managedread.GitState, *bundle.Line, [32]byte, [32]byte,
		func(gitraw.OID, []gitraw.OID, bool, func() error) error) (string, int, []string, [32]byte, error)
}

type Bridge struct {
	Local            Adapter
	Authorize, Guard Check
	// Final checks live authority and protected time after all blocking
	// checks. It must leave the checkout and the reviewed decision intact.
	Final Check
}

// Result is private local evidence. HEAD can be a private conflict branch.
// Incoming is the audited inner tip. Outer never enters inner Git operations.
type Result struct {
	State                 string
	Outer, Incoming, Head gitraw.OID
	Replayed              int
	Conflicts             []string
	Replay                [32]byte
	Inventory             [32]byte
}

func (Target) Format(f fmt.State, _ rune)   { io.WriteString(f, "[private integration target]") }
func (Target) MarshalJSON() ([]byte, error) { return nil, ErrInvalid }
func (Result) Format(f fmt.State, _ rune)   { io.WriteString(f, "[private integration result]") }
func (Result) MarshalJSON() ([]byte, error) { return nil, ErrInvalid }

var refPart = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)

func branch(s string) bool {
	if len(s) > 1024 || !strings.HasPrefix(s, "refs/heads/") {
		return false
	}
	for p := range strings.SplitSeq(s, "/") {
		if !refPart.MatchString(p) || p[0] == '.' || strings.Contains(p, "..") || strings.HasSuffix(p, ".") || strings.HasSuffix(p, ".lock") {
			return false
		}
	}
	return true
}

func id(s string, n int) bool {
	return n > 0 && len(s) == n && strings.Trim(s, "0") != "" && strings.Trim(s, "0123456789abcdef") == ""
}

func (t Target) valid() bool {
	c := t.Checkpoint
	sequence := !t.Scoped && c.Sequence >= 3 && c.Epoch > 0 && c.Epoch <= 4096 && c.Epoch <= c.Revision && c.Revision <= (c.Sequence-1)/2
	if t.Scoped {
		sequence = c.Sequence >= 1 && c.Revision == c.Sequence && c.Epoch == c.Sequence
	}
	return t.OperationID != "" &&
		t.Span.Tip.Valid() && t.Original.Valid() && t.Original.Format() == t.Span.Format() &&
		filepath.IsAbs(t.Root) && filepath.Clean(t.Root) == t.Root && branch(t.Branch) && !strings.HasPrefix(t.Branch, "refs/heads/engram-pull/") &&
		c.Tip == t.Span.Tip.String() && c.Inner == string(t.Span.Format()) && c.Target == "" && c.Deadline == 0 &&
		sequence &&
		(c.Record != c.Policy || c.Revision > 1) && branch(c.Ref) && id(c.Commit, gitraw.ObjectFormat(c.Outer).HexWidth()) &&
		id(c.Channel, 32) && id(c.Root, 64) && id(c.Destination, 64) && id(c.Record, 64) && id(c.Policy, 64)
}

func (t Target) binding() [32]byte {
	// OID has private fields. Encode its canonical spelling explicitly.
	profile := "offlinepull/draft.2"
	if t.Scoped {
		profile = "offlinepull/scoped-v1"
	}
	data, _ := json.Marshal([]any{profile, t.Root, t.Branch, t.Original.String(), t.Checkpoint,
		t.OperationID, t.Span.Base.String(), t.Span.Length, t.Span.Digest})
	return sha256.Sum256(data)
}

// Run requires a zero replay for Integrate. Continue and Abort require the
// exact retained pair digest and the same original Target. This method owns
// the clone lock. Callers must not already hold it.
func (b Bridge) Run(ctx context.Context, action Action, t Target, received *bundle.Verified, replay [32]byte) (out Result, err error) {
	if received == nil || received.OperationID() != t.OperationID || received.Range() != t.Span {
		return Result{}, ErrInvalid
	}
	return b.run(ctx, action, t, received, replay, [32]byte{})
}

// Resume re-audits only a scoped replay's already imported objects. Both
// digests and the exact original Target must come from protected state.
// No new target, import, remote access or policy change is authorized.
func (b Bridge) Resume(ctx context.Context, action Action, t Target, replay, inventory [32]byte) (Result, error) {
	if !t.Scoped || (action != Continue && action != Abort) || inventory == [32]byte{} {
		return Result{}, ErrInvalid
	}
	return b.run(ctx, action, t, nil, replay, inventory)
}

func (b Bridge) run(ctx context.Context, action Action, t Target, received *bundle.Verified, replay, expected [32]byte) (out Result, err error) {
	if ctx == nil || !t.valid() || b.Local == nil || b.Authorize == nil || b.Guard == nil || b.Final == nil ||
		(action != Integrate && action != Continue && action != Abort) || (action == Integrate) != (replay == [32]byte{}) {
		return Result{}, ErrInvalid
	}
	limits := bundle.SyntheticLimits()
	if t.Scoped {
		limits = bundle.ScopedLimits()
	}
	ctx, cancel := context.WithTimeout(ctx, limits.Timeout)
	defer cancel()
	dir := filepath.Join(t.Root, ".git")
	inspect := localrepo.Inspect
	if t.Scoped {
		inspect = localrepo.InspectScoped
	}
	config := inspect(ctx, t.Root)
	if config == nil {
		return Result{}, ErrBlocked
	}
	lock, e := advisorylock.Acquire(ctx, syncstate.OperationLockPath(dir), "offline-integration", 0)
	if e != nil {
		return Result{}, ErrBlocked
	}
	defer func() {
		if lock.Release() != nil {
			out, err = Result{}, ErrUncertain
		}
	}()
	if !bytes.Equal(inspect(ctx, t.Root), config) {
		return Result{}, ErrBlocked
	}
	store, e := managedread.Open(ctx, t.Root)
	if e != nil {
		return Result{}, ErrBlocked
	}
	repo := store.Repository()
	if repo.Root != t.Root || repo.GitDir != dir || repo.CommonGitDir != dir || repo.Head == nil || repo.Format != t.Span.Format() {
		return Result{}, ErrBlocked
	}
	capture := inventory{source: received, left: limits, objects: make(map[gitraw.OID]gitraw.Object)}
	var raw *gitraw.Audit
	adapter, ok := b.Local.(scopedAdapter)
	var line *bundle.Line
	if t.Scoped && ok {
		if received != nil {
			line, e = bundle.CheckedLine(ctx, received, t.Span.Tip)
		} else {
			e = repo.WithBatch(ctx, func(reader gitraw.Reader) error {
				var err error
				line, err = bundle.CheckedLine(ctx, reader, t.Span.Tip)
				return err
			})
		}
		if e != nil {
			return Result{}, ErrAudit
		}
		capture.line = line
	} else {
		if received == nil {
			e = repo.WithBatch(ctx, func(reader gitraw.Reader) error {
				capture.source = reader
				defer func() { capture.source = nil }()
				var err error
				raw, err = gitraw.AuditLineage(ctx, &capture, t.Span.Tip)
				return err
			})
		} else {
			raw, e = gitraw.AuditLineage(ctx, &capture, t.Span.Tip)
		}
		if e != nil || !raw.Complete || len(raw.Findings) != 0 || len(raw.Commits) == 0 {
			return Result{}, ErrAudit
		}
	}
	if received == nil && capture.digest(t) != expected {
		return Result{}, ErrAudit
	}
	captured, e := readIndex(dir)
	if e != nil {
		return Result{}, ErrBlocked
	}
	index := sha256.Sum256(captured)
	decision := Decision{Target: t, Action: action, Replay: replay, Index: index}
	checked := false
	gate := func(common gitraw.OID, sources []gitraw.OID, importMissing bool, recheck func() error) error {
		if importMissing && action != Integrate {
			return ErrBlocked
		}
		decision.Common = common
		check := func() error {
			decision.Transform = slices.Clone(sources)
			if b.Authorize(ctx, decision) != nil {
				return ErrAuthority
			}
			decision.Transform = slices.Clone(sources)
			if b.Guard(ctx, decision) != nil {
				return ErrGuard
			}
			if ctx.Err() != nil || !bytes.Equal(inspect(ctx, t.Root), config) {
				return ErrBlocked
			}
			if current, e := readIndex(dir); e != nil || sha256.Sum256(current) != index {
				// A resolution approves exact bytes. An integration only
				// needs the clean entries it captured: a concurrent git
				// status may have refreshed their stat data.
				if e != nil || action != Integrate {
					return ErrBlocked
				}
				if same, e := managedread.SameIndex(ctx, repo, captured, current); e != nil || !same {
					return ErrBlocked
				}
			}
			// The managed logical status compares file contents. Also
			// reject mode-only edits, including in an unrelated file.
			if !cleanPresentation(ctx, t.Root, action) {
				return ErrBlocked
			}
			if err := recheck(); err != nil {
				return err
			}
			// A guard or the local recheck can outlive the earlier grant.
			// Give Final its own copy of the exact original source range.
			decision.Transform = slices.Clone(sources)
			if b.Final(ctx, decision) != nil {
				return ErrAuthority
			}
			if ctx.Err() != nil {
				return ErrBlocked
			}
			return nil
		}
		if e := check(); e != nil {
			return e
		}
		if !checked {
			if common.Valid() {
				if e := capture.compare(ctx, repo, importMissing, check); e != nil {
					return e
				}
			}
			checked = true
		}
		return nil
	}
	ref, oid := t.Branch, t.Original.String()
	original := managedread.GitState{Ref: &ref, Commit: &oid}
	var state string
	var n int
	var paths []string
	var retained [32]byte
	if line != nil {
		state, n, paths, retained, e = adapter.ApplyScoped(ctx, store, string(action), original, line, t.binding(), replay, gate)
	} else {
		state, n, paths, retained, e = b.Local.ApplyLab(ctx, store, string(action), original, raw, t.binding(), replay, gate)
	}
	if e != nil {
		for _, known := range []error{ErrAuthority, ErrGuard, ErrAudit, ErrBlocked, ErrUncertain} {
			if errors.Is(e, known) {
				return Result{}, known
			}
		}
		if checked {
			return Result{}, ErrUncertain
		}
		return Result{}, ErrBlocked
	}
	if !checked {
		return Result{}, ErrBlocked
	}
	after, e := gitraw.Discover(ctx, t.Root)
	if e != nil || after.Head == nil || after.GitDir != dir || after.CommonGitDir != dir ||
		(retained == [32]byte{} && after.HeadRef != t.Branch) {
		return Result{}, ErrUncertain
	}
	outer, _ := gitraw.ParseOID(gitraw.ObjectFormat(t.Checkpoint.Outer), t.Checkpoint.Commit)
	out = Result{State: state, Outer: outer, Incoming: t.Span.Tip, Head: *after.Head, Replayed: n, Conflicts: paths, Replay: retained}
	if t.Scoped && retained != [32]byte{} {
		out.Inventory = capture.digest(t)
	}
	return out, nil
}

func readIndex(dir string) ([]byte, error) {
	index := filepath.Join(dir, "index")
	info, err := os.Lstat(index)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 32<<20 {
		return nil, ErrBlocked
	}
	return os.ReadFile(index)
}
