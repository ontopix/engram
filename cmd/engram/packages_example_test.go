package main

import (
	"bytes"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestMemoryPackagesInstallIndependently(t *testing.T) {
	binary, root := buildExecutable(t)
	installer := filepath.Join(t.TempDir(), "install-package"+filepath.Ext(binary))
	build := exec.Command("go", "build", "-trimpath", "-o", installer, "./examples/install-package.go")
	build.Dir = root
	build.Env = append(os.Environ(), "GOWORK=off")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build package example: %v: %s", err, output)
	}

	// Share only immutable seed histories. Every invocation gets its own
	// bare destination, physical checkout, author and grant registry.
	seed := func(files map[string]string, args ...string) string {
		t.Helper()
		store := filepath.Join(t.TempDir(), "seed")
		if err := os.CopyFS(store, os.DirFS(filepath.Join(root, "examples", "minimal"))); err != nil {
			t.Fatal(err)
		}
		for file, data := range files {
			p := filepath.Join(store, file)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		runExecutableEnvelope(t, binary, root, executableTestEnvironment(t), 0,
			append([]string{"init", store, "--format", "json"}, args...)...)
		return store
	}
	minimal := seed(nil)
	inherited := seed(nil, "--schema", "person@v1", "--schema", "project@v1", "--schema", "journal-entry@v1")
	suite := packageSuite{binary, installer, root}
	for _, name := range []string{"journal", "people", "project"} {
		for _, mode := range []string{"off", "grant"} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				for _, test := range []packageCase{
					{"clean", minimal, ""},
					{"wrong-base", minimal, "shared destination or reviewed base changed"},
					{"untracked", minimal, "local-note.md"},
					{"staged", minimal, "unexpected staged changes"},
					{"map-prose", minimal, "README.md"},
					{"partially-staged-map", minimal, "unexpected staged changes"},
					{"inherited", inherited, "inherited family"},
					{"pending-commit", minimal, "reviewed base"},
					{"existing-directory", minimal, "destination already exists"},
				} {
					t.Run(test.scenario, func(t *testing.T) {
						suite.exercise(t, name, mode, test)
					})
				}
			})
		}
	}

	// The journal's second family must also be detected across revisions.
	period := packageBytes(t, filepath.Join(root, "examples/packages/journal/.engram/schemas/period-review@v1.md"))
	v2 := strings.NewReplacer("version: 1", "version: 2", "period-review@v1", "period-review@v2").Replace(string(period))
	for _, test := range []packageCase{
		{"second-family", seed(map[string]string{".engram/schemas/period-review@v2.md": v2}), "inherited family period-review"},
		{"no-catalog", seed(map[string]string{"README.md": "---\ndescription: No catalog\ncatalog: none\n---\n# Root\n"}), ""},
		{"missing-author", minimal, "configure user.name"},
		{"root-hook", seed(map[string]string{".engram/hooks/prepare-changeset/10-test.sh": "#!/usr/bin/env sh\nexit 1\n"}), "root preparation hook"},
	} {
		t.Run(test.scenario, func(t *testing.T) {
			t.Parallel()
			suite.exercise(t, "journal", "grant", test)
		})
	}
}

type packageSuite struct{ binary, installer, root string }
type packageCase struct{ scenario, source, refusal string }

func (suite packageSuite) exercise(t *testing.T, name, mode string, test packageCase) {
	binary, root := suite.binary, suite.root
	env := executableTestEnvironment(t)
	dir := t.TempDir()
	store, remote := filepath.Join(dir, "memory with spaces"), filepath.Join(dir, "remote.git")
	runFixtureGit(t, env, "clone", "--bare", "--no-hardlinks", test.source, remote)
	runExecutableEnvelope(t, binary, root, env, 0, "clone", fileRepositoryURL(remote), store, "--format", "json")
	git := func(directory string, args ...string) string {
		t.Helper()
		return strings.TrimSpace(runFixtureGit(t, env, append([]string{"-C", directory}, args...)...))
	}
	run := func(args ...string) map[string]any {
		t.Helper()
		envelope := runExecutableEnvelope(t, binary, root, env, 0, append([]string{"--store", store, "--format", "json"}, args...)...)
		return envelope["result"].(map[string]any)
	}
	if test.scenario != "missing-author" {
		git(store, "config", "--local", "user.name", "Package Test")
		git(store, "config", "--local", "user.email", "package@example.test")
	}
	grant := "absent"
	if mode == "grant" {
		run("config", "sync", "grant")
		grant = "active"
	}
	if got := run("config", "sync", "show")["status"]; got != grant {
		t.Fatalf("grant = %v, want %s", got, grant)
	}
	base := git(remote, "rev-parse", "HEAD")
	reviewed := base
	if test.scenario == "clean" || test.scenario == "wrong-base" {
		reviewed = run("shared", "--refresh")["base"].(string)
		if test.scenario == "wrong-base" {
			reviewed = strings.Repeat("0", 64) + ":" + base
		}
	}
	preparePackageCase(t, store, name, test.scenario, run)
	head := git(store, "rev-parse", "HEAD")
	index := filepath.Join(store, ".git", "index")
	beforeIndex, before := packageBytes(t, index), packageTree(t, store)
	code, stdout, stderr := runExecutableWithEnvironment(t, suite.installer, root, env, binary, store, name, reviewed)
	if got := git(remote, "show-ref"); got != base+" refs/heads/main" {
		t.Fatalf("installation changed remote refs: %s", got)
	}
	if refusal := test.refusal; refusal != "" {
		if code != 1 || !strings.Contains(stderr, refusal) {
			t.Fatalf("want refusal containing %q, got %d: %s %s", refusal, code, stdout, stderr)
		}
		if git(store, "rev-parse", "HEAD") != head || !bytes.Equal(beforeIndex, packageBytes(t, index)) || !maps.Equal(before, packageTree(t, store)) {
			t.Fatal("refusal changed HEAD, index bytes or worktree")
		}
		return
	}
	if code != 0 {
		t.Fatalf("install: status=%d stdout=%s stderr=%s", code, stdout, stderr)
	}

	accepted := git(store, "rev-parse", "HEAD")
	if git(store, "rev-parse", "HEAD^") != base || !strings.Contains(stdout, accepted) {
		t.Fatalf("expected one local commit on %s, got %s", base, stdout)
	}
	var want []string
	mapDiff := git(store, "diff", "--numstat", base, accepted, "--", "README.md")
	if test.scenario != "no-catalog" {
		if mapDiff != "1\t0\tREADME.md" {
			t.Fatalf("unexpected root map edit: %q", mapDiff)
		}
		want = append(want, "README.md")
	}
	for file, data := range packageTree(t, filepath.Join(root, "examples", "packages", name)) {
		if strings.HasSuffix(file, "/") {
			continue
		}
		target := name + "/" + file
		want = append(want, target)
		if got := runFixtureGit(t, env, "-C", store, "cat-file", "blob", accepted+":"+target); got != data {
			t.Fatalf("wrong accepted bytes for %s", target)
		}
	}
	slices.Sort(want)
	if got := git(store, "diff", "--name-only", base, accepted); got != strings.Join(want, "\n") {
		t.Fatalf("accepted paths = %q, want %q", got, want)
	}
	run("check", "--history")
	checkPackageRoutines(t, binary, root, env, store, name)
	// Only this separate, explicit publication may move the remote.
	run("sync")
	if got := git(remote, "show-ref"); got != accepted+" refs/heads/main" {
		t.Fatalf("remote refs after authorized sync = %s", got)
	}
}

func preparePackageCase(t *testing.T, store, name, scenario string, run func(...string) map[string]any) {
	t.Helper()
	appendText := func(file, text string) {
		t.Helper()
		p := filepath.Join(store, file)
		if err := os.WriteFile(p, append(packageBytes(t, p), text...), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	switch scenario {
	case "untracked":
		if err := os.WriteFile(filepath.Join(store, "local-note.md"), []byte("---\ntype: note@v1\ndescription: Private draft\n---\n# Keep me\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	case "staged", "pending-commit":
		appendText("topics/why-files.md", "\nUnrelated author edit.\n")
		run("add", "topics/why-files.md")
		if scenario == "pending-commit" {
			run("commit", "--no-sync", "-m", "Unrelated local work")
		}
	case "map-prose", "partially-staged-map":
		if scenario == "partially-staged-map" {
			appendText("README.md", "\nStaged introduction.\n")
			run("add", "README.md")
		}
		appendText("README.md", "\nPrivate editorial draft.\n")
	case "existing-directory":
		if err := os.Mkdir(filepath.Join(store, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func packageBytes(t *testing.T, file string) []byte {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func packageTree(t *testing.T, root string) map[string]string {
	t.Helper()
	tree := make(map[string]string)
	err := fs.WalkDir(os.DirFS(root), ".", func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if file == ".git" {
			return fs.SkipDir
		}
		if entry.IsDir() {
			tree[file+"/"] = ""
		} else {
			tree[file] = string(packageBytes(t, filepath.Join(root, file)))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func checkPackageRoutines(t *testing.T, binary, root string, environment []string, store, name string) {
	t.Helper()
	status, stdout, stderr := runExecutableWithEnvironment(t, binary, root, environment, "--store", store, "routines")
	if status != 0 {
		t.Fatalf("engram routines: status=%d stdout=%s stderr=%s", status, stdout, stderr)
	}
	want := ""
	if name == "journal" {
		want = "journal/.engram/routines/daily-journal\t0 20 * * *\t-\tConsolidates the day's evidence from the authorized sources into one daily journal log.\n" +
			"journal/.engram/routines/monthly-review\t30 20 1 * *\t-\tAssesses the previous fully closed calendar month from the accepted daily records.\n" +
			"journal/.engram/routines/weekly-review\t15 20 * * 1\t-\tAssesses the most recent fully closed ISO week from the accepted daily records.\n"
	}
	if stdout != want {
		t.Fatalf("engram routines =\n%s\nwant\n%s", stdout, want)
	}
}
