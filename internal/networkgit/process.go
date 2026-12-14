package networkgit

import (
	"context"
	"errors"
	"os/exec"
	"time"
)

// DefaultStepTimeout bounds one repository-network Git process: a single
// clone, fetch, remote observation, or conditional push. Transport stalls are
// normally detected much earlier by the SSH keepalive and HTTP low-speed
// settings in HardeningConfig; this is the backstop that guarantees a network
// step cannot keep an engram invocation waiting indefinitely.
const DefaultStepTimeout = 10 * time.Minute

// ProcessWaitDelay bounds how long a finished or killed network Git process
// may keep its output pipes open through a descendant, such as ssh or a
// remote helper, before engram stops waiting for them.
const ProcessWaitDelay = 5 * time.Second

// ErrTimeout identifies a network step stopped by its own time limit while
// the caller had not cancelled. It never wraps context.DeadlineExceeded, so
// callers that treat context errors as caller interruption classify it as a
// network failure instead.
var ErrTimeout = errors.New("repository network step exceeded its time limit")

// StepContext derives the context for one network step. A non-positive limit
// selects DefaultStepTimeout.
func StepContext(parent context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	if limit <= 0 {
		limit = DefaultStepTimeout
	}
	return context.WithTimeout(parent, limit)
}

// TimedOut reports whether step ended because of its own deadline while
// parent remained live.
func TimedOut(parent, step context.Context) bool {
	return parent.Err() == nil && errors.Is(step.Err(), context.DeadlineExceeded)
}

// ConfigureProcess bounds pipe draining after the process exits or is killed
// by its context. The process stays in the caller's process group, so an
// interactive interrupt still reaches Git and its transport children.
func ConfigureProcess(command *exec.Cmd) {
	if command != nil {
		command.WaitDelay = ProcessWaitDelay
	}
}
