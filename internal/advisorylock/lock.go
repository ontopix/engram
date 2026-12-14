// Package advisorylock provides an exclusive host advisory lock on a
// persistent file. The kernel releases the lock when its process exits, so a
// crashed holder never leaves a stale lock behind; the file itself is harmless
// metadata that stays in place between holders.
package advisorylock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// ErrBusy means another holder owns the lock.
var ErrBusy = errors.New("advisory lock is held by another process")

// ErrTimeout means the lock stayed busy for the whole wait.
var ErrTimeout = errors.New("advisory lock wait timed out")

const (
	minimumPoll = 20 * time.Millisecond
	maximumPoll = 250 * time.Millisecond
)

// Owner is the informational record a holder writes into the lock file.
// It is never used to decide whether the lock is held.
type Owner struct {
	PID       int    `json:"pid"`
	Hostname  string `json:"hostname"`
	Operation string `json:"operation"`
	StartedAt string `json:"started_at"`
}

// Lock is one held advisory lock.
type Lock struct {
	file *os.File
	path string
}

// Path returns the lock file path.
func (l *Lock) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// TryAcquire takes the lock without waiting. It creates the lock file and its
// parent directory when they are absent.
func TryAcquire(path, operation string) (*Lock, error) {
	if path == "" {
		return nil, errors.New("empty advisory lock path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockFile(file); err != nil {
		file.Close()
		return nil, err
	}
	lock := &Lock{file: file, path: path}
	lock.writeOwner(operation)
	return lock, nil
}

// Acquire takes the lock, waiting up to timeout while another holder owns it.
// A non-positive timeout tries exactly once. Cancellation of ctx stops the
// wait with ctx's error.
func Acquire(ctx context.Context, path, operation string, timeout time.Duration) (*Lock, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	deadline := time.Now().Add(timeout)
	poll := minimumPoll
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		lock, err := TryAcquire(path, operation)
		if err == nil {
			return lock, nil
		}
		if !errors.Is(err, ErrBusy) {
			return nil, err
		}
		remaining := time.Until(deadline)
		if timeout <= 0 || remaining <= 0 {
			if timeout <= 0 {
				return nil, ErrBusy
			}
			return nil, fmt.Errorf("%w after %s: %w", ErrTimeout, timeout, ErrBusy)
		}
		wait := min(poll, remaining)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		poll = min(poll*2, maximumPoll)
	}
}

// Release unlocks and closes the lock file. The file stays in place.
func (l *Lock) Release() error {
	if l == nil || l.file == nil {
		return nil
	}
	unlockErr := unlockFile(l.file)
	closeErr := l.file.Close()
	l.file = nil
	return errors.Join(unlockErr, closeErr)
}

// Inspect reports whether a live holder owns the lock at path, without
// waiting, together with the last owner record written there. A missing file
// is an unheld lock. The probe briefly takes the lock when it is free.
func Inspect(path string) (held bool, owner *Owner, err error) {
	data, readErr := os.ReadFile(path)
	if errors.Is(readErr, os.ErrNotExist) {
		return false, nil, nil
	}
	if readErr != nil {
		return false, nil, readErr
	}
	if len(data) != 0 {
		var decoded Owner
		if json.Unmarshal(data, &decoded) == nil {
			owner = &decoded
		}
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return false, owner, err
	}
	defer file.Close()
	if err := lockFile(file); err != nil {
		if errors.Is(err, ErrBusy) {
			return true, owner, nil
		}
		return false, owner, err
	}
	return false, owner, unlockFile(file)
}

func (l *Lock) writeOwner(operation string) {
	hostname, _ := os.Hostname()
	data, err := json.Marshal(Owner{PID: os.Getpid(), Hostname: hostname, Operation: operation, StartedAt: time.Now().UTC().Format(time.RFC3339Nano)})
	if err != nil {
		return
	}
	// The owner record is informational; failing to write it never affects
	// the lock itself.
	if l.file.Truncate(0) == nil {
		_, _ = l.file.WriteAt(append(data, '\n'), 0)
	}
}
