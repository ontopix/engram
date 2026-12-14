package doctor

import (
	"context"
	"fmt"
	"os"

	"github.com/ontopix/engram/internal/advisorylock"
	"github.com/ontopix/engram/internal/syncstate"
)

// SyncGrantReport is the command layer's view of the clone's
// synchronization grant. Grants live in controller configuration, outside
// every store, so doctor cannot read them on its own.
type SyncGrantReport struct {
	Status Status
	Detail string
	// Observation selects the advisory remote observation to report, when a
	// grant names one.
	Observation *syncstate.Key
}

// SyncGrantInspector reports the grant for the managed store at target.
type SyncGrantInspector func(ctx context.Context, target string) SyncGrantReport

func inspectSync(ctx context.Context, current *inspection, grants SyncGrantInspector) {
	if current.repository == nil {
		setRequired(&current.result, "sync.grant", Error, nil, "managed repository is unavailable")
		setRequired(&current.result, "sync.lock", Error, nil, "managed repository is unavailable")
		return
	}
	inspectSyncGrant(ctx, current, grants)
	inspectSyncLock(current)
}

func inspectSyncGrant(ctx context.Context, current *inspection, grants SyncGrantInspector) {
	if grants == nil {
		return
	}
	report := grants(ctx, current.target)
	if report.Status == OK && report.Detail == "" && report.Observation == nil {
		// No grant is the healthy default and needs no detail.
		return
	}
	message := report.Detail
	status := report.Status
	if report.Observation != nil {
		observation, err := syncstate.Load(current.repository.CommonGitDir, *report.Observation)
		switch {
		case err != nil:
			if status == OK {
				status = Warning
			}
			message += "; remote observation is unreadable and is replaced by the next pull, push, or sync"
		case observation == nil:
			message += "; remote not yet observed"
		default:
			message += "; remote last observed at " + observation.ObservedAt
			if observation.IntegratedAt != nil {
				message += ", last integrated at " + *observation.IntegratedAt
			}
		}
	}
	setRequired(&current.result, "sync.grant", status, nil, message)
}

func inspectSyncLock(current *inspection) {
	name := syncstate.OperationLockPath(current.repository.CommonGitDir)
	held, owner, err := advisorylock.Inspect(name)
	switch {
	case err != nil:
		setRequired(&current.result, "sync.lock", Error, pathPointer(name), "operation lock is unreadable: "+err.Error())
	case !held:
		// The lock is released by the operating system when its holder
		// exits, so a leftover file never blocks anything; a free lock is
		// the healthy default.
	case owner != nil && owner.PID == os.Getpid() && owner.Operation == "doctor":
		setRequired(&current.result, "sync.lock", OK, pathPointer(name), "operation lock is held by this doctor invocation")
	case owner != nil:
		setRequired(&current.result, "sync.lock", OK, pathPointer(name),
			fmt.Sprintf("operation lock is held by live process %d on %s (%s) since %s", owner.PID, owner.Hostname, owner.Operation, owner.StartedAt))
	default:
		setRequired(&current.result, "sync.lock", OK, pathPointer(name), "operation lock is held by a live process")
	}
}
