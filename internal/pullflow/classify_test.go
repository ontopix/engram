package pullflow

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/ontopix/engram/internal/managedread"
)

func TestClassifyReadErrorTreatsConcurrentReadAsConcurrency(t *testing.T) {
	t.Parallel()
	err := classifyReadError(context.Background(), "inspect pull input", fmt.Errorf("status: %w", managedread.ErrConcurrent))
	if kind := KindOf(err); kind != ErrorConcurrency {
		t.Fatalf("kind = %q, want %q", kind, ErrorConcurrency)
	}
	if !errors.Is(err, managedread.ErrConcurrent) {
		t.Fatalf("classified error lost its cause: %v", err)
	}
	if kind := KindOf(classifyReadError(context.Background(), "inspect pull input", errors.New("other"))); kind != ErrorRepository {
		t.Fatalf("unrelated failure kind = %q, want %q", kind, ErrorRepository)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if kind := KindOf(classifyReadError(cancelled, "inspect pull input", managedread.ErrConcurrent)); kind != ErrorCancelled {
		t.Fatalf("cancelled kind = %q, want %q", kind, ErrorCancelled)
	}
}
