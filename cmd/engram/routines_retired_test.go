package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// TestManagedStoreConvertsRetiredRoutineDeclarationInPlace covers the upgrade
// of a managed store whose accepted history holds a routine declaration in
// the retired single-file form. Such a store stays conforming and writable,
// and one ordinary changeset replaces the file by a routine directory.
func TestManagedStoreConvertsRetiredRoutineDeclarationInPlace(t *testing.T) {
	binary, root := buildExecutable(t)
	environment := executableTestEnvironment(t)
	store := filepath.Join(t.TempDir(), "memory")
	if err := os.CopyFS(store, os.DirFS(filepath.Join(root, "examples", "minimal"))); err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) {
		t.Helper()
		target := filepath.Join(store, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(store, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	run := func(wantStatus int, arguments ...string) map[string]any {
		t.Helper()
		envelope := runExecutableEnvelope(t, binary, root, environment, wantStatus, append(arguments, "--format", "json")...)
		result, _ := envelope["result"].(map[string]any)
		return result
	}
	// findings returns the "CODE PATH" identities of a validation result and
	// requires it to be complete.
	findings := func(validation map[string]any) []string {
		t.Helper()
		if validation["status"] != "complete" {
			t.Fatalf("validation = %#v, want a complete result", validation)
		}
		identities := []string{}
		items, _ := validation["findings"].([]any)
		for _, item := range items {
			finding := item.(map[string]any)
			identities = append(identities, finding["code"].(string)+" "+finding["path"].(string))
		}
		return identities
	}
	expect := func(label string, got, want []string) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s = %q, want %q", label, got, want)
		}
	}
	stringList := func(value any) []string {
		t.Helper()
		result := []string{}
		for _, item := range value.([]any) {
			result = append(result, item.(string))
		}
		return result
	}

	const retired = ".engram/routines/sweep.md"
	advisory := []string{"W905 " + retired}
	write(retired, "---\nengram: routine/v1\ncron: \"0 3 * * *\"\nstate: sweep-cursor\n---\n# Sweep\n\nRead [[topics/why-files]].\n")

	// Two accepted commits hold the single-file declaration.
	initialized := run(0, "init", store)
	expect("initialization findings", findings(initialized["validation"].(map[string]any)), advisory)
	write("topics/why-files.md", read("topics/why-files.md")+"\nA later note.\n")
	run(0, "--store", store, "add", "--all")
	committed := run(0, "--store", store, "commit", "-m", "Add a later note")
	expect("commit findings", findings(committed["validation"].(map[string]any)), advisory)

	// The store is conforming and writable as it is.
	status := run(0, "--store", store, "status")
	if status["mode"] != "normal" || len(status["staged"].([]any))+len(status["unstaged"].([]any)) != 0 {
		t.Fatalf("status = %#v", status)
	}
	expect("accepted findings", findings(run(0, "--store", store, "check", "--accepted")), advisory)
	expect("history findings", findings(run(0, "--store", store, "check", "--history")), advisory)
	listed := run(0, "--store", store, "routines")
	if len(listed["routines"].([]any))+len(listed["unlistable"].([]any)) != 0 {
		t.Fatalf("routines = %#v; a retired declaration is not a routine", listed)
	}
	expect("retired", stringList(listed["retired"]), []string{retired})

	// Convert in place: the file becomes a routine directory and the map
	// receives the two marker lines, which `fmt` fills.
	if err := os.Remove(filepath.Join(store, filepath.FromSlash(retired))); err != nil {
		t.Fatal(err)
	}
	write(".engram/routines/sweep/ROUTINE.md",
		"---\nengram: routine/v2\nname: sweep\ndescription: Sweeps the store.\ncron: \"0 3 * * *\"\nstate: sweep-cursor\n---\n# Sweep\n\nRead [[topics/why-files]].\n")
	write("README.md", read("README.md")+"\n## Routines\n\n<!-- engram:routines -->\n<!-- /engram:routines -->\n")
	expect("unformatted findings", findings(run(1, "check", store)), []string{"E406 README.md"})
	formatted := run(0, "--store", store, "fmt")
	expect("formatted paths", stringList(formatted["paths"]), []string{"README.md"})

	staged := run(0, "--store", store, "add", "--all")
	operations := []string{}
	for _, item := range staged["staged"].([]any) {
		change := item.(map[string]any)
		operations = append(operations, change["operation"].(string)+" "+change["path"].(string))
	}
	expect("staged changes", operations, []string{
		"deleted " + retired, "added .engram/routines/sweep/ROUTINE.md", "modified README.md",
	})
	expect("staged findings", findings(run(0, "--store", store, "check", "--staged")), []string{})
	converted := run(0, "--store", store, "commit", "-m", "Convert the sweep routine to a routine directory")
	if converted["created"] != true {
		t.Fatalf("conversion commit = %#v", converted)
	}
	expect("conversion findings", findings(converted["validation"].(map[string]any)), []string{})

	// The current state is clean. The lineage audit still reports the
	// advisory of the earlier accepted snapshots, and stays complete.
	expect("accepted findings after conversion", findings(run(0, "--store", store, "check", "--accepted")), []string{})
	expect("history findings after conversion", findings(run(0, "--store", store, "check", "--history")), advisory)
	listed = run(0, "--store", store, "routines")
	if got, want := listed["routines"], []any{map[string]any{
		"path": ".engram/routines/sweep", "name": "sweep", "cron": "0 3 * * *",
		"state": "sweep-cursor", "description": "Sweeps the store.",
	}}; !reflect.DeepEqual(got, want) {
		encoded, _ := json.Marshal(got)
		t.Fatalf("routines = %s, want %#v", encoded, want)
	}
	expect("unlistable after conversion", stringList(listed["unlistable"]), []string{})
	expect("retired after conversion", stringList(listed["retired"]), []string{})
}
