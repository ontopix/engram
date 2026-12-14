// Command install-package demonstrates a local-only installation into a
// managed checkout reserved for one writer. See packages/README.md.
package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ontopix/engram/internal/changeset"
	"github.com/ontopix/engram/internal/managedread"
)

// Use a closed inventory. A stray file in the source checkout must never
// become part of the installation, even under a routine directory.
//
//go:embed packages/people/README.md packages/people/.engram/schemas/person@v1.md
//go:embed packages/project/README.md packages/project/.engram/schemas/project@v1.md
//go:embed packages/journal/README.md packages/journal/daily/README.md
//go:embed packages/journal/weekly/README.md packages/journal/monthly/README.md
//go:embed packages/journal/.engram/schemas/journal-entry@v1.md
//go:embed packages/journal/.engram/schemas/period-review@v1.md
//go:embed packages/journal/.engram/routines/daily-journal/ROUTINE.md
//go:embed packages/journal/.engram/routines/weekly-review/ROUTINE.md
//go:embed packages/journal/.engram/routines/monthly-review/ROUTINE.md
var packages embed.FS

//go:embed packages/README.md
var packageMap string

type store struct{ binary, root, base, sharedBase string }

func (s store) run(result any, args ...string) {
	command := exec.Command(s.binary, append([]string{"--store", s.root, "--format", "json"}, args...)...)
	command.Stderr = os.Stderr
	output, err := command.Output()
	if err != nil {
		log.Fatalf("engram %v failed (%v)\n%s", args, err, output)
	}
	var envelope struct {
		Version int
		Outcome string
		Result  json.RawMessage
	}
	if err := json.Unmarshal(output, &envelope); err != nil {
		log.Fatalf("decode engram %v: %v", args, err)
	}
	if envelope.Version != 1 || envelope.Outcome != "ok" || len(envelope.Result) == 0 || envelope.Result[0] != '{' {
		log.Fatalf("unexpected engram %v result: %s", args, output)
	}
	if result != nil {
		if err := json.Unmarshal(envelope.Result, result); err != nil {
			log.Fatalf("decode engram %v: %v", args, err)
		}
	}
}

func (s store) checkStatus(want []changeset.Change) {
	var state managedread.StatusResult
	s.run(&state, "status")
	if state.Mode != managedread.StatusNormal || state.Accepted.Commit == nil || *state.Accepted.Commit != s.base {
		log.Fatal("expected a normal checkout at the reviewed base. Inspect status and log for pending commits or replay")
	}
	if s.sharedBase != "" {
		// Network authority belongs to the caller. Re-check the actual granted
		// destination offline, even if the configured upstream is different.
		var shared struct{ Base string }
		s.run(&shared, "shared")
		if shared.Base != s.sharedBase {
			log.Fatal("shared destination or reviewed base changed")
		}
	} else if u := state.Upstream; u != nil && u.ObservedTip != nil && *u.ObservedTip != s.base {
		log.Fatal("reviewed base differs from the last observed upstream. Review pending commits or use a clean clone")
	}
	if state.Staged == nil || state.Unstaged == nil {
		log.Fatal("missing staged or unstaged inventory")
	}
	if !slices.Equal(state.Staged, want) {
		log.Fatalf("unexpected staged changes: %v. Isolate the installation in a clean checkout", state.Staged)
	}
	if len(state.Unstaged) != 0 {
		log.Fatalf("unrelated working draft: %v. Isolate the installation in a clean checkout", state.Unstaged)
	}
}

func (s store) preflight(name string, files []string) []byte {
	target := filepath.Join(s.root, name)
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		if err != nil {
			log.Fatal(err)
		}
		log.Fatalf("destination already exists: %s", target)
	}
	s.checkStatus(nil)
	before := read(filepath.Join(s.root, "README.md"))
	// A fresh clone lacks the local author required for managed commits.
	// Consult only this checkout, without inherited Git routing or includes.
	for _, key := range []string{"user.name", "user.email"} {
		cmd := exec.Command("git", "-C", s.root, "config", "--local", "--no-includes", "--get", key)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
		if value, err := cmd.Output(); err != nil || len(bytes.TrimSpace(value)) == 0 {
			log.Fatalf("configure %s locally in the store before installing", key)
		}
	}
	var inventory struct{ Schemas []struct{ Type, Path string } }
	s.run(&inventory, "schema", "list")
	if inventory.Schemas == nil {
		log.Fatal("missing schema inventory")
	}
	for _, file := range files {
		if path.Dir(file) != name+"/.engram/schemas" {
			continue
		}
		family, _, _ := strings.Cut(path.Base(file), "@")
		for _, schema := range inventory.Schemas {
			if schema.Type == family {
				log.Fatalf("inherited family %s at %s (E304). Compare contracts and policies before adapting the package", family, schema.Path)
			}
		}
	}
	// A root hook could change the reviewed candidate or have external
	// effects, even when the controller has already trusted it.
	var hooks struct{ Hooks []struct{ Path string } }
	s.run(&hooks, "hooks", "list", "--state", "accepted")
	if hooks.Hooks == nil {
		log.Fatal("missing hook inventory")
	}
	for _, hook := range hooks.Hooks {
		if strings.HasPrefix(hook.Path, ".engram/") {
			log.Fatalf("root preparation hook %s needs a separate review", hook.Path)
		}
	}
	return before
}

func read(file string) []byte {
	data, err := os.ReadFile(file)
	if err != nil {
		log.Fatal(err)
	}
	return data
}

// Only the package's own catalog line may have been inserted. In particular,
// validating a map alone cannot rule out unrelated changes to its prose.
func validInsertion(name string, before, after []byte) bool {
	for line := range strings.SplitAfterSeq(packageMap, "\n") {
		if strings.HasPrefix(line, "- ["+name+"/](") {
			return len(after) == len(before)+len(line) && bytes.Equal(bytes.Replace(after, []byte(line), nil, 1), before)
		}
	}
	return false
}

func packageFiles(name string) []string {
	var files []string
	err := fs.WalkDir(packages, "packages/"+name, func(file string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			files = append(files, strings.TrimPrefix(file, "packages/"))
		}
		return err
	})
	if err != nil {
		log.Fatal(err)
	}
	return files
}

func main() {
	log.SetFlags(0)
	if len(os.Args) != 5 || !slices.Contains([]string{"journal", "people", "project"}, os.Args[3]) {
		log.Fatal("usage: install-package ENGRAM STORE journal|people|project REVIEWED_BASE")
	}
	s := store{binary: os.Args[1], root: os.Args[2], base: os.Args[4]}
	if _, id, ok := strings.Cut(s.base, ":"); ok {
		s.sharedBase, s.base = s.base, id
	}
	name := os.Args[3]
	files := packageFiles(name)
	source, err := fs.Sub(packages, "packages/"+name)
	if err != nil {
		log.Fatal(err)
	}
	before := s.preflight(name, files)
	target := filepath.Join(s.root, name)
	if err := os.Mkdir(target, 0o755); err != nil {
		log.Fatal(err)
	}
	if err := os.CopyFS(target, source); err != nil {
		log.Fatal(err)
	}
	var formatted struct{ Changed bool }
	s.run(&formatted, "fmt", "README.md")
	want := make([]changeset.Change, 0, len(files)+1)
	if formatted.Changed {
		want = append(want, changeset.Change{Operation: changeset.Modified, Path: "README.md"})
	}
	for _, file := range files {
		want = append(want, changeset.Change{Operation: changeset.Added, Path: file})
	}
	args := []string{"add"}
	for _, change := range want {
		args = append(args, change.Path)
	}
	s.run(nil, args...)
	s.run(nil, "check", "--staged")
	// With no unstaged changes, the working files are the staged bytes.
	s.checkStatus(want)
	after := read(filepath.Join(s.root, "README.md"))
	if !bytes.Equal(before, after) && !validInsertion(name, before, after) {
		log.Fatal("unexpected README.md edit. Inspect the staged map")
	}
	for _, file := range files {
		data, err := packages.ReadFile("packages/" + file)
		if err != nil || !bytes.Equal(data, read(filepath.Join(s.root, file))) {
			log.Fatalf("unexpected staged content in %s", file)
		}
	}
	var accepted struct {
		Created bool
		Commit  string
		Changes []changeset.Change
		Sync    any
	}
	s.run(&accepted, "commit", "--no-sync", "-m", "Install the "+name+" package")
	if !accepted.Created || accepted.Commit == "" || accepted.Sync != nil || !slices.Equal(accepted.Changes, want) {
		log.Fatal("unexpected commit result. Inspect the accepted history before retrying")
	}
	fmt.Printf("Installed %s locally at %s. No synchronization requested.\n", name, accepted.Commit)
}
