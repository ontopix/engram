package pullflow

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestInspectReplayNamesTheLaterConflictingSourceByItsOwnSubject(t *testing.T) {
	fixture := newPullFixture(t)
	appendTestFile(t, filepath.Join(fixture.local, "topics", "derived-state.md"), "\nLocal first.\n")
	gitTest(t, fixture.local, "add", "topics/derived-state.md")
	gitTest(t, fixture.local, "commit", "--no-verify", "-m", "local first")
	appendTestFile(t, filepath.Join(fixture.local, "topics", "why-files.md"), "\nLocal second.\n")
	gitTest(t, fixture.local, "add", "topics/why-files.md")
	gitTest(t, fixture.local, "commit", "--no-verify", "-m", "local second\n\nbody")
	original := testTip(t, fixture.local)
	appendTestFile(t, filepath.Join(fixture.remoteWork, "topics", "why-files.md"), "\nRemote edit.\n")
	gitTest(t, fixture.remoteWork, "add", "topics/why-files.md")
	gitTest(t, fixture.remoteWork, "commit", "--no-verify", "-m", "remote")
	gitTest(t, fixture.remoteWork, "push", "origin", "main")

	puller := fixture.puller(t)
	result, err := puller.Pull(t.Context(), openStore(t, fixture.local), "origin", "main")
	if err != nil || result.State != Conflict || result.Replayed != 1 || result.Cause != CauseContent {
		t.Fatalf("pull = %#v, %v", result, err)
	}
	report, err := InspectReplay(t.Context(), openStore(t, fixture.local))
	if err != nil {
		t.Fatal(err)
	}
	if report.Source == nil || report.Source.ID != original || report.Source.Message != "local second" || report.Remaining != 1 {
		t.Fatalf("source = %#v remaining=%d", report.Source, report.Remaining)
	}
	if !slices.Equal(report.Conflicts, []string{"topics/why-files.md"}) || !slices.Contains(report.Records, "topics/why-files.md") {
		t.Fatalf("conflicts=%v records=%v", report.Conflicts, report.Records)
	}
	aborted, err := puller.AbortInspected(t.Context(), openStore(t, fixture.local), report)
	if err != nil || aborted.State != Aborted || testTip(t, fixture.local) != original {
		t.Fatalf("abort = %#v, %v", aborted, err)
	}
}

func TestAbortInspectedRefusesADraftThatChangedAfterInspection(t *testing.T) {
	fixture := replayTerminalFixture(t, true)
	puller := fixture.puller(t)
	result, err := puller.Pull(t.Context(), openStore(t, fixture.local), "origin", "main")
	if err != nil || result.State != Conflict {
		t.Fatalf("pull = %#v, %v", result, err)
	}
	report, err := InspectReplay(t.Context(), openStore(t, fixture.local))
	if err != nil {
		t.Fatal(err)
	}
	// Another process stages work between inspection and the abort.
	appendTestFile(t, filepath.Join(fixture.local, "topics", "derived-state.md"), "\nConcurrent work.\n")
	gitTest(t, fixture.local, "add", "topics/derived-state.md")

	_, err = puller.AbortInspected(t.Context(), openStore(t, fixture.local), report)
	if !errors.Is(err, ErrDraftChanged) {
		t.Fatalf("abort error = %v", err)
	}
	active, err := Active(openStore(t, fixture.local).Repository())
	if err != nil || active == nil {
		t.Fatalf("replay was not retained: %#v, %v", active, err)
	}
	if staged := gitTest(t, fixture.local, "diff", "--cached", "--name-only"); !strings.Contains(staged, "topics/derived-state.md") {
		t.Fatalf("concurrent staged work was discarded: %q", staged)
	}
}
