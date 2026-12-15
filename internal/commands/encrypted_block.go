package commands

import (
	"context"
	"maps"

	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/encrypted/plainblock"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/transport"
)

// RegisterEncryptedBlock installs the ordinary transport veto after reference
// registration. Check under the operation lease so a waiter sees the history
// accepted by its predecessor. Local commands and encrypted handlers retain
// their original registration.
func RegisterEncryptedBlock(app *cli.App) {
	if app == nil {
		return
	}
	for _, name := range []cli.CommandName{
		cli.CommandPush, cli.CommandSync, cli.CommandPull, cli.CommandShared,
		cli.CommandConfigSyncGrant, cli.CommandCommit, cli.CommandClone,
	} {
		inner := app.Handlers[name]
		if inner == nil {
			continue
		}
		lease, leased := inner.(operationLeaseHandler)
		if leased {
			inner = lease.inner
		}
		if _, installed := inner.(encryptedBlock); installed {
			continue
		}
		block := encryptedBlock{name: name, inner: inner}
		if leased {
			lease.inner = block
			app.Handlers[name] = lease
		} else {
			app.Handlers[name] = block
		}
	}
}

type encryptedBlock struct {
	name  cli.CommandName
	inner cli.Handler
}

func plaintextDenied(ctx context.Context) cli.Result {
	if result := cancellation(ctx); result != nil {
		return *result
	}
	return commandError(cli.ErrorTrust, transport.ErrPlaintext.Error())
}

func (b encryptedBlock) Run(ctx context.Context, inv *cli.Invocation) cli.Result {
	if inv == nil {
		return commandError(cli.ErrorInternal, "missing command invocation")
	}
	switch b.name {
	case cli.CommandShared:
		if !inv.Options.Has("refresh") {
			return b.inner.Run(ctx, inv)
		}
	case cli.CommandCommit:
		if inv.Options.Has("dry-run") || inv.Options.Has("no-sync") && !inv.Options.Has("sync") {
			return b.inner.Run(ctx, inv)
		}
	case cli.CommandClone:
		return b.clone(ctx, inv)
	}
	root, err := selectedStore(inv)
	if err != nil {
		return failure(err, cli.ErrorRepository, "select store")
	}
	marked, err := plainblock.IsMarked(ctx, root)
	blocked := marked || err != nil
	switch b.name {
	case cli.CommandCommit:
		sync, wrapped := b.inner.(commitSyncHandler)
		// The automatic adapter checks the resulting history after
		// acceptance. Reject an explicit request on a protected tip now.
		if !blocked && (inv.Options.Has("sync") || !wrapped) {
			blocked = !plainHistory(ctx, root, "")
		}
		if !blocked && wrapped {
			return guardedCommit(ctx, inv, root, sync)
		}
		if blocked && !inv.Options.Has("sync") {
			// Suppress even an inherited grant before the adapter reads it.
			local := *inv
			local.Options = make(cli.OptionValues)
			maps.Copy(local.Options, inv.Options)
			local.Options["no-sync"] = []string{"true"}
			return b.inner.Run(ctx, &local)
		}
	case cli.CommandPull:
		// A retained encrypted replay has a sealed target and index check
		// that ordinary pull cannot update, even during local resolution.
		if !blocked && !inv.Options.Has("continue") && !inv.Options.Has("abort") {
			blocked = !plainHistory(ctx, root, "")
		}
	case cli.CommandPush, cli.CommandSync, cli.CommandConfigSyncGrant:
		if !blocked {
			blocked = !plainHistory(ctx, root, "")
		}
	}
	if blocked {
		return plaintextDenied(ctx)
	}
	return b.inner.Run(ctx, inv)
}

// A preparation hook can introduce the first key. Keep the existing grant
// lookup before acceptance but intercept the actual accepted commit before
// commitSyncHandler can act on that grant. Modify only a per-call copy.
func guardedCommit(ctx context.Context, inv *cli.Invocation, root string, sync commitSyncHandler) cli.Result {
	accept := sync.inner
	var local *cli.Result
	sync.inner = cli.HandlerFunc(func(ctx context.Context, inv *cli.Invocation) cli.Result {
		result := accept.Run(ctx, inv)
		commit, ok := result.Value.(commitCommandResult)
		if !ok || !commit.Created || result.Outcome != cli.OutcomeOK {
			return result
		}
		if commit.Commit != nil && plainHistory(ctx, root, *commit.Commit) {
			return result
		}
		if inv.Options.Has("sync") {
			commit.Sync = &commitSyncResult{Trigger: "flag", Outcome: cli.OutcomeError, Error: plaintextDenied(ctx).Error}
			result.Outcome, result.Value = cli.OutcomeIssues, commit
		}
		// Withhold the successful acceptance from the synchronization
		// adapter. The caller still receives the complete local result.
		local = &result
		return cli.Result{Outcome: cli.OutcomeIssues}
	})
	result := sync.Run(ctx, inv)
	if local != nil {
		return *local
	}
	return result
}

func plainHistory(ctx context.Context, root, expected string) bool {
	repo, err := gitraw.Discover(ctx, root)
	if err != nil {
		return false
	}
	if repo.Head == nil {
		return expected == ""
	}
	if expected != "" && repo.Head.String() != expected {
		return false
	}
	audit, err := repo.Audit(ctx)
	return err == nil && plainblock.CheckPublication(ctx, repo, audit) == nil
}
