package commands

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ontopix/engram/internal/cli"
)

const routinesRootRegion = "<!-- engram:routines -->\n" +
	"- sweep — `0 3 * * *` UTC — Sweeps the store.\n" +
	"<!-- /engram:routines -->\n"

// routinesStore is a plain snapshot directory, with no Git repository: the
// minimal example plus one routine at the root and one under `topics/`.
func routinesStore(t *testing.T) string {
	t.Helper()
	store := filepath.Join(t.TempDir(), "store")
	if err := os.CopyFS(store, os.DirFS(filepath.Join(repositoryRoot(t), "examples", "minimal"))); err != nil {
		t.Fatal(err)
	}
	writeRoutinesFile(t, store, "README.md", "---\ndescription: Routine test store.\ncatalog: none\n---\n# Store\n\n"+routinesRootRegion)
	writeRoutinesFile(t, store, ".engram/routines/sweep/ROUTINE.md",
		"---\nengram: routine/v2\nname: sweep\ndescription: Sweeps the store.\ncron: \"0 3 * * *\"\nstate: sweep-cursor\n---\n# Sweep\n\nRead [the scope](references/scope.md).\n")
	writeRoutinesFile(t, store, ".engram/routines/sweep/references/scope.md", "# Scope\n\nSee [[topics/why-files]].\n")
	writeRoutinesFile(t, store, ".engram/routines/sweep/scripts/run.sh", "#!/bin/sh\n")
	writeRoutinesFile(t, store, "topics/.engram/routines/digest/ROUTINE.md",
		"---\nengram: routine/v2\nname: digest\ndescription: \"Digests *every* topic.\"\ncron: \"*/30 6-8 * * 1\"\n---\n# Digest\n")
	topics := filepath.Join(store, "topics", "README.md")
	data, err := os.ReadFile(topics)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, "\n<!-- engram:routines -->\n- digest — `*/30 6-8 * * 1` UTC — Digests \\*every\\* topic.\n<!-- /engram:routines -->\n"...)
	if err := os.WriteFile(topics, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return store
}

func writeRoutinesFile(t *testing.T, store, logicalPath, data string) {
	t.Helper()
	name := filepath.Join(store, filepath.FromSlash(logicalPath))
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runRoutinesText(t *testing.T, arguments ...string) (status int, stdout, stderr string) {
	t.Helper()
	app := cli.NewApp()
	RegisterPortable(app)
	var out, errOut bytes.Buffer
	status = app.Run(context.Background(), arguments, &out, &errOut)
	return status, out.String(), errOut.String()
}

func TestRoutinesJSONListsEveryListableRoutine(t *testing.T) {
	store := routinesStore(t)

	// The fixture conforms, so the listing below is of a valid snapshot.
	checked := runJSON(t, context.Background(), "check", store, "--format", "json")
	assertEnvelope(t, checked, "check", cli.OutcomeOK, 0)
	if findings := decodeObject(t, checked.Result)["findings"].([]any); len(findings) != 0 {
		t.Fatalf("fixture findings = %#v", findings)
	}

	envelope := runJSON(t, context.Background(), "--store", store, "routines", "--format", "json")
	assertEnvelope(t, envelope, "routines", cli.OutcomeOK, 0)
	result := decodeObject(t, envelope.Result)
	assertExactKeys(t, result, "routines", "unlistable", "retired")
	want := []any{
		map[string]any{
			"path": ".engram/routines/sweep", "name": "sweep", "cron": "0 3 * * *",
			"state": "sweep-cursor", "description": "Sweeps the store.",
		},
		map[string]any{
			"path": "topics/.engram/routines/digest", "name": "digest", "cron": "*/30 6-8 * * 1",
			"state": nil, "description": "Digests *every* topic.",
		},
	}
	if !reflect.DeepEqual(result["routines"], want) {
		t.Fatalf("routines = %#v, want %#v", result["routines"], want)
	}
	for _, item := range result["routines"].([]any) {
		assertExactKeys(t, item.(map[string]any), "path", "name", "cron", "state", "description")
	}
	for _, key := range []string{"unlistable", "retired"} {
		if items, ok := result[key].([]any); !ok || len(items) != 0 {
			t.Fatalf("%s = %#v, want an empty array", key, result[key])
		}
	}
}

func TestRoutinesTextOneRoutinePerLine(t *testing.T) {
	store := routinesStore(t)
	status, stdout, stderr := runRoutinesText(t, "--store", store, "routines")
	want := ".engram/routines/sweep\t0 3 * * *\tsweep-cursor\tSweeps the store.\n" +
		"topics/.engram/routines/digest\t*/30 6-8 * * 1\t-\tDigests *every* topic.\n"
	if status != 0 || stdout != want || stderr != "" {
		t.Fatalf("status/stdout/stderr = %d/%q/%q, want 0/%q/\"\"", status, stdout, stderr, want)
	}

	status, stdout, stderr = runRoutinesText(t, "--store", store, "--quiet", "routines")
	if status != 0 || stdout != "" || stderr != "" {
		t.Fatalf("quiet status/stdout/stderr = %d/%q/%q", status, stdout, stderr)
	}
}

func TestRoutinesDiscoversTheStoreFromTheWorkingDirectory(t *testing.T) {
	store := routinesStore(t)
	before, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(filepath.Join(store, "topics")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(before); err != nil {
			t.Errorf("restore working directory: %v", err)
		}
	})
	envelope := runJSON(t, context.Background(), "routines", "--format", "json")
	assertEnvelope(t, envelope, "routines", cli.OutcomeOK, 0)
	if routines := decodeObject(t, envelope.Result)["routines"].([]any); len(routines) != 2 {
		t.Fatalf("routines = %#v", routines)
	}
}

func TestRoutinesWithoutAnyRoutine(t *testing.T) {
	minimal := filepath.Join(repositoryRoot(t), "examples", "minimal")
	envelope := runJSON(t, context.Background(), "--store", minimal, "routines", "--format", "json")
	assertEnvelope(t, envelope, "routines", cli.OutcomeOK, 0)
	result := decodeObject(t, envelope.Result)
	assertExactKeys(t, result, "routines", "unlistable", "retired")
	for _, key := range []string{"routines", "unlistable", "retired"} {
		if items, ok := result[key].([]any); !ok || len(items) != 0 {
			t.Fatalf("%s = %#v, want an empty array", key, result[key])
		}
	}
	status, stdout, stderr := runRoutinesText(t, "--store", minimal, "routines")
	if status != 0 || stdout != "" || stderr != "" {
		t.Fatalf("status/stdout/stderr = %d/%q/%q", status, stdout, stderr)
	}
}

func TestRoutinesReportsDirectoriesThatAreNotListable(t *testing.T) {
	store := routinesStore(t)
	// An invalid declaration and a directory without a declaration are not
	// listable. A declaration in the retired single-file form is not a
	// routine directory at all: it is reported apart.
	writeRoutinesFile(t, store, ".engram/routines/broken/ROUTINE.md",
		"---\nengram: routine/v2\nname: broken\ndescription: Never eligible.\ncron: \"61 3 * * *\"\n---\n# Broken\n")
	writeRoutinesFile(t, store, "topics/.engram/routines/empty/notes.txt", "x\n")
	writeRoutinesFile(t, store, "topics/.engram/routines/legacy.md",
		"---\nengram: routine/v1\ncron: \"0 3 * * *\"\n---\n# Legacy\n")

	envelope := runJSON(t, context.Background(), "--store", store, "routines", "--format", "json")
	assertEnvelope(t, envelope, "routines", cli.OutcomeIssues, 1)
	result := decodeObject(t, envelope.Result)
	routines := result["routines"].([]any)
	if len(routines) != 2 || routines[0].(map[string]any)["path"] != ".engram/routines/sweep" || routines[1].(map[string]any)["path"] != "topics/.engram/routines/digest" {
		t.Fatalf("routines = %#v", routines)
	}
	if want := []any{".engram/routines/broken", "topics/.engram/routines/empty"}; !reflect.DeepEqual(result["unlistable"], want) {
		t.Fatalf("unlistable = %#v, want %#v", result["unlistable"], want)
	}
	if want := []any{"topics/.engram/routines/legacy.md"}; !reflect.DeepEqual(result["retired"], want) {
		t.Fatalf("retired = %#v, want %#v", result["retired"], want)
	}

	status, stdout, stderr := runRoutinesText(t, "--store", store, "--quiet", "routines")
	want := ".engram/routines/sweep\t0 3 * * *\tsweep-cursor\tSweeps the store.\n" +
		"topics/.engram/routines/digest\t*/30 6-8 * * 1\t-\tDigests *every* topic.\n" +
		"not listable: .engram/routines/broken (run `engram check`)\n" +
		"not listable: topics/.engram/routines/empty (run `engram check`)\n" +
		"retired: topics/.engram/routines/legacy.md (run `engram check`)\n"
	if status != 1 || stdout != want || stderr != "" {
		t.Fatalf("status/stdout/stderr = %d/%q/%q, want 1/%q/\"\"", status, stdout, stderr, want)
	}
}

// TestRoutinesReportsRetiredDeclarations checks that retired single-file
// declarations are shown, ordered by path, and never change the outcome:
// they are ignored files, and `check` reports each as an advisory.
func TestRoutinesReportsRetiredDeclarations(t *testing.T) {
	store := routinesStore(t)
	const legacy = "---\nengram: routine/v1\ncron: \"0 3 * * *\"\nstate: sweep-cursor\n---\n# Legacy\n"
	writeRoutinesFile(t, store, "topics/.engram/routines/legacy.md", legacy)
	writeRoutinesFile(t, store, ".engram/routines/sweep.md", legacy)
	writeRoutinesFile(t, store, ".engram/routines/audit.md", "\xff not text\r\n")

	checked := runJSON(t, context.Background(), "check", store, "--format", "json")
	assertEnvelope(t, checked, "check", cli.OutcomeOK, 0)
	wantFindings := []string{
		"W905 .engram/routines/audit.md", "W905 .engram/routines/sweep.md", "W905 topics/.engram/routines/legacy.md",
	}
	var findings []string
	for _, item := range decodeObject(t, checked.Result)["findings"].([]any) {
		finding := item.(map[string]any)
		findings = append(findings, finding["code"].(string)+" "+finding["path"].(string))
	}
	if !reflect.DeepEqual(findings, wantFindings) {
		t.Fatalf("check findings = %q, want %q", findings, wantFindings)
	}

	envelope := runJSON(t, context.Background(), "--store", store, "routines", "--format", "json")
	assertEnvelope(t, envelope, "routines", cli.OutcomeOK, 0)
	result := decodeObject(t, envelope.Result)
	assertExactKeys(t, result, "routines", "unlistable", "retired")
	if routines := result["routines"].([]any); len(routines) != 2 {
		t.Fatalf("routines = %#v; a retired declaration is never listed", routines)
	}
	if unlistable := result["unlistable"].([]any); len(unlistable) != 0 {
		t.Fatalf("unlistable = %#v; a retired declaration is not a routine directory", unlistable)
	}
	wantRetired := []any{".engram/routines/audit.md", ".engram/routines/sweep.md", "topics/.engram/routines/legacy.md"}
	if !reflect.DeepEqual(result["retired"], wantRetired) {
		t.Fatalf("retired = %#v, want %#v", result["retired"], wantRetired)
	}

	status, stdout, stderr := runRoutinesText(t, "--store", store, "routines")
	want := ".engram/routines/sweep\t0 3 * * *\tsweep-cursor\tSweeps the store.\n" +
		"topics/.engram/routines/digest\t*/30 6-8 * * 1\t-\tDigests *every* topic.\n" +
		"retired: .engram/routines/audit.md (run `engram check`)\n" +
		"retired: .engram/routines/sweep.md (run `engram check`)\n" +
		"retired: topics/.engram/routines/legacy.md (run `engram check`)\n"
	if status != 0 || stdout != want || stderr != "" {
		t.Fatalf("status/stdout/stderr = %d/%q/%q, want 0/%q/\"\"", status, stdout, stderr, want)
	}
}

func TestRoutinesErrorKindsAndGrammar(t *testing.T) {
	absent := filepath.Join(t.TempDir(), "absent")
	envelope := runJSON(t, context.Background(), "--store", absent, "routines", "--format", "json")
	assertEnvelope(t, envelope, "routines", cli.OutcomeError, 2)
	if envelope.Error == nil || envelope.Error.Kind != cli.ErrorRepository {
		t.Fatalf("error = %#v", envelope.Error)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelled := runJSON(t, ctx, "routines", "--format", "json")
	assertEnvelope(t, cancelled, "routines", cli.OutcomeError, 2)
	if cancelled.Error == nil || cancelled.Error.Kind != cli.ErrorCancelled {
		t.Fatalf("error = %#v", cancelled.Error)
	}

	positional := runJSON(t, context.Background(), "routines", "topics", "--format", "json")
	assertEnvelope(t, positional, "routines", cli.OutcomeError, 2)
	if positional.Error == nil || positional.Error.Kind != cli.ErrorUsage {
		t.Fatalf("error = %#v", positional.Error)
	}
}
