package outergit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ontopix/engram/internal/gitraw"
)

func TestBoundPrivateScratch(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "operation")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, err := WithScratch(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "no-system-temp")
	t.Setenv("TMPDIR", missing)
	t.Setenv("TMP", missing)
	t.Setenv("TEMP", missing)
	if _, err := NewScratchDir(t.Context(), missing); !errors.Is(err, ErrScratch) {
		t.Fatal("missing standalone base", err)
	}
	work, err := newBare(ctx, gitraw.SHA1)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(work.root) != root {
		t.Fatal("outgoing candidate outside the operation")
	}
	if err := work.close(); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := NewScratchDir(cancelled, dir); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled operation", err)
	}
	if err := os.Rename(root, root+"-old"); err != nil {
		t.Fatal(err)
	}
	if _, err := NewScratchDir(ctx, dir); !errors.Is(err, ErrScratch) {
		t.Fatal("fell back after removal", err)
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := NewScratchDir(ctx, dir); !errors.Is(err, ErrScratch) {
		t.Fatal("accepted replacement", err)
	}
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"", ".", missing, root} {
		if _, err := WithScratch(t.Context(), invalid); !errors.Is(err, ErrScratch) {
			t.Fatal("invalid binding", err)
		}
	}
}
