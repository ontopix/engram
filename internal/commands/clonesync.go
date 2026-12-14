package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/clonesync"
	"github.com/ontopix/engram/internal/doctor"
	"github.com/ontopix/engram/internal/hookexec"
	"github.com/ontopix/engram/internal/hooks"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/managedwrite"
	"github.com/ontopix/engram/internal/syncgrant"
	"github.com/ontopix/engram/internal/syncstate"
)

// RegisterClonesync installs sync, the synchronization grant commands, the
// opt-in synchronization after commit, and the status upstream view, using
// the controller configuration directory.
func RegisterClonesync(app *cli.App) {
	root, err := os.UserConfigDir()
	if err != nil {
		registerClonesyncFailure(app, err)
		return
	}
	RegisterClonesyncAt(app, filepath.Join(root, "engram", "hook-trust-v1.json"))
}

// RegisterClonesyncAt is the deterministic embedding and test variant. The
// grant registry lives beside the hook trust registry.
func RegisterClonesyncAt(app *cli.App, registryPath string) {
	registry, err := hooks.NewRegistry(registryPath)
	if err != nil {
		registerClonesyncFailure(app, err)
		return
	}
	grants, err := syncgrant.New(filepath.Join(filepath.Dir(registryPath), syncgrant.FileName))
	if err != nil {
		registerClonesyncFailure(app, err)
		return
	}
	registerClonesyncWith(app, clonesync.New(managedwrite.New(hookexec.New(registry))), grants)
}

func registerClonesyncWith(app *cli.App, syncer *clonesync.Syncer, grants *syncgrant.Registry) {
	if app == nil {
		return
	}
	if app.Handlers == nil {
		app.Handlers = make(map[cli.CommandName]cli.Handler)
	}
	adapter := &clonesyncAdapter{syncer: syncer, grants: grants}
	app.Handlers[cli.CommandSync] = cli.HandlerFunc(adapter.runSync)
	app.Handlers[cli.CommandShared] = cli.HandlerFunc(adapter.runShared)
	app.Handlers[cli.CommandConfigSyncGrant] = cli.HandlerFunc(adapter.runGrant)
	app.Handlers[cli.CommandConfigSyncRevoke] = cli.HandlerFunc(adapter.runRevoke)
	app.Handlers[cli.CommandConfigSyncShow] = cli.HandlerFunc(adapter.runShow)
	if inner := app.Handlers[cli.CommandCommit]; inner != nil {
		if _, wrapped := inner.(commitSyncHandler); !wrapped {
			app.Handlers[cli.CommandCommit] = commitSyncHandler{inner: inner, adapter: adapter}
		}
	}
	wrapStatusForUpstream(app)
}

func registerClonesyncFailure(app *cli.App, err error) {
	if app == nil {
		return
	}
	if app.Handlers == nil {
		app.Handlers = make(map[cli.CommandName]cli.Handler)
	}
	failed := cli.HandlerFunc(func(context.Context, *cli.Invocation) cli.Result {
		return commandError(cli.ErrorCapability, fmt.Sprintf("configure synchronization: %v", err))
	})
	for _, name := range []cli.CommandName{cli.CommandSync, cli.CommandShared, cli.CommandConfigSyncGrant, cli.CommandConfigSyncRevoke, cli.CommandConfigSyncShow} {
		app.Handlers[name] = failed
	}
	// Commit keeps working without synchronization configuration, except that
	// an explicit --sync cannot be honored.
	if inner := app.Handlers[cli.CommandCommit]; inner != nil {
		if _, wrapped := inner.(commitSyncHandler); !wrapped {
			app.Handlers[cli.CommandCommit] = commitSyncHandler{inner: inner, failure: err}
		}
	}
	wrapStatusForUpstream(app)
}

type clonesyncAdapter struct {
	syncer *clonesync.Syncer
	grants *syncgrant.Registry
}

func invocationSelection(invocation *cli.Invocation) (string, string) {
	remote, branch := "", ""
	if len(invocation.Arguments) >= 1 {
		remote = invocation.Arguments[0]
	}
	if len(invocation.Arguments) == 2 {
		branch = invocation.Arguments[1]
	}
	return remote, branch
}

func (a *clonesyncAdapter) runSync(ctx context.Context, invocation *cli.Invocation) cli.Result {
	if invocation == nil || len(invocation.Arguments) > 2 {
		return commandError(cli.ErrorInternal, "sync invocation has invalid arguments")
	}
	store, failed := openManaged(ctx, invocation)
	if failed != nil {
		return *failed
	}
	options := clonesync.Options{KeepReplay: invocation.Options.Has("keep-replay")}
	options.Remote, options.Branch = invocationSelection(invocation)
	if base, guarded := invocation.Options.One("expect-remote"); guarded {
		grant, err := a.lookupGrant(store)
		if err != nil {
			return grantFailure(err)
		}
		if grant != nil {
			return commandError(cli.ErrorConflict, "guarded publication requires a dedicated checkout without automatic synchronization")
		}
		options.ExpectedDestination, options.ExpectedTip, _ = strings.Cut(base, ":")
	}
	if value, ok := invocation.Options.One("max-attempts"); ok {
		attempts, err := cli.ParseAttempts(value)
		if err != nil {
			return cli.Result{Outcome: cli.OutcomeError, Error: err}
		}
		options.MaxAttempts = attempts
	}
	// Without an explicit destination, a grant for this checkout supplies and
	// pins it. An explicit destination is the invocation's own authority.
	if options.Remote == "" {
		grant, err := a.lookupGrant(store)
		if err != nil {
			return grantFailure(err)
		}
		if grant != nil {
			options.Remote, options.Branch, options.Pin = grantedSelection(grant)
			if options.MaxAttempts == 0 {
				options.MaxAttempts = grant.MaxAttempts
			}
		}
	}
	return syncCommandResult(a.syncer.Sync(ctx, store.Repository().Root, options))
}

func (a *clonesyncAdapter) lookupGrant(store *managedread.Store) (*syncgrant.Grant, error) {
	binding, err := syncgrant.Identify(store.Repository())
	if err != nil {
		return nil, err
	}
	return a.grants.Lookup(binding)
}

func grantFailure(err error) cli.Result {
	switch {
	case errors.Is(err, syncgrant.ErrMalformed), errors.Is(err, syncgrant.ErrInsideStore):
		return commandError(cli.ErrorIntegration, fmt.Sprintf("synchronization grants: %v", err))
	default:
		return commandError(cli.ErrorRepository, fmt.Sprintf("synchronization grants: %v", err))
	}
}

func syncCommandResult(result *clonesync.Result, err error) cli.Result {
	if err != nil {
		return syncErrorResult(err)
	}
	if result == nil {
		return commandError(cli.ErrorInternal, "sync returned no result")
	}
	return cli.Result{Outcome: syncOutcome(result), Value: result, Text: syncText{result}}
}

func syncOutcome(result *clonesync.Result) cli.Outcome {
	if result.Validation != nil && result.Validation.Status == checker.StatusIndeterminate {
		return cli.OutcomeIndeterminate
	}
	switch result.State {
	case clonesync.Synced, clonesync.UpToDate:
		return cli.OutcomeOK
	case clonesync.Conflict, clonesync.Rejected:
		return cli.OutcomeIssues
	case clonesync.Indeterminate:
		return cli.OutcomeIndeterminate
	default:
		return cli.OutcomeError
	}
}

// syncErrorResult maps a synchronization failure, keeping any accepted-ref
// update the call completed visible as a recovery-bearing result.
func syncErrorResult(err error) cli.Result {
	var typed *clonesync.Error
	if !errors.As(err, &typed) {
		return commandError(cli.ErrorOperational, fmt.Sprintf("sync: %v", err))
	}
	kind := cli.ErrorKind(typed.Kind)
	switch typed.Kind {
	case clonesync.ErrorUsage, clonesync.ErrorCancelled, clonesync.ErrorRepository, clonesync.ErrorCapability,
		clonesync.ErrorTrust, clonesync.ErrorHook, clonesync.ErrorNetwork, clonesync.ErrorConflict,
		clonesync.ErrorConcurrency, clonesync.ErrorIntegration, clonesync.ErrorIO, clonesync.ErrorOperational:
	default:
		kind = cli.ErrorOperational
	}
	result := cli.Result{Outcome: cli.OutcomeError, Error: &cli.ProtocolError{Kind: kind, Message: fmt.Sprintf("sync: %v", typed), Reason: string(typed.Reason)}}
	if typed.Local != nil || typed.Pull != nil {
		protocol := cli.NewMutationResult()
		if typed.Local != nil {
			protocol.Durable = true
			before, after := typed.Local.Before, typed.Local.After
			protocol.LocalRefs = append(protocol.LocalRefs, cli.RefMutation{Ref: typed.Local.Ref, Before: &before, After: &after})
		}
		if mutation := typed.Pull; mutation != nil {
			protocol.Durable = protocol.Durable || mutation.Durable
			protocol.CheckoutChanged = mutation.CheckoutChanged
			protocol.RecoveryRequired = mutation.RecoveryRequired
			for _, update := range mutation.LocalRefs {
				protocol.LocalRefs = append(protocol.LocalRefs, cli.RefMutation{Ref: update.Ref, Before: cloneStringForCommand(update.Before), After: cloneStringForCommand(update.After)})
			}
			if mutation.Head != nil {
				protocol.Head = &cli.HeadMutation{
					Before: cli.MutationGitState{Ref: cloneStringForCommand(mutation.Head.Before.Ref), Commit: cloneStringForCommand(mutation.Head.Before.Commit)},
					After:  cli.MutationGitState{Ref: cloneStringForCommand(mutation.Head.After.Ref), Commit: cloneStringForCommand(mutation.Head.After.Commit)},
				}
			}
		}
		result.Value = protocol
	}
	return result
}

// grantView is the protocol shape of one grant.
type grantView struct {
	Store       string `json:"store"`
	Branch      string `json:"branch"`
	Remote      string `json:"remote"`
	RemoteRef   string `json:"remote_ref"`
	URL         string `json:"url"`
	MaxAttempts int    `json:"max_attempts"`
	GrantedAt   string `json:"granted_at"`
}

func viewOf(grant *syncgrant.Grant) *grantView {
	if grant == nil {
		return nil
	}
	return &grantView{
		Store: grant.Store.Path, Branch: grant.Branch, Remote: grant.Remote, RemoteRef: grant.RemoteRef,
		URL: grant.URL, MaxAttempts: grant.MaxAttempts, GrantedAt: grant.GrantedAt,
	}
}

type grantCommandResult struct {
	Changed bool       `json:"changed"`
	Grant   *grantView `json:"grant"`
}

type grantShowResult struct {
	Grant *grantView `json:"grant"`
	// Status is absent, active, destination-changed, or split-destination.
	Status string  `json:"status"`
	Detail *string `json:"detail"`
}

func (a *clonesyncAdapter) runGrant(ctx context.Context, invocation *cli.Invocation) cli.Result {
	store, failed := openManaged(ctx, invocation)
	if failed != nil {
		return *failed
	}
	remote, branch := invocationSelection(invocation)
	destination, err := clonesync.ResolveDestination(ctx, store, remote, branch)
	if err != nil {
		return syncErrorResult(err)
	}
	attempts := syncgrant.DefaultMaxAttempts
	if value, ok := invocation.Options.One("max-attempts"); ok {
		parsed, protocolErr := cli.ParseAttempts(value)
		if protocolErr != nil {
			return cli.Result{Outcome: cli.OutcomeError, Error: protocolErr}
		}
		attempts = parsed
	}
	binding, err := syncgrant.Establish(store.Repository())
	if err != nil {
		return commandError(cli.ErrorRepository, fmt.Sprintf("identify clone: %v", err))
	}
	grant := syncgrant.Grant{
		Binding: binding, Destination: destination, MaxAttempts: attempts,
		GrantedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if existing, err := a.grants.Lookup(binding); err != nil {
		return grantFailure(err)
	} else if existing != nil && existing.Destination == destination && existing.MaxAttempts == attempts {
		grant.GrantedAt = existing.GrantedAt
	}
	changed, err := a.grants.Put(ctx, grant)
	if err != nil {
		return grantFailure(err)
	}
	return cli.Result{Outcome: cli.OutcomeOK, Value: grantCommandResult{Changed: changed, Grant: viewOf(&grant)}}
}

func (a *clonesyncAdapter) runRevoke(ctx context.Context, invocation *cli.Invocation) cli.Result {
	store, failed := openManaged(ctx, invocation)
	if failed != nil {
		return *failed
	}
	binding, err := syncgrant.Identify(store.Repository())
	if err != nil {
		return commandError(cli.ErrorRepository, fmt.Sprintf("identify clone: %v", err))
	}
	changed, err := a.grants.Remove(ctx, binding)
	if err != nil {
		return grantFailure(err)
	}
	return cli.Result{Outcome: cli.OutcomeOK, Value: grantCommandResult{Changed: changed, Grant: nil}}
}

func (a *clonesyncAdapter) runShow(ctx context.Context, invocation *cli.Invocation) cli.Result {
	store, failed := openManaged(ctx, invocation)
	if failed != nil {
		return *failed
	}
	grant, err := a.lookupGrant(store)
	if err != nil {
		if errors.Is(err, syncgrant.ErrMalformed) || errors.Is(err, syncgrant.ErrInsideStore) {
			return grantFailure(err)
		}
		return commandError(cli.ErrorRepository, fmt.Sprintf("identify clone: %v", err))
	}
	result := grantShowResult{Grant: viewOf(grant), Status: "absent"}
	if grant != nil {
		result.Status, result.Detail = grantState(ctx, store, grant)
	}
	return cli.Result{Outcome: cli.OutcomeOK, Value: result}
}

// grantedSelection selects the granted remote and branch, which need not be
// the accepted branch's upstream, and pins the exact granted destination so
// that the resolved URL and ref must still match it.
func grantedSelection(grant *syncgrant.Grant) (remote, branch string, pin *syncgrant.Destination) {
	destination := grant.Destination
	return grant.Remote, strings.TrimPrefix(grant.RemoteRef, "refs/heads/"), &destination
}

// grantState reports whether grant still names the destination this clone's
// configuration resolves to. A grant that no longer matches is never used.
func grantState(ctx context.Context, store *managedread.Store, grant *syncgrant.Grant) (string, *string) {
	current, err := clonesync.ResolveDestination(ctx, store, grant.Remote, strings.TrimPrefix(grant.RemoteRef, "refs/heads/"))
	var typed *clonesync.Error
	switch {
	case errors.As(err, &typed) && typed.Reason == clonesync.ReasonSplitDestination:
		detail := typed.Error()
		return "split-destination", &detail
	case err != nil || current != grant.Destination:
		detail := "the remote configuration no longer resolves to the granted location"
		return "destination-changed", &detail
	}
	return "active", nil
}

// NewSyncGrantInspector returns doctor's view of the synchronization grant
// for a store, read from the controller registry beside registryPath. It
// never contacts a remote and never reports the destination URL, which may
// carry credentials.
func NewSyncGrantInspector(registryPath string) doctor.SyncGrantInspector {
	grants, registryErr := syncgrant.New(filepath.Join(filepath.Dir(registryPath), syncgrant.FileName))
	return func(ctx context.Context, target string) doctor.SyncGrantReport {
		if registryErr != nil {
			return doctor.SyncGrantReport{Status: doctor.Error, Detail: "synchronization grants are unavailable: " + registryErr.Error()}
		}
		store, err := managedread.Open(ctx, target)
		if err != nil {
			return doctor.SyncGrantReport{Status: doctor.Error, Detail: "managed repository is unavailable"}
		}
		binding, err := syncgrant.Identify(store.Repository())
		if err != nil {
			return doctor.SyncGrantReport{Status: doctor.Error, Detail: "identify clone: " + err.Error()}
		}
		grant, err := grants.Lookup(binding)
		if err != nil {
			return doctor.SyncGrantReport{Status: doctor.Error, Detail: "synchronization grants: " + err.Error()}
		}
		if grant == nil {
			return doctor.SyncGrantReport{Status: doctor.OK}
		}
		where := fmt.Sprintf("%s %s", grant.Remote, grant.RemoteRef)
		key := &syncstate.Key{URL: grant.URL, RemoteRef: grant.RemoteRef}
		switch state, detail := grantState(ctx, store, grant); state {
		case "active":
			return doctor.SyncGrantReport{Status: doctor.OK, Detail: "synchronization granted to " + where, Observation: key}
		default:
			return doctor.SyncGrantReport{Status: doctor.Warning, Detail: "synchronization grant to " + where + " is not used (" + state + "): " + *detail, Observation: key}
		}
	}
}

// commitSyncResult reports synchronization after a commit. Trigger is flag
// for --sync and grant for a clone grant. The commit itself is complete and
// accepted whatever this reports.
type commitSyncResult struct {
	Trigger string             `json:"trigger"`
	Outcome cli.Outcome        `json:"outcome"`
	Result  *clonesync.Result  `json:"result"`
	Error   *cli.ProtocolError `json:"error"`
	// Mutation reports an accepted-ref update synchronization completed
	// before it failed.
	Mutation *cli.MutationResult `json:"mutation"`
}

type commitSyncHandler struct {
	inner   cli.Handler
	adapter *clonesyncAdapter
	failure error
}

func (h commitSyncHandler) Run(ctx context.Context, invocation *cli.Invocation) cli.Result {
	if invocation == nil || invocation.Options.Has("dry-run") {
		return h.inner.Run(ctx, invocation)
	}
	explicit := invocation.Options.Has("sync")
	suppressed := invocation.Options.Has("no-sync")
	if explicit && h.adapter == nil {
		return commandError(cli.ErrorCapability, fmt.Sprintf("configure synchronization: %v", h.failure))
	}
	var options *clonesync.Options
	trigger := ""
	if explicit {
		options, trigger = &clonesync.Options{}, "flag"
	}
	// Consult the grant before acceptance runs any preparation hook, so a
	// hook cannot create or change the grant this commit uses. A grant also
	// pins the destination of an explicit --sync.
	// A store that cannot be opened here fails in the commit itself, with the
	// commit's own diagnostic.
	var grantErr *cli.ProtocolError
	if !suppressed && h.adapter != nil {
		if store, failed := openManaged(ctx, invocation); failed == nil {
			grant, err := h.adapter.lookupGrant(store)
			switch {
			case err != nil:
				// An unreadable grant registry never blocks acceptance, and is
				// never read as "no grant": the commit reports it instead.
				grantErr = grantFailure(err).Error
				if trigger == "" {
					trigger = "grant"
				}
			case grant != nil:
				options = &clonesync.Options{MaxAttempts: grant.MaxAttempts}
				options.Remote, options.Branch, options.Pin = grantedSelection(grant)
				if trigger == "" {
					trigger = "grant"
				}
			}
		}
	}
	result := h.inner.Run(ctx, invocation)
	committed, ok := result.Value.(commitCommandResult)
	if !ok || result.Outcome != cli.OutcomeOK || (options == nil && grantErr == nil) || !committed.Created {
		return result
	}
	store, failed := openManaged(ctx, invocation)
	var report commitSyncResult
	switch {
	case grantErr != nil:
		report = commitSyncResult{Trigger: trigger, Outcome: cli.OutcomeError, Error: grantErr}
	case failed != nil:
		report = commitSyncResult{Trigger: trigger, Outcome: cli.OutcomeError, Error: failed.Error}
	default:
		synced, err := h.adapter.syncer.Sync(ctx, store.Repository().Root, *options)
		mapped := syncCommandResult(synced, err)
		report = commitSyncResult{Trigger: trigger, Outcome: mapped.Outcome, Error: mapped.Error}
		if err == nil {
			report.Result = synced
		} else if mutation, ok := mapped.Value.(cli.MutationResult); ok {
			report.Mutation = &mutation
		}
	}
	committed.Sync = &report
	result.Value = committed
	// The commit is accepted. Anything short of a completed synchronization
	// needs the caller's attention, but never reads as a failed commit.
	switch report.Outcome {
	case cli.OutcomeOK:
		result.Outcome = cli.OutcomeOK
	case cli.OutcomeIndeterminate:
		result.Outcome = cli.OutcomeIndeterminate
	default:
		result.Outcome = cli.OutcomeIssues
	}
	return result
}

type upstreamStatusHandler struct{ inner cli.Handler }

func wrapStatusForUpstream(app *cli.App) {
	inner := app.Handlers[cli.CommandStatus]
	if inner == nil {
		return
	}
	if _, wrapped := inner.(upstreamStatusHandler); wrapped {
		return
	}
	app.Handlers[cli.CommandStatus] = upstreamStatusHandler{inner: inner}
}

func (h upstreamStatusHandler) Run(ctx context.Context, invocation *cli.Invocation) cli.Result {
	result := h.inner.Run(ctx, invocation)
	if result.Outcome == cli.OutcomeError || result.Value == nil {
		return result
	}
	status, ok := result.Value.(*managedread.StatusResult)
	if !ok {
		return result
	}
	store, failed := openManaged(ctx, invocation)
	if failed != nil {
		return result
	}
	status.Upstream = syncstate.Upstream(ctx, store.Repository())
	return result
}

// syncText is the human presentation of a sync result.
type syncText struct{ result *clonesync.Result }

func (t syncText) RenderText(output io.Writer) error {
	result := t.result
	short := func(value *string) string {
		if value == nil {
			return "(absent)"
		}
		if len(*value) > 12 {
			return (*value)[:12]
		}
		return *value
	}
	destination := result.Remote + " " + strings.TrimPrefix(result.RemoteRef, "refs/heads/")
	var lines []string
	switch result.State {
	case clonesync.UpToDate:
		lines = append(lines, fmt.Sprintf("Up to date with %s at %s.", destination, short(result.After.Commit)))
	case clonesync.Synced:
		lines = append(lines, fmt.Sprintf("Synchronized with %s at %s: %d fetched, %d replayed, %d published (%d attempt(s)).",
			destination, short(result.After.Commit), result.Fetched, result.Replayed, result.Published, result.Attempts))
	case clonesync.Indeterminate:
		lines = append(lines, fmt.Sprintf("Publication to %s may or may not have completed; run engram sync again to observe the remote.", destination))
	default:
		lines = append(lines, fmt.Sprintf("Synchronization with %s stopped: %s (%s). Nothing was published.", destination, result.State, causeOf(result)))
	}
	if stop := result.Stop; stop != nil {
		if stop.Source != nil {
			lines = append(lines, fmt.Sprintf("Local commit: %s %s", short(&stop.Source.ID), firstLine(stop.Source.Message)))
		}
		lines = append(lines, fmt.Sprintf("Local tip: %s  Remote tip: %s  Replay: %s", short(stop.LocalTip), short(stop.RemoteTip), stop.Replay))
		if len(stop.Paths) != 0 {
			lines = append(lines, "Conflicting paths:")
			for _, path := range stop.Paths {
				lines = append(lines, "  "+path)
			}
		}
		if stop.Hint != "" {
			lines = append(lines, stop.Hint+".")
		}
		if len(stop.Next) != 0 {
			lines = append(lines, "Next:")
			for _, command := range stop.Next {
				lines = append(lines, "  "+command)
			}
		}
	}
	_, err := io.WriteString(output, strings.Join(lines, "\n")+"\n")
	return err
}

func causeOf(result *clonesync.Result) string {
	if result.Stop == nil {
		return "unknown"
	}
	return result.Stop.Cause
}

func firstLine(message string) string {
	line, _, _ := strings.Cut(message, "\n")
	return line
}
