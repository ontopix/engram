// Package clonesync keeps one clone in step with one remote branch. It
// composes the existing synchronizer operations, never replacing them:
// incoming history is fetched, audited, and integrated exactly as pull does,
// and publication is the same audited, conditional fast-forward as push.
// Its own policy is the bounded repetition of that cycle when the remote
// moves, and the recovery of a clean clone when integration stops.
//
// Callers hold the clone's operation lock for the whole call.
package clonesync

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/changeset"
	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/networkgit"
	"github.com/ontopix/engram/internal/pullflow"
	"github.com/ontopix/engram/internal/remoteselect"
	"github.com/ontopix/engram/internal/syncflow"
	"github.com/ontopix/engram/internal/syncgrant"
	"github.com/ontopix/engram/internal/syncstate"
)

// State is the closed set of complete synchronization outcomes.
type State string

const (
	// Synced: the clone and the remote branch now name the same accepted
	// commit, and this call fetched, integrated, or published something.
	Synced State = "synced"
	// UpToDate: they already named the same commit; nothing changed.
	UpToDate State = "up-to-date"
	// Conflict: integration stopped on a conflict that needs a resolution.
	Conflict State = "conflict"
	// Rejected: validation or the remote refused; nothing was published.
	Rejected State = "rejected"
	// Indeterminate: whether the remote accepted the publication is unknown.
	Indeterminate State = "indeterminate"
)

// ReplayDisposition says what happened to a pull replay that stopped.
type ReplayDisposition string

const (
	ReplayNone     ReplayDisposition = "none"
	ReplayAborted  ReplayDisposition = "aborted"
	ReplayRetained ReplayDisposition = "retained"
)

// Commit is one local accepted commit named by a stop report.
type Commit struct {
	ID      string `json:"id"`
	Base    string `json:"base"`
	Message string `json:"message"`
}

// Stop explains a conflict or rejection and how to continue.
type Stop struct {
	// Cause is content, candidate, unrelated-history, local-lineage,
	// incoming-lineage, remote-policy, or remote-deleted.
	Cause   string             `json:"cause"`
	Paths   []string           `json:"paths"`
	Records []string           `json:"records"`
	Source  *Commit            `json:"source"`
	Changes []changeset.Change `json:"changes"`
	// LocalTip is the local accepted commit when the stopping attempt began.
	LocalTip  *string           `json:"local_tip"`
	RemoteTip *string           `json:"remote_tip"`
	Replay    ReplayDisposition `json:"replay"`
	// Next lists the commands that continue from this state, in order. They
	// assume the same store selection as the invocation.
	Next []string `json:"next"`
	// Hint is unstable human guidance.
	Hint string `json:"hint"`
}

// Result is the complete synchronization result.
type Result struct {
	State     State  `json:"state"`
	Remote    string `json:"remote"`
	RemoteRef string `json:"remote_ref"`
	Attempts  int    `json:"attempts"`
	// Before is the accepted state when synchronization began; After is the
	// state HEAD names now.
	Before managedread.GitState `json:"before"`
	After  managedread.GitState `json:"after"`
	// RemoteBefore is the remote tip first observed; RemoteAfter is the last
	// remote tip known, nil when observed absent or unknown.
	RemoteBefore *string `json:"remote_before"`
	RemoteAfter  *string `json:"remote_after"`
	Fetched      int     `json:"fetched"`
	Replayed     int     `json:"replayed"`
	Published    int     `json:"published"`
	Stop         *Stop   `json:"stop"`
	// Validation is the last history audit performed, or nil when the call
	// needed none because the remote already named the local tip.
	Validation *checker.Result `json:"validation"`
}

// ErrorKind mirrors the CLI error classes.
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

// Reason refines an error for automated callers. The set is closed.
type Reason string

const (
	ReasonNone               Reason = ""
	ReasonBaseChanged        Reason = "base-changed"
	ReasonRetriesExhausted   Reason = "retries-exhausted"
	ReasonTimeout            Reason = "timeout"
	ReasonAuth               Reason = "auth"
	ReasonSplitDestination   Reason = "split-destination"
	ReasonDestinationChanged Reason = "destination-changed"
	ReasonLocalChanged       Reason = "local-changed"
)

// LocalChange records an accepted-ref update this call completed before it
// failed. The update is accepted history, not partial state.
type LocalChange struct {
	Ref    string
	Before string
	After  string
}

// Error is a synchronization failure with a stable class and reason.
type Error struct {
	Kind      ErrorKind
	Reason    Reason
	Operation string
	Err       error
	// Local is set when this call had already moved the accepted ref.
	Local *LocalChange
	// Pull carries the recovery evidence of a failed pull step.
	Pull *pullflow.Mutation
}

func (e *Error) Error() string {
	message := string(e.Kind)
	if e.Operation != "" {
		message += ": " + e.Operation
	}
	if e.Err != nil {
		message += ": " + e.Err.Error()
	}
	return message
}

func (e *Error) Unwrap() error { return e.Err }

// Options selects the destination and the policy of one call.
type Options struct {
	// Remote and Branch follow pull and push selection: both empty select the
	// accepted branch's upstream.
	Remote string
	Branch string
	// MaxAttempts bounds complete fetch-integrate-publish attempts; zero
	// selects syncgrant.DefaultMaxAttempts.
	MaxAttempts int
	// KeepReplay leaves a stopped replay and its resolution draft in place
	// instead of restoring the clone.
	KeepReplay bool
	// Pin, when set, is the exact destination a grant authorizes; any other
	// resolved destination fails closed.
	Pin *syncgrant.Destination
	// A guarded decision is valid only on this destination and exact tip.
	// Together these disable automatic replay and retry.
	ExpectedDestination string
	ExpectedTip         string
}

// Syncer composes one puller and one pusher.
type Syncer struct {
	Puller *pullflow.Puller
	Pusher *syncflow.Pusher
	// Backoff returns the wait after failed attempt n (1-based). Nil selects
	// a 200 ms base doubling to a 2 s cap with ±25% jitter.
	Backoff func(attempt int) time.Duration
	// BeforePublish runs after integration and before the destination
	// recheck that precedes publication. Production leaves it nil.
	BeforePublish func(attempt int)
	// Now returns the current time for observation records.
	Now func() time.Time
}

// DefaultBackoff is the production wait after failed attempt n.
func DefaultBackoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	base := 200 * time.Millisecond << min(attempt-1, 4)
	base = min(base, 2*time.Second)
	jitter := time.Duration(rand.Int64N(int64(base)/2)) - base/4
	return base + jitter
}

// Sync runs synchronization for the store rooted at root.
func (s *Syncer) Sync(ctx context.Context, root string, options Options) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil || s.Puller == nil || s.Pusher == nil {
		return nil, &Error{Kind: ErrorCapability, Operation: "synchronize", Err: errors.New("synchronizer is unavailable")}
	}
	maximum := options.MaxAttempts
	if maximum == 0 {
		maximum = syncgrant.DefaultMaxAttempts
	}
	if maximum < 1 || maximum > syncgrant.MaxAttemptsLimit {
		return nil, &Error{Kind: ErrorUsage, Operation: "synchronize", Err: fmt.Errorf("max attempts must be between 1 and %d", syncgrant.MaxAttemptsLimit)}
	}
	run := &run{syncer: s, root: root, options: options}
	store, err := run.open(ctx)
	if err != nil {
		return nil, err
	}
	repository := store.Repository()
	if err := pullflow.RequireIdle(repository); err != nil {
		return nil, fromPull(err, "inspect clone state")
	}
	if repository.Head == nil {
		return nil, &Error{Kind: ErrorRepository, Operation: "synchronize", Err: errors.New("the accepted branch has no commit")}
	}
	if options.ExpectedTip != "" || options.ExpectedDestination != "" {
		if _, err := gitraw.ParseOID(repository.Format, options.ExpectedTip); err != nil || len(options.ExpectedDestination) != 64 || options.KeepReplay || options.MaxAttempts != 0 {
			return nil, &Error{Kind: ErrorUsage, Operation: "verify decision base", Err: errors.New("expected a shared base for this object format without retries or replay")}
		}
	}
	run.start = gitState(repository.HeadRef, repository.Head.String())
	run.result = &Result{Before: run.start, After: run.start}

	for attempt := 1; ; attempt++ {
		run.result.Attempts = attempt
		done, retry, err := run.attempt(ctx, attempt)
		if err != nil {
			return nil, run.fail(ctx, err)
		}
		if done {
			run.refreshAfter(ctx)
			return run.result, nil
		}
		if !retry {
			return nil, run.fail(ctx, &Error{Kind: ErrorOperational, Operation: "synchronize", Err: errors.New("attempt ended without an outcome")})
		}
		if options.ExpectedTip != "" {
			return nil, run.fail(ctx, baseChanged())
		}
		if attempt >= maximum {
			return nil, run.fail(ctx, &Error{
				Kind: ErrorConcurrency, Reason: ReasonRetriesExhausted, Operation: "synchronize",
				Err: fmt.Errorf("the remote branch kept moving; %d attempts made", attempt),
			})
		}
		if err := sleep(ctx, s.backoff(attempt)); err != nil {
			return nil, run.fail(ctx, &Error{Kind: ErrorCancelled, Operation: "wait before retrying", Err: err})
		}
	}
}

func (s *Syncer) backoff(attempt int) time.Duration {
	if s.Backoff != nil {
		return s.Backoff(attempt)
	}
	return DefaultBackoff(attempt)
}

func (s *Syncer) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func sleep(ctx context.Context, wait time.Duration) error {
	if wait <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type run struct {
	syncer  *Syncer
	root    string
	options Options
	start   managedread.GitState
	result  *Result
	// fixed is the destination the first attempt resolved; every later check
	// must resolve the same one.
	fixed *syncgrant.Destination
}

func (r *run) open(ctx context.Context) (*managedread.Store, error) {
	store, err := managedread.Open(ctx, r.root)
	if err != nil {
		if ctx.Err() != nil {
			return nil, &Error{Kind: ErrorCancelled, Operation: "open managed store", Err: ctx.Err()}
		}
		return nil, &Error{Kind: ErrorRepository, Operation: "open managed store", Err: err}
	}
	return store, nil
}

// attempt runs one fetch-integrate-publish cycle. It returns done when the
// result is complete, or retry when the remote moved and another attempt may
// succeed.
func (r *run) attempt(ctx context.Context, attempt int) (done, retry bool, err error) {
	store, err := r.open(ctx)
	if err != nil {
		return false, false, err
	}
	repository := store.Repository()
	// An active replay names a private branch in HEAD, and pending recovery
	// leaves the accepted ref unsettled. Neither may be observed against the
	// remote, let alone published, on any path, including the fast paths.
	if err := pullflow.RequireIdle(repository); err != nil {
		return false, false, fromPull(err, "inspect clone state")
	}
	if repository.Head == nil || repository.HeadRef != *r.start.Ref {
		return false, false, &Error{Kind: ErrorConcurrency, Reason: ReasonLocalChanged, Operation: "synchronize", Err: errors.New("HEAD no longer names the synchronized branch")}
	}
	destination, err := r.destination(ctx, store)
	if err != nil {
		return false, false, err
	}
	remote, branch := destination.Remote, strings.TrimPrefix(destination.RemoteRef, "refs/heads/")
	r.result.Remote, r.result.RemoteRef = destination.Remote, destination.RemoteRef
	localTip := repository.Head.String()

	guarded := r.options.ExpectedTip != ""
	if guarded && destination.ID() != r.options.ExpectedDestination {
		return false, false, &Error{Kind: ErrorRepository, Reason: ReasonDestinationChanged, Operation: "verify decision base", Err: errors.New("selected destination differs from the shared base")}
	}
	pusher := *r.syncer.Pusher
	pusher.ExpectedURL = destination.URL
	observed, err := pusher.Observe(ctx, store, remote, branch)
	if err != nil {
		return false, false, fromPush(err, "observe remote branch")
	}
	r.record(destination, repository.CommonGitDir, observed.Tip, false)
	if attempt == 1 {
		r.result.RemoteBefore = cloneString(observed.Tip)
	}
	r.result.RemoteAfter = cloneString(observed.Tip)
	if guarded && (observed.Tip == nil || *observed.Tip != r.options.ExpectedTip) {
		return false, false, baseChanged()
	}
	if observed.Tip == nil {
		// Deletion can precede this invocation. An absent branch is never
		// authority to create it, even on the first attempt of a new clone.
		r.remoteDeleted(localTip)
		return true, false, nil
	}
	if *observed.Tip == localTip {
		r.record(destination, repository.CommonGitDir, observed.Tip, true)
		r.finishUnchangedOrSynced(UpToDate)
		return true, false, nil
	}
	// A guarded operation never changes its own prerequisites by integrating.
	// Push re-audits the local lineage and demands a fast-forward from the
	// expected tip, including at the server's conditional update.
	if !guarded {
		pulled, err := r.syncer.Puller.Pull(ctx, store, remote, branch)
		if err != nil {
			if errors.Is(err, pullflow.ErrRemoteMoved) || errors.Is(err, pullflow.ErrRemoteAbsent) {
				return false, true, nil
			}
			return false, false, fromPull(err, "integrate remote history")
		}
		r.result.Validation = cloneValidation(pulled.Validation)
		switch pulled.State {
		case pullflow.UpToDate, pullflow.FastForwarded, pullflow.Replayed:
			r.result.Fetched += pulled.Fetched
			r.result.Replayed += pulled.Replayed
			if pulled.RemoteTip != "" {
				r.record(destination, repository.CommonGitDir, stringPointer(pulled.RemoteTip), true)
			}
		case pullflow.Conflict, pullflow.Rejected:
			return true, false, r.stopIntegration(ctx, pulled, localTip)
		default:
			return false, false, &Error{Kind: ErrorOperational, Operation: "integrate remote history", Err: fmt.Errorf("pull returned unknown state %q", pulled.State)}
		}
	}

	if r.syncer.BeforePublish != nil {
		r.syncer.BeforePublish(attempt)
	}
	// A fresh store audits the exact final lineage from scratch: the incoming
	// audit covered only the remote tip, not the replayed local commits.
	store, err = r.open(ctx)
	if err != nil {
		return false, false, err
	}
	if err := pullflow.RequireIdle(store.Repository()); err != nil {
		return false, false, fromPull(err, "inspect clone state")
	}
	if current := store.Repository(); current.HeadRef != *r.start.Ref {
		return false, false, &Error{Kind: ErrorConcurrency, Reason: ReasonLocalChanged, Operation: "synchronize", Err: errors.New("HEAD no longer names the synchronized branch")}
	}
	if _, err := r.destination(ctx, store); err != nil {
		return false, false, err
	}
	// A per-attempt copy carries the requirement without mutating the shared
	// pusher.
	pusher.RequireRemote = true
	if guarded {
		pusher.ExpectedRemote = r.options.ExpectedTip
		pusher.ExpectedLocal = *r.start.Commit
	}
	pushed, err := pusher.Push(ctx, store, remote, branch)
	if err != nil {
		if errors.Is(err, syncflow.ErrCASRace) {
			return false, true, nil
		}
		return false, false, fromPush(err, "publish accepted history")
	}
	r.result.Validation = cloneValidation(pushed.Validation)
	switch pushed.State {
	case syncflow.PushPushed:
		r.result.Published += pushed.Commits
		r.result.RemoteAfter = stringPointer(pushed.After)
		r.record(destination, repository.CommonGitDir, stringPointer(pushed.After), true)
		r.result.State = Synced
		return true, false, nil
	case syncflow.PushUpToDate:
		r.result.RemoteAfter = cloneString(pushed.Before)
		r.record(destination, repository.CommonGitDir, pushed.Before, true)
		r.finishUnchangedOrSynced(UpToDate)
		return true, false, nil
	case syncflow.PushRejected:
		switch pushed.Cause {
		case syncflow.RejectRemoteDiverged:
			return false, true, nil
		case syncflow.RejectRemoteAbsent:
			r.result.RemoteAfter = nil
			r.record(destination, repository.CommonGitDir, nil, false)
			r.remoteDeleted(pushed.After)
			return true, false, nil
		case syncflow.RejectLocalLineage:
			r.result.State = Rejected
			r.result.Stop = r.lineageStop("local-lineage", localTip, observed.Tip)
			return true, false, nil
		default:
			r.result.State = Rejected
			r.result.Stop = &Stop{
				Cause: "remote-policy", Paths: []string{}, Records: []string{}, Changes: []changeset.Change{},
				LocalTip: stringPointer(pushed.After), RemoteTip: cloneString(pushed.Before), Replay: ReplayNone, Next: []string{},
				Hint: "the remote refused the update, for example through branch protection; nothing was published",
			}
			return true, false, nil
		}
	case syncflow.PushIndeterminate:
		// Never publish again on an assumption. One fresh observation can
		// prove the intended commit arrived; anything else stays unknown.
		again, observeErr := pusher.Observe(ctx, store, remote, branch)
		if observeErr == nil && again.Tip != nil && *again.Tip == pushed.After {
			r.result.Published += pushed.Commits
			r.result.RemoteAfter = cloneString(again.Tip)
			r.record(destination, repository.CommonGitDir, again.Tip, true)
			r.result.State = Synced
			return true, false, nil
		}
		r.result.State = Indeterminate
		r.result.RemoteAfter = nil
		return true, false, nil
	default:
		return false, false, &Error{Kind: ErrorOperational, Operation: "publish accepted history", Err: fmt.Errorf("push returned unknown state %q", pushed.State)}
	}
}

// remoteDeleted stops a run when the branch is absent. Only an explicit
// push can create a shared branch.
func (r *run) remoteDeleted(localTip string) {
	r.result.State = Rejected
	r.result.Stop = &Stop{
		Cause: "remote-deleted", Paths: []string{}, Records: []string{}, Changes: []changeset.Change{},
		LocalTip: stringPointer(localTip), Replay: ReplayNone, Next: []string{},
		Hint: "the remote branch is absent. Verify the destination and use an explicit push only if creation is intended",
	}
}

// finishUnchangedOrSynced reports up-to-date only when this call changed
// nothing at all.
func (r *run) finishUnchangedOrSynced(unchanged State) {
	if r.result.Fetched == 0 && r.result.Replayed == 0 && r.result.Published == 0 {
		r.result.State = unchanged
		return
	}
	r.result.State = Synced
}

// destination resolves the fetch and publication destinations and requires
// them to be one exact location, equal to the pinned grant and to the first
// attempt's resolution.
func (r *run) destination(ctx context.Context, store *managedread.Store) (syncgrant.Destination, error) {
	repository := store.Repository()
	arguments := []string{}
	switch {
	case r.fixed != nil:
		// After the first resolution every step names the remote and branch
		// explicitly, so a changed upstream cannot redirect it.
		arguments = []string{r.fixed.Remote, strings.TrimPrefix(r.fixed.RemoteRef, "refs/heads/")}
	case r.options.Remote != "" && r.options.Branch != "":
		arguments = []string{r.options.Remote, r.options.Branch}
	case r.options.Remote != "":
		arguments = []string{r.options.Remote}
	}
	fetch, err := remoteselect.Select(ctx, repository.Root, repository.HeadRef, arguments, remoteselect.Fetch)
	if err != nil {
		return syncgrant.Destination{}, selectionError(ctx, err)
	}
	publish, err := remoteselect.Select(ctx, repository.Root, repository.HeadRef, arguments, remoteselect.Push)
	if err != nil {
		return syncgrant.Destination{}, selectionError(ctx, err)
	}
	if fetch.URL != publish.URL || fetch.RemoteRef != publish.RemoteRef || fetch.Remote != publish.Remote {
		return syncgrant.Destination{}, &Error{
			Kind: ErrorRepository, Reason: ReasonSplitDestination, Operation: "select synchronization destination",
			Err: fmt.Errorf("remote %q fetches and publishes through different locations; synchronization needs one", fetch.Remote),
		}
	}
	resolved := syncgrant.Destination{Remote: fetch.Remote, RemoteRef: fetch.RemoteRef, URL: fetch.URL}
	if r.options.Pin != nil && *r.options.Pin != resolved {
		return syncgrant.Destination{}, &Error{
			Kind: ErrorRepository, Reason: ReasonDestinationChanged, Operation: "verify granted destination",
			Err: fmt.Errorf("the configured destination %s %s no longer matches the granted %s %s", resolved.Remote, resolved.RemoteRef, r.options.Pin.Remote, r.options.Pin.RemoteRef),
		}
	}
	if r.fixed == nil {
		r.fixed = &resolved
	} else if *r.fixed != resolved {
		return syncgrant.Destination{}, &Error{
			Kind: ErrorRepository, Reason: ReasonDestinationChanged, Operation: "verify synchronization destination",
			Err: errors.New("the remote location changed during synchronization"),
		}
	}
	return resolved, nil
}

func selectionError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return &Error{Kind: ErrorCancelled, Operation: "select synchronization destination", Err: ctx.Err()}
	}
	return &Error{Kind: ErrorRepository, Operation: "select synchronization destination", Err: err}
}

// record stores an advisory observation. A failure to record never changes
// the synchronization outcome.
func (r *run) record(destination syncgrant.Destination, commonGitDir string, tip *string, integrated bool) {
	_ = syncstate.Record(commonGitDir, syncstate.Update{
		Key:    syncstate.Key{URL: destination.URL, RemoteRef: destination.RemoteRef},
		Remote: destination.Remote, Branch: *r.start.Ref, Tip: tip, Integrated: integrated, At: r.syncer.now(),
	})
}

// stopIntegration turns a pull that stopped into a complete result. An
// active replay is inspected first, then either retained or aborted only if
// it is still exactly the replay that was inspected.
func (r *run) stopIntegration(ctx context.Context, pulled *pullflow.Result, localTip string) error {
	r.result.State = Conflict
	if pulled.State == pullflow.Rejected {
		r.result.State = Rejected
	}
	remoteTip := stringPointer(pulled.RemoteTip)
	if pulled.RemoteTip == "" {
		remoteTip = nil
	}
	switch pulled.Cause {
	case pullflow.CauseUnrelated:
		r.result.Stop = &Stop{
			Cause: string(pulled.Cause), Paths: []string{}, Records: []string{}, Changes: []changeset.Change{},
			LocalTip: stringPointer(localTip), RemoteTip: remoteTip, Replay: ReplayNone,
			Next: []string{"engram log --oneline"},
			Hint: "the local and remote histories share no commit and are never joined automatically",
		}
		return nil
	case pullflow.CauseLocalLineage, pullflow.CauseIncomingLineage:
		r.result.Stop = r.lineageStop(string(pulled.Cause), localTip, remoteTip)
		return nil
	}

	store, err := r.open(ctx)
	if err != nil {
		return err
	}
	report, err := pullflow.InspectReplay(ctx, store)
	if err != nil {
		return fromPull(err, "inspect stopped replay")
	}
	stop := &Stop{
		Cause: string(pulled.Cause), Paths: append([]string{}, report.Conflicts...), Records: append([]string{}, report.Records...),
		Changes: append([]changeset.Change{}, report.Changes...), LocalTip: cloneString(report.Original.Commit),
		RemoteTip: stringPointer(report.RemoteTip), Replay: ReplayRetained,
	}
	if report.Source != nil {
		stop.Source = &Commit{ID: report.Source.ID, Base: report.Source.Base, Message: report.Source.Message}
	}
	r.result.Stop = stop
	if r.options.KeepReplay {
		stop.Next, stop.Hint = retainedNext(r.result, stop)
		return nil
	}
	if _, err := r.syncer.Puller.AbortInspected(ctx, store, report); err != nil {
		if errors.Is(err, pullflow.ErrDraftChanged) || errors.Is(err, pullflow.ErrReplayChanged) {
			if pullflow.MutationOf(err) == nil {
				stop.Next, stop.Hint = retainedNext(r.result, stop)
				stop.Hint = "the replay draft changed after it was inspected, so it was left in place; " + stop.Hint
				return nil
			}
		}
		return fromPull(err, "restore the clone after a stopped replay")
	}
	stop.Replay = ReplayAborted
	stop.Next, stop.Hint = abortedNext(r.result, stop)
	return nil
}

func (r *run) lineageStop(cause, localTip string, remoteTip *string) *Stop {
	stop := &Stop{
		Cause: cause, Paths: []string{}, Records: []string{}, Changes: []changeset.Change{},
		LocalTip: stringPointer(localTip), RemoteTip: cloneString(remoteTip), Replay: ReplayNone,
	}
	if cause == "local-lineage" {
		stop.Next = []string{"engram check --history", "engram doctor --check-history"}
		stop.Hint = "the local accepted history fails validation; nothing was published"
	} else {
		stop.Next = []string{"engram pull " + r.selectionArguments()}
		stop.Hint = "the remote history fails validation and is not integrated; it must be fixed where it was published"
	}
	return stop
}

func (r *run) selectionArguments() string {
	return r.result.Remote + " " + strings.TrimPrefix(r.result.RemoteRef, "refs/heads/")
}

func abortedNext(result *Result, stop *Stop) ([]string, string) {
	selection := result.Remote + " " + strings.TrimPrefix(result.RemoteRef, "refs/heads/")
	next := []string{}
	if stop.Source != nil {
		next = append(next, "engram diff "+stop.Source.Base+" "+stop.Source.ID)
	}
	next = append(next,
		"engram pull "+selection,
		"engram status",
		"engram add PATH...",
		"engram pull --continue",
		"engram sync "+selection,
	)
	hint := "the local commit could not be replayed onto the remote history; the clone was restored and nothing was published. " +
		"Review the local change, run pull to stop at it with a resolution draft, make the draft the complete intended result of that commit, stage it, and continue"
	if stop.Cause == string(pullflow.CauseCandidate) {
		hint = "the replayed local commit failed preparation or validation on the remote history; the clone was restored and nothing was published. " +
			"Run pull to stop at it, fix the staged candidate until check --staged passes, and continue"
	}
	return next, hint
}

func retainedNext(result *Result, stop *Stop) ([]string, string) {
	selection := result.Remote + " " + strings.TrimPrefix(result.RemoteRef, "refs/heads/")
	return []string{
			"engram status",
			"engram diff --staged",
			"engram add PATH...",
			"engram pull --continue",
			"engram sync " + selection,
		},
		"the pull replay is active with a resolution draft; resolve and continue it, or run engram pull --abort to restore the clone"
}

// refreshAfter records the state HEAD names now.
func (r *run) refreshAfter(ctx context.Context) {
	store, err := managedread.Open(ctx, r.root)
	if err != nil || store.Repository().Head == nil {
		return
	}
	repository := store.Repository()
	r.result.After = gitState(repository.HeadRef, repository.Head.String())
}

// fail attaches the accepted-ref update this call completed, if any.
func (r *run) fail(ctx context.Context, err error) error {
	var typed *Error
	if !errors.As(err, &typed) {
		typed = &Error{Kind: ErrorOperational, Operation: "synchronize", Err: err}
	}
	store, openErr := managedread.Open(context.WithoutCancel(ctx), r.root)
	if openErr != nil || store.Repository().Head == nil {
		return typed
	}
	repository := store.Repository()
	if repository.HeadRef == *r.start.Ref && repository.Head.String() != *r.start.Commit {
		typed.Local = &LocalChange{Ref: repository.HeadRef, Before: *r.start.Commit, After: repository.Head.String()}
	}
	return typed
}

func fromPull(err error, operation string) error {
	kind := ErrorOperational
	switch pullflow.KindOf(err) {
	case pullflow.ErrorUsage:
		kind = ErrorUsage
	case pullflow.ErrorCancelled:
		kind = ErrorCancelled
	case pullflow.ErrorRepository:
		kind = ErrorRepository
	case pullflow.ErrorCapability:
		kind = ErrorCapability
	case pullflow.ErrorTrust:
		kind = ErrorTrust
	case pullflow.ErrorHook:
		kind = ErrorHook
	case pullflow.ErrorNetwork:
		kind = ErrorNetwork
	case pullflow.ErrorConflict:
		kind = ErrorConflict
	case pullflow.ErrorConcurrency:
		kind = ErrorConcurrency
	case pullflow.ErrorIntegration:
		kind = ErrorIntegration
	case pullflow.ErrorIO:
		kind = ErrorIO
	}
	return &Error{Kind: kind, Reason: networkReason(kind, err), Operation: operation, Err: err, Pull: pullflow.MutationOf(err)}
}

func baseChanged() error {
	return &Error{Kind: ErrorConcurrency, Reason: ReasonBaseChanged, Operation: "verify decision base", Err: errors.New("the expected remote base is absent, changed or outside local history; revalidate the decision in an isolated checkout")}
}

func fromPush(err error, operation string) error {
	if errors.Is(err, syncflow.ErrDestinationChanged) {
		return &Error{Kind: ErrorRepository, Reason: ReasonDestinationChanged, Operation: operation, Err: err}
	}
	if errors.Is(err, syncflow.ErrLocalChanged) {
		return &Error{Kind: ErrorConcurrency, Reason: ReasonLocalChanged, Operation: operation, Err: err}
	}
	kind := ErrorOperational
	switch syncflow.KindOf(err) {
	case syncflow.ErrorUsage:
		kind = ErrorUsage
	case syncflow.ErrorCancelled:
		kind = ErrorCancelled
	case syncflow.ErrorRepository:
		kind = ErrorRepository
	case syncflow.ErrorCapability:
		kind = ErrorCapability
	case syncflow.ErrorConcurrency:
		kind = ErrorConcurrency
	case syncflow.ErrorNetwork:
		kind = ErrorNetwork
	}
	return &Error{Kind: kind, Reason: networkReason(kind, err), Operation: operation, Err: err}
}

// authMarkers are the stable diagnostics Git and ssh print when a remote
// refuses credentials. They refine a network error only; an unmatched
// refusal stays a plain network error.
var authMarkers = []string{
	"authentication failed",
	"could not read username",
	"could not read password",
	"permission denied (publickey",
	"the requested url returned error: 401",
	"the requested url returned error: 403",
	"invalid username or password",
	"host key verification failed",
}

func networkReason(kind ErrorKind, err error) Reason {
	if kind != ErrorNetwork || err == nil {
		return ReasonNone
	}
	if errors.Is(err, networkgit.ErrTimeout) {
		return ReasonTimeout
	}
	message := strings.ToLower(err.Error())
	for _, marker := range authMarkers {
		if strings.Contains(message, marker) {
			return ReasonAuth
		}
	}
	return ReasonNone
}

func cloneValidation(value checker.Result) *checker.Result {
	copy := value
	copy.Findings = append([]checker.Finding{}, value.Findings...)
	return &copy
}

func gitState(ref, commit string) managedread.GitState {
	return managedread.GitState{Ref: stringPointer(ref), Commit: stringPointer(commit)}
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

// New returns a synchronizer whose replayed local commits are accepted
// through writer.
func New(writer pullflow.ManagedWriter) *Syncer {
	return &Syncer{Puller: pullflow.New(writer), Pusher: syncflow.NewPusher()}
}

// ResolveDestination resolves the one exact location synchronization would
// use for store, without network access. Remote and branch follow pull and
// push selection. A remote whose fetch and publication locations differ is
// a split-destination repository error.
func ResolveDestination(ctx context.Context, store *managedread.Store, remote, branch string) (syncgrant.Destination, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if store == nil || store.Repository() == nil {
		return syncgrant.Destination{}, &Error{Kind: ErrorRepository, Operation: "select synchronization destination"}
	}
	probe := &run{options: Options{Remote: remote, Branch: branch}}
	return probe.destination(ctx, store)
}
