//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package plainblock

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestSourceWaitsForABriefIndexLock(t *testing.T) {
	root := fixture(t)
	must(t, Mark(t.Context(), root, testID))
	lock := filepath.Join(root, ".git", "index.lock")
	must(t, os.WriteFile(lock, nil, 0600))
	released := time.AfterFunc(300*time.Millisecond, func() { os.Remove(lock) })
	defer released.Stop()
	must(t, Check(t.Context(), root, testID))

	// Nobody releases this one: it stays a refusal, and it stays in place.
	must(t, os.WriteFile(lock, nil, 0600))
	if Check(t.Context(), root, testID) == nil {
		t.Fatal("admitted an abandoned index lock")
	}
	must(t, os.Remove(lock))
}

func TestCheckToleratesConcurrentStatus(t *testing.T) {
	root := fixture(t)
	file := filepath.Join(root, "note.md")
	must(t, os.WriteFile(file, []byte("synthetic\n"), 0600))
	runGit(t, root, "add", "note.md")
	runGit(t, root, "commit", "-m", "note")
	must(t, Mark(t.Context(), root, testID))

	ctx, stop := context.WithCancel(t.Context())
	var loop sync.WaitGroup
	loop.Go(func() {
		for ctx.Err() == nil {
			now := time.Now()
			os.Chtimes(file, now, now)
			exec.CommandContext(ctx, "git", "-C", root, "status").Run()
		}
	})
	defer loop.Wait()
	defer stop()
	for i := range 100 {
		if err := Check(t.Context(), root, testID); err != nil {
			t.Fatalf("check %d: %v", i, err)
		}
	}
}
