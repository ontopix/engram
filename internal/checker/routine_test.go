package checker

import (
	"reflect"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/snapshot"
)

func TestValidateRoutineDeclaration(t *testing.T) {
	t.Parallel()
	valid := []string{
		"17 2 * * *",
		"000 02 * 001 000",
		"*/15 0-23/2 * 1,2,3 1-5",
		"0 0 1 * *",
		"0 0 * * 0",
	}
	for _, cron := range valid {
		t.Run("valid_"+cron, func(t *testing.T) {
			t.Parallel()
			state, err := parseRoutineDeclaration(routineDeclaration(cron, "# Instructions\n"))
			if err != nil || state != "" {
				t.Fatalf("parseRoutineDeclaration(%q) = %q, %v; want no state and no error", cron, state, err)
			}
		})
	}

	invalid := []struct {
		name string
		data []byte
	}{
		{"missing frontmatter", []byte("# Instructions\n")},
		{"missing format", []byte("---\ncron: \"0 0 * * *\"\n---\n# Instructions\n")},
		{"wrong format type", []byte("---\nengram: 1\ncron: \"0 0 * * *\"\n---\n# Instructions\n")},
		{"unknown field", []byte("---\nengram: routine/v1\ncron: \"0 0 * * *\"\ntimezone: UTC\n---\n# Instructions\n")},
		{"wrong cron type", []byte("---\nengram: routine/v1\ncron: 1\n---\n# Instructions\n")},
		{"empty instructions", routineDeclaration("0 0 * * *", " \t\n")},
		{"double field space", routineDeclaration("0  0 * * *", "# Instructions\n")},
		{"both day fields constrained", routineDeclaration("0 0 1 * 1", "# Instructions\n")},
		{"number step", routineDeclaration("0 0 1/2 * *", "# Instructions\n")},
		{"zero step", routineDeclaration("*/0 0 * * *", "# Instructions\n")},
		{"step exceeds range", routineDeclaration("0-5/7 0 * * *", "# Instructions\n")},
		{"alias", routineDeclaration("0 0 * * SUN", "# Instructions\n")},
		{"out of range", routineDeclaration("60 0 * * *", "# Instructions\n")},
		{"bad range", routineDeclaration("0 0 31-1 * *", "# Instructions\n")},
	}
	for _, test := range invalid {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if _, err := parseRoutineDeclaration(test.data); err == nil {
				t.Fatal("invalid routine declaration accepted")
			}
		})
	}
}

func TestRoutineDeclarationState(t *testing.T) {
	t.Parallel()
	valid := []string{
		"a",
		"daily-journal",
		"inbox-2",
		"2026",
		strings.Repeat("a", 64),
	}
	for _, name := range valid {
		t.Run("valid_"+name, func(t *testing.T) {
			t.Parallel()
			// Quoted, so that a name made only of digits is still a YAML string.
			state, err := parseRoutineDeclaration(routineDeclarationWithState(`state: "`+name+`"`, "0 0 * * *"))
			if err != nil || state != name {
				t.Fatalf("parseRoutineDeclaration = %q, %v; want %q and no error", state, err, name)
			}
		})
	}

	invalid := []struct {
		name  string
		field string
	}{
		{"empty", `state: ""`},
		{"null", "state:"},
		{"number", "state: 7"},
		{"unquoted digits", "state: 2026"},
		{"boolean", "state: true"},
		{"sequence", "state: [daily-journal]"},
		{"mapping", "state: {name: daily-journal}"},
		{"uppercase", "state: Daily"},
		{"underscore", "state: daily_journal"},
		{"path", "state: journal/daily"},
		{"dot", "state: daily.journal"},
		{"extension", "state: daily-journal.json"},
		{"leading hyphen", `state: "-daily"`},
		{"trailing hyphen", "state: daily-"},
		{"doubled hyphen", "state: daily--journal"},
		{"surrounding space", `state: " daily"`},
		{"too long", "state: " + strings.Repeat("a", 65)},
		{"non-ASCII", "state: diário"},
	}
	for _, test := range invalid {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			state, err := parseRoutineDeclaration(routineDeclarationWithState(test.field, "0 0 * * *"))
			if err == nil || state != "" {
				t.Fatalf("parseRoutineDeclaration = %q, %v; want no state and an error", state, err)
			}
		})
	}

	// A conforming name is still declared when the rest of the declaration is
	// invalid, so it takes part in the snapshot-wide comparison.
	state, err := parseRoutineDeclaration(routineDeclarationWithState("state: daily-journal", "0 0 1 * 1"))
	if err == nil || state != "daily-journal" {
		t.Fatalf("parseRoutineDeclaration = %q, %v; want the declared state and an error", state, err)
	}
}

func TestRoutineStateIsUniqueInSnapshot(t *testing.T) {
	t.Parallel()
	const (
		root    = ".engram/routines/daily-journal.md"
		journal = "journal/.engram/routines/daily-journal.md"
		weekly  = "journal/.engram/routines/weekly-review.md"
		broken  = "projects/.engram/routines/sweep.md"
		plain   = "projects/.engram/routines/report.md"
	)
	declare := func(field, cron string) []byte { return routineDeclarationWithState(field, cron) }
	tests := []struct {
		name  string
		files map[string][]byte
		want  []string
	}{
		{
			name: "distinct names",
			files: map[string][]byte{
				root:   declare("state: daily-journal", "0 0 * * *"),
				weekly: declare("state: weekly-review", "0 0 * * 1"),
				plain:  routineDeclaration("0 0 * * *", "# Instructions\n"),
			},
		},
		{
			name: "same filename without state",
			files: map[string][]byte{
				root:    routineDeclaration("0 0 * * *", "# Instructions\n"),
				journal: routineDeclaration("0 0 * * *", "# Instructions\n"),
			},
		},
		{
			name: "same name in two directories",
			files: map[string][]byte{
				root:    declare("state: daily-journal", "0 0 * * *"),
				journal: declare("state: daily-journal", "0 0 * * *"),
				weekly:  declare("state: weekly-review", "0 0 * * 1"),
			},
			want: []string{root, journal},
		},
		{
			name: "same name in one directory",
			files: map[string][]byte{
				journal: declare("state: journal", "0 0 * * *"),
				weekly:  declare("state: journal", "0 0 * * 1"),
			},
			want: []string{journal, weekly},
		},
		{
			name: "same name three times",
			files: map[string][]byte{
				root:    declare("state: shared", "0 0 * * *"),
				journal: declare("state: shared", "0 0 * * *"),
				plain:   declare("state: shared", "0 0 * * *"),
			},
			want: []string{root, journal, plain},
		},
		{
			name: "otherwise invalid declaration still declares its name",
			files: map[string][]byte{
				broken: declare("state: sweep", "0 0 1 * 1"),
				plain:  declare("state: sweep", "0 0 * * *"),
			},
			want: []string{plain, broken},
		},
		{
			name: "invalid name declares nothing",
			files: map[string][]byte{
				broken: declare("state: Sweep", "0 0 * * *"),
				plain:  declare("state: sweep", "0 0 * * *"),
			},
			want: []string{broken},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			analysis := &snapshotAnalysis{
				tree:      &snapshot.Tree{Files: make(map[string]snapshot.File)},
				findings:  make(findingSet),
				validText: make(map[string]bool),
			}
			for name, data := range test.files {
				analysis.tree.Files[name] = snapshot.File{Path: name, Role: snapshot.RoleRoutine, Data: data}
				analysis.validText[name] = true
			}
			analysis.parseDocuments()
			analysis.checkRoutineStates()

			var got []string
			for _, finding := range analysis.findings.sorted() {
				if finding.Code != "E309" {
					t.Fatalf("unexpected finding %#v", finding)
				}
				got = append(got, finding.Path)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("E309 paths = %q, want %q", got, test.want)
			}
		})
	}
}

func TestRoutineRoleUsesE309(t *testing.T) {
	t.Parallel()
	const routinePath = "journal/.engram/routines/daily-journal.md"
	analysis := &snapshotAnalysis{
		tree: &snapshot.Tree{Files: map[string]snapshot.File{
			routinePath: {
				Path: routinePath,
				Role: snapshot.RoleRoutine,
				Data: routineDeclaration("0 0 * * *", " \n"),
			},
		}},
		findings:  make(findingSet),
		validText: map[string]bool{routinePath: true},
	}
	analysis.parseDocuments()
	findings := analysis.findings.sorted()
	if len(findings) != 1 || findings[0].Code != "E309" || findings[0].Path != routinePath {
		t.Fatalf("findings = %#v, want E309 at %q", findings, routinePath)
	}
}

func routineDeclaration(cron, body string) []byte {
	return []byte("---\nengram: routine/v1\ncron: \"" + cron + "\"\n---\n" + body)
}

// routineDeclarationWithState adds one raw frontmatter line, normally a
// `state` field, to an otherwise complete declaration.
func routineDeclarationWithState(field, cron string) []byte {
	return []byte("---\nengram: routine/v1\ncron: \"" + cron + "\"\n" + field + "\n---\n# Instructions\n")
}
