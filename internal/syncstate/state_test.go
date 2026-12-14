package syncstate

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRecordKeepsObservationAndIntegrationSeparate(t *testing.T) {
	t.Parallel()
	gitDir := t.TempDir()
	key := Key{URL: "https://example.test/memory.git", RemoteRef: "refs/heads/main"}
	if observation, err := Load(gitDir, key); err != nil || observation != nil {
		t.Fatalf("empty load = %#v, %v", observation, err)
	}
	first, second := "1111", "2222"
	at := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	if err := Record(gitDir, Update{Key: key, Remote: "origin", Branch: "refs/heads/main", Tip: &first, Integrated: true, At: at}); err != nil {
		t.Fatal(err)
	}
	observation, err := Load(gitDir, key)
	if err != nil || observation == nil || *observation.ObservedTip != first || observation.IntegratedTip == nil || *observation.IntegratedTip != first {
		t.Fatalf("integrated observation = %#v, %v", observation, err)
	}
	// A later observation of a different tip that was not integrated, such
	// as a rejected push, must not keep reporting the clone as integrated.
	if err := Record(gitDir, Update{Key: key, Remote: "origin", Branch: "refs/heads/main", Tip: &second, At: at.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	observation, err = Load(gitDir, key)
	if err != nil || *observation.ObservedTip != second || observation.IntegratedObserved() || observation.IntegratedTip == nil || *observation.IntegratedTip != first || observation.IntegratedAt == nil {
		t.Fatalf("observation after newer tip = %#v, %v", observation, err)
	}
	// Re-observing the integrated tip keeps the integration.
	if err := Record(gitDir, Update{Key: key, Tip: &second, Integrated: true, At: at.Add(2 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := Record(gitDir, Update{Key: key, Tip: &second, At: at.Add(3 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	observation, _ = Load(gitDir, key)
	if observation.IntegratedTip == nil || *observation.IntegratedTip != second {
		t.Fatalf("same-tip observation dropped integration: %#v", observation)
	}
	other := Key{URL: "https://example.test/other.git", RemoteRef: "refs/heads/main"}
	if observation, err := Load(gitDir, other); err != nil || observation != nil {
		t.Fatalf("observation leaked to another destination: %#v, %v", observation, err)
	}
}

func TestMalformedObservationsAreReplacedOnRecord(t *testing.T) {
	t.Parallel()
	gitDir := t.TempDir()
	if err := os.MkdirAll(Directory(gitDir), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(Directory(gitDir), observationsFile)
	if err := os.WriteFile(path, []byte(`{"version":7}`), 0o600); err != nil {
		t.Fatal(err)
	}
	key := Key{URL: "file:///remote.git", RemoteRef: "refs/heads/main"}
	if _, err := Load(gitDir, key); err == nil {
		t.Fatal("malformed observations loaded")
	}
	tip := "abcd"
	if err := Record(gitDir, Update{Key: key, Tip: &tip}); err != nil {
		t.Fatal(err)
	}
	if observation, err := Load(gitDir, key); err != nil || observation == nil {
		t.Fatalf("load after replacement = %#v, %v", observation, err)
	}
}
