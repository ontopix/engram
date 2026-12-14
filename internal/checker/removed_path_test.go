package checker

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRemovedRecordLinkCoverage(t *testing.T) {
	const (
		record  = "---\ntype: note@v1\ndescription: Reader.\n---\n"
		broken  = "---\nbroken: [\n---\n"
		link    = "[[old]]\n"
		schema  = ".engram/schemas/entry@v1.md"
		routine = ".engram/routines/sweep/ROUTINE.md"
		support = ".engram/routines/sweep/notes.md"
	)
	listing := routineListing("- sweep — `0 3 * * *` UTC — Sweeps the store.")
	declaration := string(routineDeclaration("sweep", "0 3 * * *", "# Instructions\n"))
	typed := strings.Replace(versionSchema("1", ""), "value: {type: integer}", "value: {type: string, x-engram-link: {types: [note]}}", 1)
	optional := strings.Replace(typed, "types: [note]", "types: [note], must-exist: false", 1)
	reference := strings.Replace(versionRecord("entry@v1", "Reader."), "value: 1", "value: \"[[old]]\"", 1)
	for _, test := range []struct {
		name     string
		files    map[string]string
		status   Status
		findings []string
	}{
		{"body", map[string]string{"reader.md": record + link}, StatusComplete, []string{"E503 old.md", "E401 reader.md"}},
		{"untyped scalar", map[string]string{"reader.md": strings.Replace(record, "Reader.", "\"[[old]]\"", 1)}, StatusComplete, []string{"E503 old.md", "E401 reader.md"}},
		{"required scalar", map[string]string{schema: typed, "reader.md": reference}, StatusComplete, []string{"E503 old.md", "E401 reader.md"}},
		{"optional scalar", map[string]string{schema: optional, "reader.md": reference}, StatusComplete, nil},
		{"optional with required body", map[string]string{schema: optional, "reader.md": reference + link}, StatusComplete, []string{"E503 old.md", "E401 reader.md"}},
		{"unknown requirement", map[string]string{"reader.md": reference}, StatusIndeterminate, []string{"E203 reader.md"}},
		{"unknown scalar and required body", map[string]string{"reader.md": reference + link}, StatusIndeterminate, []string{"E503 old.md", "E203 reader.md", "E401 reader.md"}},
		{"unrelated unknown requirement", map[string]string{"reader.md": strings.Replace(reference, "[[old]]", "[[other]]", 1)}, StatusComplete, []string{"E203 reader.md"}},
		{"BOM", map[string]string{"reader.md": "\ufeff" + record + link}, StatusIndeterminate, []string{"E108 reader.md"}},
		{"independent sources", map[string]string{"reader.md": "\ufeff" + record, "other.md": record + link}, StatusIndeterminate, []string{"E503 old.md", "E401 other.md", "E108 reader.md"}},
		{"no delimiters", map[string]string{"reader.md": link}, StatusIndeterminate, []string{"E201 reader.md"}},
		{"invalid YAML with body", map[string]string{"reader.md": broken + link}, StatusIndeterminate, []string{"E503 old.md", "E201 reader.md", "E401 reader.md"}},
		{"invalid YAML with code", map[string]string{"reader.md": broken + "`[[old]]`\n"}, StatusIndeterminate, []string{"E201 reader.md"}},
		{"map body", map[string]string{"README.md": routineReadme(link)}, StatusComplete, []string{"E401 README.md", "E503 old.md"}},
		{"map YAML", map[string]string{"README.md": broken + link}, StatusComplete, []string{"E209 README.md", "E401 README.md", "E503 old.md"}},
		{"no map delimiters", map[string]string{"README.md": link}, StatusIndeterminate, []string{"E209 README.md"}},
		{"map BOM", map[string]string{"README.md": "\ufeff" + routineReadme(link)}, StatusIndeterminate, []string{"E108 README.md"}},
		{"schema body", map[string]string{schema: typed + link}, StatusComplete, []string{"E401 " + schema, "E503 old.md"}},
		{"schema YAML", map[string]string{schema: broken + link}, StatusComplete, []string{"E303 " + schema, "E401 " + schema, "E503 old.md"}},
		{"no schema delimiters", map[string]string{schema: link}, StatusIndeterminate, []string{"E303 " + schema}},
		{"schema BOM", map[string]string{schema: "\ufeff" + typed + link}, StatusIndeterminate, []string{"E108 " + schema}},
		{"routine only", map[string]string{"README.md": routineReadme(listing), routine: declaration + link, support: link}, StatusComplete, []string{"E401 " + routine, "E401 " + support}},
		{"unreadable support", map[string]string{"README.md": routineReadme(listing), routine: declaration, support: "\ufeff" + link}, StatusComplete, []string{"E108 " + support}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := versionStore(t)
			versionWrite(t, root, "old.md", versionRecord("note@v1", "Old."))
			base := versionCheck(t, root)
			if base.Validation.HasErrors() {
				t.Fatal(base.Validation)
			}
			for name, data := range test.files {
				versionWrite(t, root, name, data)
			}
			// Unavailable sources alone do not trigger E503.
			if got, _ := CheckTransition(base, versionCheck(t, root), false); got.Status != StatusComplete {
				t.Fatalf("without removal: %#v", got)
			}
			if err := os.Remove(filepath.Join(root, "old.md")); err != nil {
				t.Fatal(err)
			}
			result, changes := CheckTransition(base, versionCheck(t, root), false)
			var got []string
			for _, finding := range result.Findings {
				got = append(got, finding.Code+" "+finding.Path)
			}
			if result.Status != test.status || !slices.Equal(got, test.findings) || len(changes) == 0 {
				t.Fatalf("got %s %v, changes %v, want %s %v", result.Status, got, changes, test.status, test.findings)
			}
		})
	}
}
