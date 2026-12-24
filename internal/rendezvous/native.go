package rendezvous

import (
	"context"
	"errors"
	"os"
	"time"
)

// nativeLockWait bounds the wait for a native Git lock held by another
// process. A git status holds index.lock only while it rewrites stat data.
const nativeLockWait = 5 * time.Second

// AwaitNative retries create, which must take one native Git lock with an
// exclusive creation, while another process holds it. It returns the last
// error once the bounded wait ends. It never removes a lock it does not own.
func AwaitNative(ctx context.Context, create func() error) error {
	deadline := time.Now().Add(nativeLockWait)
	for {
		err := create()
		if !errors.Is(err, os.ErrExist) || !time.Now().Before(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(10 * time.Millisecond):
		}
	}
}
