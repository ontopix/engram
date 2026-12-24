package controller

import "errors"

// Blocked refines ErrConflict or ErrPending with the cause the operator can
// act on. Messages are constants: they never carry a path, a branch, an
// object ID or a destination.
type Blocked struct {
	base    error
	Message string
	// Remedy names the command that clears or explains the block.
	Remedy string
}

func (b *Blocked) Error() string { return b.Message }
func (b *Blocked) Unwrap() error { return b.base }

// over keeps the class of the error being explained.
func (b *Blocked) over(err error) error {
	next := *b
	next.base = ErrConflict
	if errors.Is(err, ErrPending) {
		next.base = ErrPending
	}
	return &next
}

const (
	remedyRecover = "engram doctor --recover"
	remedyReplay  = "engram pull --continue or engram pull --abort"
)

var (
	errDraft = &Blocked{ErrConflict,
		"encrypted operation blocked: the clone has staged or unstaged changes; list them with engram status, then commit or discard them", "engram status"}
	errLocalRecovery = &Blocked{ErrConflict,
		"encrypted operation blocked: an interrupted local operation needs recovery; run " + remedyRecover + ", which repairs it without a key or network access", remedyRecover}
	errReplay = &Blocked{ErrPending,
		"encrypted operation blocked: a pull stopped on a conflict or a rejected resolution; resolve and stage it, then run " + remedyReplay, remedyReplay}
	errNoReplay = &Blocked{ErrConflict,
		"no interrupted encrypted pull awaits --continue or --abort", "engram status"}
	errTransfer = &Blocked{ErrPending,
		"encrypted operation blocked: the outcome of an earlier publication is unconfirmed; run " + remedyRecover + " with the private key", remedyRecover}
	errInstall = &Blocked{ErrPending,
		"encrypted operation blocked: the clone was not completely installed; run " + remedyRecover + " with the private key", remedyRecover}
	errCheckpoint = &Blocked{ErrConflict,
		"encrypted queue blocked: the locally verified history trails the observed publication; run engram pull", "engram pull"}
	errRules = &Blocked{ErrConflict,
		"encrypted queue blocked: another engram version verified the local history under different rules; run engram pull to verify it again", "engram pull"}
	errBusy = &Blocked{ErrConflict,
		"encrypted operation blocked: another engram process holds this clone's operation lock; retry when it ends", ""}
	errIndexLock = &Blocked{ErrConflict,
		"encrypted operation blocked: Git holds the index lock; let the other Git process end, and if none is running remove the abandoned index.lock from the clone's .git directory", ""}
	errBinding = &Blocked{ErrConflict,
		"encrypted operation blocked: the checkout does not match its encrypted binding; it was moved, copied or replaced", ""}
	errBranch = &Blocked{ErrConflict,
		"encrypted operation blocked: the checkout is not on the branch bound to its destination", "engram status"}
	errUnrelated = &Blocked{ErrConflict,
		"encrypted operation blocked: the local and published histories are unrelated", ""}
)
