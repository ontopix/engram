package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExecutableHistoryAndAttachEvidence(t *testing.T) {
	binary, root := buildExecutable(t)
	environment := executableTestEnvironment(t)
	store := t.TempDir()
	if err := os.CopyFS(store, os.DirFS(filepath.Join(root, "examples", "minimal"))); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		return strings.TrimSpace(runFixtureGit(t, environment, append([]string{"-C", store, "-c", "user.name=Test", "-c", "user.email=test@example.test"}, args...)...))
	}
	git("init", "--initial-branch=main")
	git("add", "--all")
	git("commit", "-m", "root")
	parent := git("rev-parse", "HEAD")
	git("commit", "--allow-empty", "-m", "second")
	tip := git("rev-parse", "HEAD")

	check := []string{"--store", store, "check", "--history", "--format", "json"}
	clean := func(value any) {
		t.Helper()
		validation := value.(map[string]any)
		if findings, ok := validation["findings"].([]any); !ok || len(findings) != 0 || validation["status"] != "complete" {
			t.Errorf("want complete validation with findings: [], got %#v", validation)
		}
	}
	clean(runExecutableEnvelope(t, binary, root, environment, 0, check...)["result"])
	attached := runExecutableEnvelope(t, binary, root, environment, 0, "attach", store, "--project", t.TempDir(), "--format", "json")["result"].(map[string]any)
	clean(attached["validation"])
	audits := attached["audits"].([]any)
	if len(audits) != 2 {
		t.Fatalf("audits = %#v", audits)
	}
	for i, id := range []string{parent, tip} {
		audit := audits[i].(map[string]any)
		if audit["candidate"] != id {
			t.Fatalf("audit %d = %#v", i, audit)
		}
		clean(audit["validation"])
	}

	path := filepath.Join(store, ".git", "objects", parent[:2], parent[2:])
	if err := os.Rename(path, path+".held"); err != nil {
		t.Fatal(err)
	}
	assertExecutableError(t, binary, root, environment, "check", "capability", check)
	clean(runExecutableEnvelope(t, binary, root, environment, 0, "--store", store, "check", "--accepted", "--format", "json")["result"])
	if err := os.Rename(path+".held", path); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path   string
		status int
		code   string
	}{{".hidden", 1, "E603"}, {"bad name", 3, "E107"}} {
		if err := os.WriteFile(filepath.Join(store, test.path), []byte("invalid\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", "--", test.path)
		git("commit", "-m", test.code)
		result := runExecutableEnvelope(t, binary, root, environment, test.status, check...)["result"].(map[string]any)
		found := false
		for _, item := range result["findings"].([]any) {
			if item.(map[string]any)["code"] == test.code {
				found = true
			}
		}
		if !found {
			t.Errorf("want %s in %#v", test.code, result)
		}
	}
}
