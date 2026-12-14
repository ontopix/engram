package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestExecutableValidationEvidence(t *testing.T) {
	binary, root := buildExecutable(t)
	env := executableTestEnvironment(t)
	store := filepath.Join(t.TempDir(), "memory")
	if err := os.CopyFS(store, os.DirFS(filepath.Join(root, "examples", "schema-versions"))); err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(store, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(store, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	run := func(status int, args ...string) map[string]any {
		t.Helper()
		return runExecutableEnvelope(t, binary, root, env, status, append(args, "--format", "json")...)
	}

	const refs = ".engram/routines/sweep/refs"
	if err := os.MkdirAll(filepath.Join(store, refs), 0o755); err != nil {
		t.Fatal(err)
	}
	write("README.md", "---\ndescription: Validation test.\ncatalog: none\n---\n# Store\n\n"+
		"<!-- engram:routines -->\n- sweep — `0 3 * * *` UTC — Sweep.\n<!-- /engram:routines -->\n")
	write(".engram/routines/sweep/ROUTINE.md", "---\nengram: routine/v2\nname: sweep\ndescription: Sweep.\ncron: \"0 3 * * *\"\n---\n[References](refs/)\n")
	portable := run(0, "check", store)["result"].(map[string]any)
	if !reflect.DeepEqual(portable["findings"], []any{}) {
		t.Fatalf("portable check = %#v", portable)
	}
	for _, args := range [][]string{{"init", store, "--dry-run"}, {"init", store}} {
		envelope := run(2, args...)
		failure := envelope["error"].(map[string]any)
		if failure["kind"] != "capability" || !strings.Contains(failure["message"].(string), refs) || !reflect.DeepEqual(envelope["result"], map[string]any{}) {
			t.Fatalf("init = %#v", envelope)
		}
	}
	write(refs+"/source.txt", "source\n")
	run(0, "init", store)
	noop := run(0, "--store", store, "commit", "--dry-run")["result"].(map[string]any)
	if !reflect.DeepEqual(noop["changes"], []any{}) || noop["validation"] != nil {
		t.Fatalf("no-op = %#v", noop)
	}

	// Removing an append-only record proves E502 even when the remaining
	// source cannot be decoded. Both rejections have a definitive diff.
	head := runFixtureGit(t, env, "-C", store, "rev-parse", "HEAD")
	if err := os.Remove(filepath.Join(store, "2026-11-01.md")); err != nil {
		t.Fatal(err)
	}
	want := []any{
		map[string]any{"operation": "deleted", "path": "2026-11-01.md"},
		map[string]any{"operation": "added", "path": "asset.txt"},
		map[string]any{"operation": "added", "path": "reader.md"},
	}
	for _, test := range []struct {
		prefix          string
		exit            int
		outcome, status string
		codes           []string
	}{
		{"", 1, "issues", "complete", []string{"E502", "E503", "E401"}},
		{"\ufeff", 3, "indeterminate", "indeterminate", []string{"E502", "E108"}},
	} {
		write("reader.md", test.prefix+"---\ntype: note@v1\ndescription: Reader.\n---\n[[2026-11-01]]\n")
		if test.prefix == "" {
			write("asset.txt", "staged\n")
			run(0, "--store", store, "add", "2026-11-01.md", "asset.txt", "reader.md")
			write("asset.txt", "unstaged\n")
		} else {
			run(0, "--store", store, "add", "reader.md")
		}
		index := read(".git/index")
		for _, options := range [][]string{{"--dry-run"}, {"-m", "Rejected removal"}} {
			envelope := run(test.exit, append([]string{"--store", store, "commit"}, options...)...)
			result := envelope["result"].(map[string]any)
			validation := result["validation"].(map[string]any)
			var codes []string
			for _, finding := range validation["findings"].([]any) {
				codes = append(codes, finding.(map[string]any)["code"].(string))
			}
			if envelope["outcome"] != test.outcome || envelope["error"] != nil || result["created"] != false ||
				result["commit"] != nil || result["sync"] != nil || result["dry_run"] != (options[0] == "--dry-run") ||
				!reflect.DeepEqual(result["changes"], want) || validation["status"] != test.status || !reflect.DeepEqual(codes, test.codes) {
				t.Fatalf("commit = %#v", envelope)
			}
			if runFixtureGit(t, env, "-C", store, "rev-parse", "HEAD") != head ||
				!bytes.Equal(index, read(".git/index")) || string(read("asset.txt")) != "unstaged\n" {
				t.Fatal("rejection changed HEAD, the index or the working draft")
			}
		}
	}
}
