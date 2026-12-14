// Package pullflow implements verified, merge-free incoming synchronization.
// Network acquisition is kept separate from local publication and every
// divergent local changeset is accepted through the managed writer.
package pullflow

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/ontopix/engram/internal/changeset"
	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/managedwrite"
	"github.com/ontopix/engram/internal/rendezvous"
	"github.com/ontopix/engram/internal/treeimage"
)

type State string

const (
	UpToDate      State = "up-to-date"
	FastForwarded State = "fast-forwarded"
	Replayed      State = "replayed"
	Conflict      State = "conflict"
	Rejected      State = "rejected"
	Aborted       State = "aborted"
	// Fresh: pull --if-stale found a recent integration of the selected
	// remote branch and did not contact the remote.
	Fresh State = "fresh"
)

// Result is the closed pull result from CLI contract section 10.1.
type Result struct {
	State               State                      `json:"state"`
	Remote              string                     `json:"remote"`
	RemoteRef           string                     `json:"remote_ref"`
	Before              managedread.GitState       `json:"before"`
	After               managedread.GitState       `json:"after"`
	Fetched             int                        `json:"fetched"`
	Replayed            int                        `json:"replayed"`
	Conflicts           []string                   `json:"conflicts"`
	Changes             []changeset.Change         `json:"changes"`
	Validation          checker.Result             `json:"validation"`
	CandidateValidation *checker.Result            `json:"candidate_validation"`
	Audits              []managedread.HistoryAudit `json:"audits"`

	// RemoteTip is the exact incoming tip this pull observed and audited, or
	// empty when the remote branch was absent or never observed. Cause says
	// why a conflict or rejection stopped the pull. Neither is part of the
	// pull protocol result; synchronization adapters use them.
	RemoteTip string `json:"-"`
	Cause     Cause  `json:"-"`
	// URL is the exact selected remote location; it is not part of the
	// protocol result.
	URL string `json:"-"`
}

// Cause is the closed reason a pull stopped with a conflict or rejection.
type Cause string

const (
	CauseNone            Cause = ""
	CauseContent         Cause = "content"
	CauseUnrelated       Cause = "unrelated-history"
	CauseLocalLineage    Cause = "local-lineage"
	CauseIncomingLineage Cause = "incoming-lineage"
	CauseCandidate       Cause = "candidate"
)

type ErrorKind string

const (
	ErrorUsage       ErrorKind = "usage"
	ErrorCancelled   ErrorKind = "cancelled"
	ErrorRepository  ErrorKind = "repository"
	ErrorCapability  ErrorKind = "capability"
	ErrorTrust       ErrorKind = "trust"
	ErrorHook        ErrorKind = "hook"
	ErrorNetwork     ErrorKind = "network"
	ErrorConflict    ErrorKind = "conflict"
	ErrorConcurrency ErrorKind = "concurrency"
	ErrorIntegration ErrorKind = "integration"
	ErrorIO          ErrorKind = "io"
	ErrorOperational ErrorKind = "operational"
)

var (
	// ErrRemoteMoved identifies a remote branch that changed between the
	// fetch and its confirming observation. Nothing local changed; a caller
	// may observe and fetch again.
	ErrRemoteMoved = errors.New("remote ref changed while it was fetched")
	// ErrRemoteAbsent identifies a selected remote branch observed absent.
	ErrRemoteAbsent     = errors.New("selected remote branch is absent")
	ErrActiveReplay     = errors.New("a pull replay is already active")
	ErrNoActiveReplay   = errors.New("no pull replay is active")
	ErrUnrelated        = errors.New("unrelated local changes prevent synchronization")
	ErrUnrelatedHistory = errors.New("local and incoming histories have no common ancestor")
	ErrRecovery         = errors.New("pull recovery is required")
)

// Mutation records known local effects when a failure occurs after workflow
// state may have been published.
type Mutation struct {
	Durable          bool
	LocalRefs        []RefMutation
	Head             *HeadMutation
	CheckoutChanged  bool
	RecoveryRequired bool
}

type RefMutation struct {
	Ref    string
	Before *string
	After  *string
}

type HeadMutation struct {
	Before managedread.GitState
	After  managedread.GitState
}

type RecoveryResult struct {
	Needed           bool      `json:"needed"`
	Performed        bool      `json:"performed"`
	Durable          bool      `json:"durable"`
	CheckoutChanged  bool      `json:"checkout_changed"`
	RecoveryRequired bool      `json:"recovery_required"`
	Mutation         *Mutation `json:"-"`
}

// RecoveryExpectation binds recovery to one canonical pull transition
// inspected by an external recovery coordinator.
type RecoveryExpectation struct {
	OwnerToken  string
	StateSHA256 string
}

type Error struct {
	Kind      ErrorKind
	Operation string
	Mutation  *Mutation
	Err       error
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	message := string(e.Kind)
	if e.Operation != "" {
		message += ": " + e.Operation
	}
	if e.Err != nil {
		message += ": " + e.Err.Error()
	}
	return message
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func KindOf(err error) ErrorKind {
	var typed *Error
	if errors.As(err, &typed) {
		return typed.Kind
	}
	return ""
}

func MutationOf(err error) *Mutation {
	if err == nil {
		return nil
	}
	if typed, ok := err.(*Error); ok && typed.Mutation != nil {
		return typed.Mutation
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, nested := range joined.Unwrap() {
			if mutation := MutationOf(nested); mutation != nil {
				return mutation
			}
		}
		return nil
	}
	return MutationOf(errors.Unwrap(err))
}

func typed(kind ErrorKind, operation string, err error) error {
	if err == nil {
		err = errors.New("unknown pull failure")
	}
	return &Error{Kind: kind, Operation: operation, Err: err}
}

// ManagedWriter is the deliberately small adapter to M4 acceptance. It keeps
// pullflow tests deterministic and prevents workflow state from depending on
// managedwrite.Engine internals.
type ManagedWriter interface {
	Commit(context.Context, managedwrite.Request) (*managedwrite.Result, error)
	CommitImage(context.Context, managedwrite.ImageRequest) (*managedwrite.Result, error)
}

type Phase string

const (
	PhaseFetched                 Phase = "fetched"
	PhaseReplayPlanPublished     Phase = "replay-plan-published"
	PhaseReplayStatePublished    Phase = "replay-state-published"
	PhaseReplayActivated         Phase = "replay-activated"
	PhaseDraftPublished          Phase = "draft-published"
	PhaseReplayCommitted         Phase = "replay-committed"
	PhaseReplayUpdatePublished   Phase = "replay-update-published"
	PhaseReplayUpdatePlan        Phase = "replay-update-plan"
	PhaseReplayUpdateState       Phase = "replay-update-state"
	PhaseTransitionPublished     Phase = "transition-published"
	PhaseReplayTerminalPublished Phase = "replay-terminal-published"
	PhaseFinalizing              Phase = "finalizing"
	PhaseAborting                Phase = "aborting"
	PhaseReplayTransitioned      Phase = "replay-transitioned"
	PhaseReplayStateRemoved      Phase = "replay-state-removed"
	PhaseReplayPlanRemoved       Phase = "replay-plan-removed"
	PhaseReplayTerminalRemoved   Phase = "replay-terminal-removed"
	PhaseFastForwarding          Phase = "fast-forwarding"
	PhaseRefUpdated              Phase = "ref-updated"
	PhaseHeadUpdated             Phase = "head-updated"
	PhaseIndexUpdated            Phase = "index-updated"
	PhaseWorktreeUpdated         Phase = "worktree-updated"
	PhaseRecoveryLeased          Phase = "recovery-leased"
)

// Puller owns the network environment, the M4 writer, and deterministic fault
// seams. A nil environment inherits the host after stripping Git/engram
// overlays. Fault runs after a named durable boundary.
type Puller struct {
	Writer      ManagedWriter
	Environment []string
	LookPath    func(string) (string, error)
	TempRoot    string
	Fault       func(Phase) error
	// NetworkTimeout bounds each network Git step; zero selects
	// networkgit.DefaultStepTimeout.
	NetworkTimeout time.Duration

	// afterRewriteCheck is a deterministic security race seam. Production
	// pullers leave it nil. Repository-local URL rewrites appearing after this
	// point cannot affect commands running in the private Git context.
	afterRewriteCheck func()

	// releaseReplayLease is a per-controller fault seam for the terminal
	// cleanup ordering. Production pullers use RecoveryLease.Release directly.
	releaseReplayLease func(*rendezvous.RecoveryLease) error

	run commandRunner
	mu  sync.Mutex

	// abortDraft is the staged image an automatic abort may discard. It is
	// set only while abortLocked holds mu and the transition rechecks it under
	// the rendezvous locks.
	abortDraft treeimage.Image
}

type commandRunner func(context.Context, string, string, []string, []byte, ...string) commandResult

func New(writer ManagedWriter) *Puller { return &Puller{Writer: writer} }

func (p *Puller) releaseTerminalLease(lease *rendezvous.RecoveryLease) error {
	if p != nil && p.releaseReplayLease != nil {
		return p.releaseReplayLease(lease)
	}
	return lease.Release()
}

func (p *Puller) checkpoint(phase Phase) error {
	if p == nil || p.Fault == nil {
		return nil
	}
	if err := p.Fault(phase); err != nil {
		return fmt.Errorf("fault after %s: %w", phase, err)
	}
	return nil
}

func stringPointer(value string) *string {
	copy := value
	return &copy
}

func cloneString(value *string) *string {
	if value == nil {
		return nil
	}
	return stringPointer(*value)
}
