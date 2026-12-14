package commands

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/ontopix/engram/internal/advisorylock"
	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/syncstate"
)

// DefaultOperationLockWait is how long a command waits for another engram
// process on the same clone before failing with lock-busy.
const DefaultOperationLockWait = 30 * time.Second

// operationLockWait is DefaultOperationLockWait; tests shorten it.
var operationLockWait = DefaultOperationLockWait

// ReasonLockBusy refines a concurrency error whose operation lock stayed
// held for the whole wait.
const ReasonLockBusy = "lock-busy"

// operationLeaseCommands lists every command that changes a clone's accepted
// ref, symbolic HEAD, index, or worktree, or synchronizes it, with the
// invocations that do so. Read-only modes such as --dry-run run unlocked.
var operationLeaseCommands = map[cli.CommandName]func(*cli.Invocation) bool{
	cli.CommandAdd:        always,
	cli.CommandFmt:        func(i *cli.Invocation) bool { return !i.Options.Has("check") && !i.Options.Has("dry-run") },
	cli.CommandNew:        notDryRun,
	cli.CommandSchemaCopy: notDryRun,
	cli.CommandMove:       notDryRun,
	cli.CommandCommit:     notDryRun,
	cli.CommandRevert:     notDryRun,
	cli.CommandPull:       always,
	cli.CommandPush:       always,
	cli.CommandSync:       always,
	cli.CommandShared:     func(i *cli.Invocation) bool { return i.Options.Has("refresh") },
	cli.CommandDoctor:     func(i *cli.Invocation) bool { return i.Options.Has("recover") },
}

func always(*cli.Invocation) bool { return true }

func notDryRun(invocation *cli.Invocation) bool { return !invocation.Options.Has("dry-run") }

// RegisterOperationLease wraps every registered clone-changing handler so
// cooperating engram processes on one clone run one at a time. Register it
// after every other wrapper so the lock is held across replay guards and
// handlers alike.
func RegisterOperationLease(app *cli.App) {
	if app == nil || app.Handlers == nil {
		return
	}
	for name, applies := range operationLeaseCommands {
		inner := app.Handlers[name]
		if inner == nil {
			continue
		}
		if _, wrapped := inner.(operationLeaseHandler); wrapped {
			continue
		}
		app.Handlers[name] = operationLeaseHandler{inner: inner, name: name, applies: applies}
	}
}

type operationLeaseHandler struct {
	inner   cli.Handler
	name    cli.CommandName
	applies func(*cli.Invocation) bool
}

func (h operationLeaseHandler) Run(ctx context.Context, invocation *cli.Invocation) cli.Result {
	if invocation == nil || !h.applies(invocation) || invocation.Command == nil {
		return h.inner.Run(ctx, invocation)
	}
	var root string
	if h.name == cli.CommandDoctor && len(invocation.Arguments) != 0 {
		root = invocation.Arguments[0]
	} else {
		var err error
		if root, err = selectedStore(invocation); err != nil {
			return h.inner.Run(ctx, invocation)
		}
	}
	repository, err := gitraw.Discover(ctx, root)
	if err != nil {
		// The command reports its own diagnostic for an unusable store.
		return h.inner.Run(ctx, invocation)
	}
	// Doctor with a positional path may target an interrupted init or clone
	// that is not a managed checkout yet, or a directory inside some other
	// repository; it then uses its own exact-target ownership. Only an
	// existing checkout rooted exactly at the path shares the clone's lock.
	if h.name == cli.CommandDoctor && len(invocation.Arguments) != 0 && !sameDirectory(root, repository.Root) {
		return h.inner.Run(ctx, invocation)
	}
	wait := operationLockWait
	if value, ok := invocation.Options.One("lock-timeout"); ok {
		parsed, protocolErr := cli.ParseDurationOption("--lock-timeout", value, cli.MaxLockTimeout)
		if protocolErr != nil {
			return cli.Result{Outcome: cli.OutcomeError, Error: protocolErr}
		}
		wait = parsed
	}
	path := syncstate.OperationLockPath(repository.CommonGitDir)
	lock, err := advisorylock.Acquire(ctx, path, string(h.name), wait)
	if err != nil {
		return leaseFailure(ctx, path, err)
	}
	defer lock.Release()
	return h.inner.Run(ctx, invocation)
}

func leaseFailure(ctx context.Context, path string, err error) cli.Result {
	if ctx.Err() != nil {
		return commandError(cli.ErrorCancelled, fmt.Sprintf("wait for the clone's operation lock: %v", ctx.Err()))
	}
	if errors.Is(err, advisorylock.ErrBusy) {
		holder := "another engram process"
		if _, owner, inspectErr := advisorylock.Inspect(path); inspectErr == nil && owner != nil {
			holder = fmt.Sprintf("engram %s (pid %d, since %s)", owner.Operation, owner.PID, owner.StartedAt)
		}
		return cli.Result{Outcome: cli.OutcomeError, Error: &cli.ProtocolError{
			Kind: cli.ErrorConcurrency, Reason: ReasonLockBusy,
			Message: fmt.Sprintf("%s holds this clone's operation lock: %v", holder, err),
		}}
	}
	return commandError(cli.ErrorIO, fmt.Sprintf("acquire the clone's operation lock: %v", err))
}

func sameDirectory(left, right string) bool {
	canonical := func(name string) (string, bool) {
		absolute, err := filepath.Abs(name)
		if err != nil {
			return "", false
		}
		resolved, err := filepath.EvalSymlinks(absolute)
		if err != nil {
			return "", false
		}
		return filepath.Clean(resolved), true
	}
	a, okA := canonical(left)
	b, okB := canonical(right)
	return okA && okB && a == b
}
