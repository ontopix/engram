package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/draft"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/rendezvous"
)

// RegisterDraft installs the working-draft helpers. These commands mutate
// only portable store bytes and coordinate through the managed worktree
// rendezvous; they never stage paths or move the accepted ref.
func RegisterDraft(app *cli.App) {
	if app == nil {
		return
	}
	if app.Handlers == nil {
		app.Handlers = make(map[cli.CommandName]cli.Handler)
	}
	app.Handlers[cli.CommandFmt] = cli.HandlerFunc(runFmt)
	app.Handlers[cli.CommandNew] = cli.HandlerFunc(func(ctx context.Context, invocation *cli.Invocation) cli.Result {
		return runNew(ctx, invocation, app.Stdin)
	})
	app.Handlers[cli.CommandMove] = cli.HandlerFunc(runMove)
	app.Handlers[cli.CommandSchemaCopy] = cli.HandlerFunc(runSchemaCopy)
}

func runFmt(ctx context.Context, invocation *cli.Invocation) cli.Result {
	root, locker, _, result := openDraft(ctx, invocation)
	if result != nil {
		return *result
	}
	formatted, err := draft.Fmt(ctx, root, draft.FmtOptions{
		Paths: invocation.Arguments, Check: invocation.Options.Has("check"),
		DryRun: invocation.Options.Has("dry-run"), Rendezvous: locker,
	})
	if err != nil {
		return draftFailure(err, "format catalogs")
	}
	outcome := cli.OutcomeOK
	if formatted.Check && formatted.Changed {
		outcome = cli.OutcomeIssues
	}
	return cli.Result{Outcome: outcome, Value: formatted}
}

func runNew(ctx context.Context, invocation *cli.Invocation, stdin io.Reader) cli.Result {
	if invocation == nil || len(invocation.Arguments) != 2 {
		return commandError(cli.ErrorInternal, "new invocation has invalid arguments")
	}
	root, locker, _, result := openDraft(ctx, invocation)
	if result != nil {
		return *result
	}
	var fields []byte
	if name, present := invocation.Options.One("fields"); present {
		var err error
		fields, err = readDraftInput(name, nil)
		if err != nil {
			return commandError(cli.ErrorIO, fmt.Sprintf("read fields file: %v", err))
		}
	}
	var body []byte
	bodyProvided := false
	if name, present := invocation.Options.One("body"); present {
		bodyProvided = true
		var err error
		body, err = readDraftInput(name, stdin)
		if err != nil {
			return commandError(cli.ErrorIO, fmt.Sprintf("read body: %v", err))
		}
	}
	description, _ := invocation.Options.One("description")
	title, titleProvided := invocation.Options.One("title")
	created, err := draft.New(ctx, root, invocation.Arguments[0], invocation.Arguments[1], draft.NewOptions{
		Description: description, Fields: fields, Body: body, BodyProvided: bodyProvided,
		Title: title, TitleProvided: titleProvided, DryRun: invocation.Options.Has("dry-run"),
		Rendezvous: locker,
	})
	if err != nil {
		return draftFailure(err, "create record")
	}
	return cli.Result{Outcome: cli.OutcomeOK, Value: created}
}

func runSchemaCopy(ctx context.Context, invocation *cli.Invocation) cli.Result {
	if invocation == nil || len(invocation.Arguments) != 1 {
		return commandError(cli.ErrorInternal, "schema.copy invocation has invalid arguments")
	}
	root, locker, _, result := openDraft(ctx, invocation)
	if result != nil {
		return *result
	}
	scope, scopeProvided := invocation.Options.One("to")
	copied, err := draft.SchemaCopy(ctx, root, invocation.Arguments[0], draft.SchemaCopyOptions{
		Scope: scope, ScopeProvided: scopeProvided, DryRun: invocation.Options.Has("dry-run"), Rendezvous: locker,
	})
	if err != nil {
		return draftFailure(err, "copy schema")
	}
	return cli.Result{Outcome: cli.OutcomeOK, Value: copied}
}

func runMove(ctx context.Context, invocation *cli.Invocation) cli.Result {
	if invocation == nil || len(invocation.Arguments) != 2 {
		return commandError(cli.ErrorInternal, "mv invocation has invalid arguments")
	}
	root, locker, audit, result := openDraft(ctx, invocation)
	if result != nil {
		return *result
	}
	base := audit.Snapshots[audit.Tip]
	if base == nil {
		return commandError(cli.ErrorRepository, "accepted snapshot unavailable for move planning")
	}
	locker.expectedTip = audit.Tip
	moved, err := draft.Move(ctx, root, invocation.Arguments[0], invocation.Arguments[1], draft.MoveOptions{
		DryRun: invocation.Options.Has("dry-run"), Rendezvous: locker, Accepted: base,
	})
	if err != nil {
		return draftFailure(err, "move record")
	}
	return cli.Result{Outcome: cli.OutcomeOK, Value: moved, Text: moveText(moved)}
}

type moveText draft.MoveResult

func (m moveText) RenderText(output io.Writer) error {
	action := "Moved"
	if m.DryRun {
		action = "Would move"
	}
	var text strings.Builder
	fmt.Fprintf(&text, "%s %q to %q\nSource and destination use %s\n", action, m.From, m.To, m.Schema)
	for _, name := range m.Paths {
		fmt.Fprintf(&text, "  Rewrite links in %q\n", name)
	}
	for _, name := range m.Catalogs {
		fmt.Fprintf(&text, "  Regenerate catalog in %q\n", name)
	}
	for _, name := range m.RoutinePaths {
		fmt.Fprintf(&text, "Warning: changing %q requires a new external authorization decision before running the accepted routine again.\n", name)
	}
	_, err := io.WriteString(output, text.String())
	return err
}

type draftLocker struct {
	gitDirectory string
	root         string
	expectedTip  string
}

type draftRendezvousHandle interface {
	Release() error
	Mutated() bool
	RecoveryRequired() bool
}

func (l draftLocker) LockDraft(ctx context.Context, _ string) (draft.Unlock, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	handle, err := rendezvous.AcquireWorktree(l.gitDirectory)
	if err != nil {
		if durable, recoveryRequired := rendezvous.DurableMutationOf(err), rendezvous.RecoveryRequiredOf(err); durable || recoveryRequired {
			return nil, &draft.Error{
				Kind: draft.ErrorConcurrency, Operation: "acquire worktree rendezvous", Err: err,
				Mutation: &draft.Mutation{Durable: durable, RecoveryRequired: recoveryRequired},
			}
		}
		return nil, err
	}
	store, err := managedread.Open(ctx, l.root)
	if err == nil {
		var audit *managedread.AcceptedAudit
		audit, err = store.AuditAccepted(ctx)
		if err == nil && (audit.Validation.Status != checker.StatusComplete || audit.Validation.HasErrors()) {
			err = errors.New("selected store ceased to be a conforming managed store")
		}
		if err == nil && l.expectedTip != "" && audit.Tip != l.expectedTip {
			err = errors.New("accepted tip changed during move planning")
		}
	}
	if err != nil {
		return nil, errors.Join(err, releaseDraftRendezvous(handle))
	}
	return func() error {
		return releaseDraftRendezvous(handle)
	}, nil
}

func releaseDraftRendezvous(handle draftRendezvousHandle) error {
	if handle == nil {
		return nil
	}
	err := handle.Release()
	recoveryRequired := handle.RecoveryRequired() || rendezvous.RecoveryRequiredOf(err)
	if err == nil && !recoveryRequired {
		return nil
	}
	if err == nil {
		err = errors.New("worktree rendezvous release retained an owned lock")
	}
	return &draft.Error{
		Kind: draft.ErrorConflict, Operation: "release worktree rendezvous", Err: err,
		Mutation: &draft.Mutation{Durable: handle.Mutated() || rendezvous.DurableMutationOf(err), RecoveryRequired: recoveryRequired},
	}
}

func openDraft(ctx context.Context, invocation *cli.Invocation) (string, *draftLocker, *managedread.AcceptedAudit, *cli.Result) {
	root, err := selectedStore(invocation)
	if err != nil {
		result := failure(err, cli.ErrorRepository, "select store")
		return "", nil, nil, &result
	}
	store, err := managedread.Open(ctx, root)
	if err != nil {
		result := managedFailure(err, "open managed store")
		return "", nil, nil, &result
	}
	audit, err := store.AuditAccepted(ctx)
	if err != nil {
		result := managedFailure(err, "audit managed store")
		return "", nil, nil, &result
	}
	if audit.Validation.Status != checker.StatusComplete || audit.Validation.HasErrors() {
		result := commandError(cli.ErrorRepository, "selected store is not a conforming managed store")
		return "", nil, nil, &result
	}
	return store.Repository().Root, &draftLocker{gitDirectory: store.Repository().GitDir, root: store.Repository().Root}, audit, nil
}

func readDraftInput(name string, stdin io.Reader) ([]byte, error) {
	if name != "-" {
		return os.ReadFile(name)
	}
	if stdin == nil {
		return nil, errors.New("standard input is unavailable")
	}
	return io.ReadAll(stdin)
}

func draftFailure(err error, action string) cli.Result {
	if err == nil {
		return commandError(cli.ErrorInternal, action+": unknown failure")
	}
	kind := cli.ErrorRepository
	switch draft.KindOf(err) {
	case draft.ErrorUsage:
		kind = cli.ErrorUsage
	case draft.ErrorCancelled:
		kind = cli.ErrorCancelled
	case draft.ErrorInternal:
		kind = cli.ErrorInternal
	case draft.ErrorCapability:
		kind = cli.ErrorCapability
	case draft.ErrorConflict:
		kind = cli.ErrorConflict
	case draft.ErrorConcurrency:
		kind = cli.ErrorConcurrency
	case draft.ErrorRepository:
		kind = cli.ErrorRepository
	case draft.ErrorIO:
		kind = cli.ErrorIO
	default:
		switch {
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			kind = cli.ErrorCancelled
		case errors.Is(err, rendezvous.ErrBusy), errors.Is(err, rendezvous.ErrOwnership):
			kind = cli.ErrorConcurrency
		}
	}
	protocolError := &cli.ProtocolError{Kind: kind, Message: fmt.Sprintf("%s: %v", action, err)}
	mutationEvidence, present := draft.MutationOf(err)
	if !present {
		return cli.Result{Outcome: cli.OutcomeError, Error: protocolError}
	}
	mutation := cli.NewMutationResult()
	mutation.Durable = mutationEvidence.Durable
	mutation.CheckoutChanged = mutationEvidence.CheckoutChanged
	mutation.RecoveryRequired = mutationEvidence.RecoveryRequired
	return cli.Result{Outcome: cli.OutcomeError, Value: mutation, Error: protocolError}
}
