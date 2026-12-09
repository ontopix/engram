package checker

import (
	"os"
	"path"
	"path/filepath"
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
			declaration, err := parseRoutineDeclaration(routineDeclaration("sweep", cron, "# Instructions\n"), "sweep")
			if err != nil || declaration.State != "" {
				t.Fatalf("parseRoutineDeclaration(%q) = %#v, %v; want no state and no error", cron, declaration, err)
			}
			if declaration.Name != "sweep" || declaration.Cron != cron || declaration.Description != "Sweeps the store." || declaration.Document == nil {
				t.Fatalf("parseRoutineDeclaration(%q) = %#v", cron, declaration)
			}
		})
	}

	frontmatter := func(lines ...string) []byte {
		return []byte("---\n" + strings.Join(lines, "\n") + "\n---\n# Instructions\n")
	}
	const (
		format      = "engram: routine/v2"
		name        = "name: sweep"
		description = "description: Sweeps the store."
		cron        = `cron: "0 0 * * *"`
	)
	invalid := []struct {
		name string
		data []byte
		want string
	}{
		{"missing frontmatter", []byte("# Instructions\n"), "frontmatter"},
		{"unterminated frontmatter", []byte("---\n" + format + "\n# Instructions\n"), "frontmatter"},
		{"frontmatter is not a mapping", []byte("---\n- a\n---\n# Instructions\n"), ""},
		{"duplicated field", frontmatter(format, name, name, description, cron), "frontmatter"},

		{"missing format", frontmatter(name, description, cron), "engram must be"},
		{"wrong format type", frontmatter("engram: 1", name, description, cron), "engram must be"},
		{"unknown format version", frontmatter("engram: routine/v3", name, description, cron), "engram must be"},
		{"retired v1 marker", frontmatter("engram: routine/v1", name, description, cron), "routine/v1"},
		{"retired v1 declaration", []byte("---\nengram: routine/v1\ncron: \"0 0 * * *\"\n---\n# Instructions\n"), "routine/v1"},

		{"missing name", frontmatter(format, description, cron), "name must be"},
		{"wrong name type", frontmatter(format, "name: 7", description, cron), "name must be"},
		{"name differs from directory", frontmatter(format, "name: sweeper", description, cron), `"sweep"`},
		{"name differs in case", frontmatter(format, "name: Sweep", description, cron), "name must be"},
		{"name with surrounding space", frontmatter(format, `name: "sweep "`, description, cron), "name must be"},

		{"missing description", frontmatter(format, name, cron), "description"},
		{"wrong description type", frontmatter(format, name, "description: 7", cron), "description"},
		{"null description", frontmatter(format, name, "description:", cron), "description"},
		{"empty description", frontmatter(format, name, `description: ""`, cron), "description"},
		{"blank description", frontmatter(format, name, `description: "   "`, cron), "description"},
		{"description with leading space", frontmatter(format, name, `description: " Sweeps."`, cron), "description"},
		{"description with trailing space", frontmatter(format, name, `description: "Sweeps. "`, cron), "description"},
		{"description with line break", frontmatter(format, name, `description: "Sweeps\nthe store."`, cron), "description"},
		{"description with tab", frontmatter(format, name, `description: "Sweeps\tthe store."`, cron), "description"},
		{"description too long", frontmatter(format, name, "description: "+strings.Repeat("a", 201), cron), "description"},

		{"missing cron", frontmatter(format, name, description), "cron must be"},
		{"wrong cron type", frontmatter(format, name, description, "cron: 1"), "cron must be"},

		{"unknown field", frontmatter(format, name, description, cron, "timezone: UTC"), `"timezone"`},
		{"skill field license", frontmatter(format, name, description, cron, "license: MIT"), `"license"`},
		{"skill field compatibility", frontmatter(format, name, description, cron, "compatibility: any"), `"compatibility"`},
		{"skill field metadata", frontmatter(format, name, description, cron, "metadata: {owner: team}"), `"metadata"`},
		{"skill field allowed-tools", frontmatter(format, name, description, cron, "allowed-tools: Read"), `"allowed-tools"`},
		{"status field", frontmatter(format, name, description, cron, "enabled: true"), `"enabled"`},

		{"empty instructions", routineDeclaration("sweep", "0 0 * * *", " \t\n"), "body"},
		{"no instructions", routineDeclaration("sweep", "0 0 * * *", ""), "body"},
		{"double field space", routineDeclaration("sweep", "0  0 * * *", "# Instructions\n"), "cron must be"},
		{"both day fields constrained", routineDeclaration("sweep", "0 0 1 * 1", "# Instructions\n"), "cron must be"},
		{"number step", routineDeclaration("sweep", "0 0 1/2 * *", "# Instructions\n"), "cron must be"},
		{"zero step", routineDeclaration("sweep", "*/0 0 * * *", "# Instructions\n"), "cron must be"},
		{"step exceeds range", routineDeclaration("sweep", "0-5/7 0 * * *", "# Instructions\n"), "cron must be"},
		{"alias", routineDeclaration("sweep", "0 0 * * SUN", "# Instructions\n"), "cron must be"},
		{"out of range", routineDeclaration("sweep", "60 0 * * *", "# Instructions\n"), "cron must be"},
		{"bad range", routineDeclaration("sweep", "0 0 31-1 * *", "# Instructions\n"), "cron must be"},
	}
	for _, test := range invalid {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			declaration, err := parseRoutineDeclaration(test.data, "sweep")
			if err == nil {
				t.Fatal("invalid routine declaration accepted")
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %q, want it to mention %q", err, test.want)
			}
			if declaration.Name != "" || declaration.Description != "" || declaration.Cron != "" {
				t.Fatalf("invalid declaration reported fields: %#v", declaration)
			}
		})
	}

	// The longest admitted description is exactly 200 code points.
	longest := frontmatter(format, name, "description: "+strings.Repeat("é", 200), cron)
	if _, err := parseRoutineDeclaration(longest, "sweep"); err != nil {
		t.Fatalf("200 code point description rejected: %v", err)
	}
	// The same bytes are a different routine's declaration only by name.
	if _, err := parseRoutineDeclaration(routineDeclaration("sweep", "0 0 * * *", "# Instructions\n"), "other"); err == nil {
		t.Fatal("declaration accepted in a directory of another name")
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
			declaration, err := parseRoutineDeclaration(routineDeclarationWithState("sweep", `state: "`+name+`"`, "0 0 * * *"), "sweep")
			if err != nil || declaration.State != name {
				t.Fatalf("parseRoutineDeclaration = %q, %v; want %q and no error", declaration.State, err, name)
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
			declaration, err := parseRoutineDeclaration(routineDeclarationWithState("sweep", test.field, "0 0 * * *"), "sweep")
			if err == nil || declaration.State != "" {
				t.Fatalf("parseRoutineDeclaration = %q, %v; want no state and an error", declaration.State, err)
			}
		})
	}

	// A conforming name is still declared when the rest of the declaration is
	// invalid, so it takes part in the snapshot-wide comparison.
	for _, data := range [][]byte{
		routineDeclarationWithState("sweep", "state: daily-journal", "0 0 1 * 1"),
		routineDeclarationWithState("other", "state: daily-journal", "0 0 * * *"),
		[]byte("---\nengram: routine/v1\ncron: \"0 0 * * *\"\nstate: daily-journal\n---\n# Instructions\n"),
	} {
		declaration, err := parseRoutineDeclaration(data, "sweep")
		if err == nil || declaration.State != "daily-journal" {
			t.Fatalf("parseRoutineDeclaration = %q, %v; want the declared state and an error", declaration.State, err)
		}
	}
}

func TestRoutineStateIsUniqueInSnapshot(t *testing.T) {
	t.Parallel()
	const (
		root    = ".engram/routines/daily-journal/ROUTINE.md"
		journal = "journal/.engram/routines/daily-journal/ROUTINE.md"
		weekly  = "journal/.engram/routines/weekly-review/ROUTINE.md"
		broken  = "projects/.engram/routines/sweep/ROUTINE.md"
		plain   = "projects/.engram/routines/report/ROUTINE.md"
	)
	type declaration struct{ field, cron string }
	tests := []struct {
		name  string
		files map[string]declaration
		want  []string
	}{
		{
			name: "distinct names",
			files: map[string]declaration{
				root:   {"state: daily-journal", "0 0 * * *"},
				weekly: {"state: weekly-review", "0 0 * * 1"},
				plain:  {"", "0 0 * * *"},
			},
		},
		{
			name: "same directory name without state",
			files: map[string]declaration{
				root:    {"", "0 0 * * *"},
				journal: {"", "0 0 * * *"},
			},
		},
		{
			name: "same name in two directories",
			files: map[string]declaration{
				root:    {"state: daily-journal", "0 0 * * *"},
				journal: {"state: daily-journal", "0 0 * * *"},
				weekly:  {"state: weekly-review", "0 0 * * 1"},
			},
			want: []string{root, journal},
		},
		{
			name: "same name in one directory",
			files: map[string]declaration{
				journal: {"state: journal", "0 0 * * *"},
				weekly:  {"state: journal", "0 0 * * 1"},
			},
			want: []string{journal, weekly},
		},
		{
			name: "same name three times",
			files: map[string]declaration{
				root:    {"state: shared", "0 0 * * *"},
				journal: {"state: shared", "0 0 * * *"},
				plain:   {"state: shared", "0 0 * * *"},
			},
			want: []string{root, journal, plain},
		},
		{
			name: "otherwise invalid declaration still declares its name",
			files: map[string]declaration{
				broken: {"state: sweep", "0 0 1 * 1"},
				plain:  {"state: sweep", "0 0 * * *"},
			},
			want: []string{plain, broken},
		},
		{
			name: "invalid name declares nothing",
			files: map[string]declaration{
				broken: {"state: Sweep", "0 0 * * *"},
				plain:  {"state: sweep", "0 0 * * *"},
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
			for name, declared := range test.files {
				directory := path.Base(path.Dir(name))
				data := routineDeclaration(directory, declared.cron, "# Instructions\n")
				if declared.field != "" {
					data = routineDeclarationWithState(directory, declared.field, declared.cron)
				}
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
	const routinePath = "journal/.engram/routines/daily-journal/ROUTINE.md"
	analysis := &snapshotAnalysis{
		tree: &snapshot.Tree{Files: map[string]snapshot.File{
			routinePath: {
				Path: routinePath,
				Role: snapshot.RoleRoutine,
				Data: routineDeclaration("daily-journal", "0 0 * * *", " \n"),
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

// TestRoutineLayoutFindings covers the attribution of every layout violation
// through a real directory, including symbolic links, which core §2.4 reports
// as E103 at their own path once their name is valid.
func TestRoutineLayoutFindings(t *testing.T) {
	t.Parallel()
	const routines = ".engram/routines"
	sweep := string(routineDeclaration("sweep", "0 3 * * *", "# Sweep\n"))
	tests := []struct {
		name    string
		files   map[string]string
		links   []string
		listing string
		want    []string
		detail  map[string]string
	}{
		{
			name:    "directory form",
			files:   map[string]string{routines + "/sweep/ROUTINE.md": sweep},
			listing: routineListing("- sweep — `0 3 * * *` UTC — Sweeps the store."),
		},
		{
			// A retired declaration is ignored with an advisory. It is not a
			// routine, so the map must carry no routines region.
			name:   "retired single-file form",
			files:  map[string]string{routines + "/sweep.md": "---\nengram: routine/v1\ncron: \"0 3 * * *\"\n---\n# Sweep\n"},
			want:   []string{"W905 " + routines + "/sweep.md"},
			detail: map[string]string{"W905 " + routines + "/sweep.md": "ignored: move it to sweep/ROUTINE.md with engram: routine/v2, name: sweep, and a description"},
		},
		{
			name: "single-file form beside its directory",
			files: map[string]string{
				routines + "/sweep/ROUTINE.md": sweep,
				routines + "/sweep.md":         sweep,
			},
			listing: routineListing("- sweep — `0 3 * * *` UTC — Sweeps the store."),
			want:    []string{"W905 " + routines + "/sweep.md"},
		},
		{
			name:   "directory named as a retired declaration",
			files:  map[string]string{routines + "/sweep.md/ROUTINE.md": sweep},
			want:   []string{"E309 " + routines},
			detail: map[string]string{"E309 " + routines: `"sweep.md" is not a regular file`},
		},
		{
			name:   "regular file named as a routine directory",
			files:  map[string]string{routines + "/sweep": sweep},
			want:   []string{"E309 " + routines},
			detail: map[string]string{"E309 " + routines: `"sweep" is not a real directory`},
		},
		{
			// The detail names the entry that E309 is about, not the retired
			// declaration beside it.
			name: "invalid name beside a retired declaration",
			files: map[string]string{
				routines + "/notes.txt": "x\n",
				routines + "/sweep.md":  sweep,
			},
			want:   []string{"E309 " + routines, "W905 " + routines + "/sweep.md"},
			detail: map[string]string{"E309 " + routines: `"notes.txt" is not admitted`},
		},
		{
			name:   "directory whose name is not a slug",
			files:  map[string]string{routines + "/Sweep/ROUTINE.md": sweep},
			want:   []string{"E309 " + routines},
			detail: map[string]string{"E309 " + routines: `"Sweep"`},
		},
		{
			name:  "symbolic link entry",
			links: []string{routines + "/sweep"},
			want:  []string{"E103 " + routines + "/sweep"},
		},
		{
			name:  "symbolic link entry named as a retired declaration",
			links: []string{routines + "/sweep.md"},
			want:  []string{"E103 " + routines + "/sweep.md"},
		},
		{
			// The name rule is decided before the kind is inspected.
			name:   "symbolic link entry whose name is not admitted",
			links:  []string{routines + "/Sweep.md"},
			want:   []string{"E309 " + routines},
			detail: map[string]string{"E309 " + routines: `"Sweep.md" is not admitted`},
		},
		{
			// The detail names the entry that E309 is about, not the link
			// that E103 already reports.
			name: "symbolic link entry beside an invalid entry",
			files: map[string]string{
				routines + "/notes.txt": "x\n",
			},
			links:  []string{routines + "/linked"},
			want:   []string{"E309 " + routines, "E103 " + routines + "/linked"},
			detail: map[string]string{"E309 " + routines: `"notes.txt" is not admitted`},
		},
		{
			name:  "symbolic link declaration",
			links: []string{routines + "/sweep/ROUTINE.md"},
			want: []string{
				"E309 " + routines + "/sweep",
				"E103 " + routines + "/sweep/ROUTINE.md",
			},
			detail: map[string]string{"E309 " + routines + "/sweep": "ROUTINE.md"},
		},
		{
			// A link below a routine directory makes the routine not
			// listable, so its map must carry no routines region.
			name:    "symbolic link below a routine directory",
			files:   map[string]string{routines + "/sweep/ROUTINE.md": sweep},
			links:   []string{routines + "/sweep/scripts/link"},
			listing: routineListing("- sweep — `0 3 * * *` UTC — Sweeps the store."),
			want: []string{
				"E103 " + routines + "/sweep/scripts/link",
				"E406 README.md",
			},
		},
		{
			name:   "missing declaration",
			files:  map[string]string{routines + "/sweep/notes.md": "Notes.\n"},
			want:   []string{"E309 " + routines + "/sweep"},
			detail: map[string]string{"E309 " + routines + "/sweep": "ROUTINE.md"},
		},
		{
			name: "invalid entries below a routine directory",
			files: map[string]string{
				routines + "/sweep/ROUTINE.md":        sweep,
				routines + "/sweep/.hidden":           "x\n",
				routines + "/sweep/scripts/run.sh":    "#!/bin/sh\n",
				routines + "/sweep/data/Table.csv":    "a\n",
				routines + "/sweep/data/bad name.csv": "a\n",
			},
			links: []string{routines + "/sweep/scripts/link", routines + "/sweep/scripts/.link"},
			want: []string{
				"E309 " + routines + "/sweep",
				"E309 " + routines + "/sweep/data",
				"E309 " + routines + "/sweep/scripts",
				"E103 " + routines + "/sweep/scripts/link",
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			root := routineStore(t, test.listing)
			for name, data := range test.files {
				versionWrite(t, root, name, data)
			}
			for _, name := range test.links {
				link := filepath.Join(root, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("ROUTINE.md", link); err != nil {
					t.Skipf("symbolic links are unavailable: %v", err)
				}
			}
			checked := versionCheck(t, root)
			if got := routineFindings(checked); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("findings = %q, want %q", got, test.want)
			}
			for identity, want := range test.detail {
				found := false
				for _, finding := range checked.Validation.Findings {
					if finding.Code+" "+finding.Path == identity {
						found = strings.Contains(finding.Detail, want)
					}
				}
				if !found {
					t.Fatalf("detail of %s does not mention %q: %#v", identity, want, checked.Validation.Findings)
				}
			}
		})
	}
}

func TestRoutineMarkdownLinks(t *testing.T) {
	t.Parallel()
	const (
		routines    = ".engram/routines"
		declaration = routines + "/sweep/ROUTINE.md"
		support     = routines + "/sweep/references/scope.md"
		listing     = "- other — `0 4 * * *` UTC — Another routine.\n- sweep — `0 3 * * *` UTC — Sweeps the store."
	)
	// The fixed part of every case: two routines, the second one only to be
	// a forbidden destination.
	fixed := map[string]string{
		routines + "/other/ROUTINE.md":       string(routineDeclarationDescribed("other", "Another routine.", "0 4 * * *", "# Other\n")),
		routines + "/other/notes.md":         "Notes.\n",
		routines + "/sweep/scripts/run.sh":   "#!/bin/sh\n",
		routines + "/sweep/assets/empty.txt": "",
	}
	tests := []struct {
		name        string
		declaration string
		support     string
		opaque      map[string]string
		want        []string
	}{
		{
			name: "valid links",
			declaration: "See [[topics/why-files]] and [[topics/why-files|the reasons]].\n" +
				"Read [the scope](references/scope.md), [it again](./references/scope.md#part), run [the script](scripts/run.sh),\n" +
				"look in [the references](references/), in [scripts](scripts), at [this file](#top) and at [itself](ROUTINE.md).\n" +
				"The store has [a note](../../../topics/why-files.md), [a directory](../../../topics/) and [a map](../../../README.md).\n" +
				"Elsewhere: <https://example.com/x> and [mail](mailto:someone@example.com).\n",
			support: "Back to [the declaration](../ROUTINE.md), [a sibling](../scripts/run.sh), [a directory](../assets/)\n" +
				"and [[topics/derived-state]]. A record: [why](../../../../topics/why-files.md).\n",
		},
		{
			name:        "unresolved wikilink in the declaration",
			declaration: "See [[topics/missing]].\n",
			support:     "Scope.\n",
			want:        []string{"E401 " + declaration},
		},
		{
			name:        "unresolved wikilink in a support document",
			declaration: "Steps.\n",
			support:     "See [[topics/missing]].\n",
			want:        []string{"E401 " + support},
		},
		{
			name:        "a routine file is never a wikilink target",
			declaration: "See [[.engram/routines/sweep/references/scope]].\n",
			support:     "Scope.\n",
			want:        []string{"E403 " + declaration},
		},
		{
			name:        "wikilink to a map is not a record",
			declaration: "See [[topics/README]].\n",
			support:     "Scope.\n",
			want:        []string{"E401 " + declaration},
		},
		{
			name:        "invalid wikilink form",
			declaration: "See [[topics/why-files.md#part]] and [[../topics/why-files]].\n",
			support:     "See [[/topics/why-files]].\n",
			want:        []string{"E403 " + declaration, "E403 " + support},
		},
		{
			name:        "destination into another routine",
			declaration: "See [the other routine](../other/ROUTINE.md).\n",
			support:     "See [its notes](../../other/notes.md) and [its directory](../../other/).\n",
			want:        []string{"E403 " + declaration, "E403 " + support},
		},
		{
			name:        "destination into another configuration path",
			declaration: "See [the schema](../../schemas/note@v1.md) and [the routines](../).\n",
			support:     "See [the manifest](../../../root.yaml).\n",
			want:        []string{"E403 " + declaration, "E403 " + support},
		},
		{
			// Only a path below the routine directory is checked against
			// the routine tree; the directory itself is an `.engram` path.
			name:        "the routine directory itself is not a destination",
			declaration: "See [this routine](./) and [again](.).\n",
			support:     "See [the routine](../).\n",
			want:        []string{"E403 " + declaration, "E403 " + support},
		},
		{
			name:        "invalid destination form",
			declaration: "See [absolute](/topics/why-files.md) and [hidden](.hidden/x.md).\n",
			support:     "See [outside](../../../../../x.md).\n",
			want:        []string{"E403 " + declaration, "E403 " + support},
		},
		{
			name:        "missing destination in the routine directory",
			declaration: "See [nothing](references/missing.md).\n",
			support:     "See [nothing](missing.md) and [a file as a directory](../scripts/run.sh/).\n",
			want:        []string{"E404 " + declaration, "E404 " + support},
		},
		{
			name:        "missing destination in the store",
			declaration: "See [nothing](../../../topics/missing.md).\n",
			support:     "See [no directory](../../../../absent/).\n",
			want:        []string{"E404 " + declaration, "E404 " + support},
		},
		{
			name:        "one aggregated finding per code and document",
			declaration: "See [[topics/missing]], [[topics/also-missing]], [a](references/a.md) and [b](references/b.md).\n",
			support:     "Scope.\n",
			want:        []string{"E401 " + declaration, "E404 " + declaration},
		},
		{
			name:        "links in code are not links",
			declaration: "Write `[[topics/missing]]` literally.\n\n```\n[x](references/missing.md)\n```\n",
			support:     "    [[topics/missing]]\n",
		},
		{
			name:        "opaque support files are never read",
			declaration: "Steps.\n",
			support:     "Scope.\n",
			opaque: map[string]string{
				routines + "/sweep/scripts/links.txt":  "[[topics/missing]] [x](missing.md) [y](../../other/ROUTINE.md)\n",
				routines + "/sweep/scripts/crlf.sh":    "#!/bin/sh\r\necho [[topics/missing]]\r\n",
				routines + "/sweep/assets/data.bin":    "\xff\xfe\x00\x01 not UTF-8",
				routines + "/sweep/assets/no-newline":  "no final line feed",
				routines + "/sweep/assets/notes.MD":    "[[topics/missing]]\n",
				routines + "/sweep/assets/notes.md.in": "[[topics/missing]]\n",
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			root := routineStore(t, routineListing(strings.Split(listing, "\n")...))
			for name, data := range fixed {
				versionWrite(t, root, name, data)
			}
			versionWrite(t, root, declaration, string(routineDeclaration("sweep", "0 3 * * *", "# Sweep\n\n"+test.declaration)))
			versionWrite(t, root, support, test.support)
			for name, data := range test.opaque {
				versionWrite(t, root, name, data)
			}
			if got := routineFindings(versionCheck(t, root)); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("findings = %q, want %q", got, test.want)
			}
		})
	}
}

// TestRoutineMarkdownText checks that routine Markdown obeys the text
// encoding rules and that an undecodable file yields no dependent finding.
func TestRoutineMarkdownText(t *testing.T) {
	t.Parallel()
	const (
		routines    = ".engram/routines"
		declaration = routines + "/sweep/ROUTINE.md"
		support     = routines + "/sweep/references/scope.md"
		listing     = "- sweep — `0 3 * * *` UTC — Sweeps the store."
	)
	valid := string(routineDeclaration("sweep", "0 3 * * *", "# Sweep\n"))

	root := routineStore(t, routineListing(listing))
	versionWrite(t, root, declaration, valid)
	versionWrite(t, root, support, "See [[topics/missing]].\r\n")
	if got, want := routineFindings(versionCheck(t, root)), []string{"E108 " + support}; !reflect.DeepEqual(got, want) {
		t.Fatalf("CRLF support document findings = %q, want %q", got, want)
	}

	root = routineStore(t, routineListing(listing))
	versionWrite(t, root, declaration, valid)
	versionWrite(t, root, support, "\xef\xbb\xbfScope.\n")
	if got, want := routineFindings(versionCheck(t, root)), []string{"E108 " + support}; !reflect.DeepEqual(got, want) {
		t.Fatalf("byte-order-mark support document findings = %q, want %q", got, want)
	}

	// An undecodable declaration is E108 only. Whether its routine is
	// listable is then unknown, so neither a present nor an absent region is
	// reported.
	for _, region := range []string{routineListing(listing), ""} {
		root = routineStore(t, region)
		versionWrite(t, root, declaration, strings.TrimSuffix(valid, "\n"))
		checked := versionCheck(t, root)
		if got, want := routineFindings(checked), []string{"E108 " + declaration}; !reflect.DeepEqual(got, want) {
			t.Fatalf("declaration without final LF (region %q) findings = %q, want %q", region, got, want)
		}
		if listable, unlistable := checked.ListRoutines(); len(listable) != 0 || !reflect.DeepEqual(unlistable, []string{routines + "/sweep"}) {
			t.Fatalf("undecodable declaration listed: %#v, %q", listable, unlistable)
		}
	}

	// A declaration whose frontmatter cannot be read has no available body:
	// its links are not validated.
	root = routineStore(t, "")
	versionWrite(t, root, declaration, "# Sweep\n\nSee [[topics/missing]].\n")
	if got, want := routineFindings(versionCheck(t, root)), []string{"E309 " + declaration}; !reflect.DeepEqual(got, want) {
		t.Fatalf("frontmatter-less declaration findings = %q, want %q", got, want)
	}

	// A declaration with an invalid field still has a body, and its links
	// are validated.
	root = routineStore(t, "")
	versionWrite(t, root, declaration, string(routineDeclaration("sweep", "61 3 * * *", "# Sweep\n\nSee [[topics/missing]].\n")))
	if got, want := routineFindings(versionCheck(t, root)), []string{"E309 " + declaration, "E401 " + declaration}; !reflect.DeepEqual(got, want) {
		t.Fatalf("invalid declaration findings = %q, want %q", got, want)
	}
}

func TestRoutineListingRegion(t *testing.T) {
	t.Parallel()
	const (
		routines = ".engram/routines"
		alpha    = "- alpha — `30 6 * * 1` UTC — Reviews the week."
		sweep    = "- sweep — `0 3 * * *` UTC — Sweeps the store."
	)
	alphaFile := string(routineDeclarationDescribed("alpha", "Reviews the week.", "30 6 * * 1", "# Alpha\n"))
	sweepFile := string(routineDeclaration("sweep", "0 3 * * *", "# Sweep\n"))
	both := map[string]string{
		routines + "/alpha/ROUTINE.md": alphaFile,
		routines + "/sweep/ROUTINE.md": sweepFile,
	}
	tests := []struct {
		name   string
		files  map[string]string
		region string
		want   []string
		detail string
	}{
		{name: "no routine and no region"},
		{name: "correct region", files: both, region: routineListing(alpha, sweep)},
		{
			name:   "missing region",
			files:  both,
			want:   []string{"E406 README.md"},
			detail: "add the `<!-- engram:routines -->` and `<!-- /engram:routines -->` lines",
		},
		{
			name:   "unexpected region",
			region: routineListing(),
			want:   []string{"E406 README.md"},
			detail: "remove the `<!-- engram:routines -->` and `<!-- /engram:routines -->` lines",
		},
		{
			name:   "unexpected region with stale entries",
			region: routineListing(sweep),
			want:   []string{"E406 README.md"},
			detail: "remove",
		},
		{
			name:   "duplicated region",
			files:  both,
			region: routineListing(alpha, sweep) + "\n" + routineListing(alpha, sweep),
			want:   []string{"E406 README.md"},
			detail: "exactly one ordered region",
		},
		{
			name:   "duplicated region without routines",
			region: routineListing() + routineListing(),
			want:   []string{"E406 README.md"},
			detail: "exactly one ordered region",
		},
		{
			name:   "opening marker only",
			files:  both,
			region: "<!-- engram:routines -->\n" + alpha + "\n" + sweep + "\n",
			want:   []string{"E406 README.md"},
			detail: "exactly one ordered region",
		},
		{
			name:   "closing marker only without routines",
			region: "<!-- /engram:routines -->\n",
			want:   []string{"E406 README.md"},
			detail: "exactly one ordered region",
		},
		{
			name:   "markers in the wrong order",
			files:  both,
			region: "<!-- /engram:routines -->\n" + alpha + "\n" + sweep + "\n<!-- engram:routines -->\n",
			want:   []string{"E406 README.md"},
			detail: "exactly one ordered region",
		},
		{
			// The diagnostic carries the exact entry lines, so the region
			// can be corrected by hand where no formatter is available.
			name:   "missing region names the exact lines",
			files:  both,
			want:   []string{"E406 README.md"},
			detail: "; the exact entry lines between the markers are: [1] " + alpha + " [2] " + sweep,
		},
		{
			name:   "empty region",
			files:  both,
			region: routineListing(),
			want:   []string{"E406 README.md"},
			detail: "regenerate it from the routine declarations; the exact entry lines between the markers are: [1] " + alpha + " [2] " + sweep,
		},
		{
			name:   "stale entry",
			files:  both,
			region: routineListing(alpha, "- sweep — `0 4 * * *` UTC — Sweeps the store."),
			want:   []string{"E406 README.md"},
			detail: "regenerate",
		},
		{
			name:   "missing entry",
			files:  both,
			region: routineListing(sweep),
			want:   []string{"E406 README.md"},
		},
		{
			name:   "entries out of order",
			files:  both,
			region: routineListing(sweep, alpha),
			want:   []string{"E406 README.md"},
		},
		{
			name:   "blank line inside the region",
			files:  both,
			region: "<!-- engram:routines -->\n" + alpha + "\n\n" + sweep + "\n<!-- /engram:routines -->\n",
			want:   []string{"E406 README.md"},
		},
		{
			name:   "hyphen instead of the em-dash separator",
			files:  both,
			region: routineListing(strings.ReplaceAll(alpha, "—", "-"), sweep),
			want:   []string{"E406 README.md"},
		},
		{
			name:   "indented markers are not markers",
			files:  both,
			region: "  <!-- engram:routines -->\n" + alpha + "\n" + sweep + "\n  <!-- /engram:routines -->\n",
			want:   []string{"E406 README.md"},
			detail: "add the",
		},
		{
			name: "sorted by directory name bytes",
			files: map[string]string{
				routines + "/b/ROUTINE.md":   string(routineDeclarationDescribed("b", "Second letter.", "0 0 * * *", "# B\n")),
				routines + "/a-b/ROUTINE.md": string(routineDeclarationDescribed("a-b", "Hyphen sorts before digits and letters.", "0 0 * * *", "# AB\n")),
				routines + "/a1/ROUTINE.md":  string(routineDeclarationDescribed("a1", "Digit sorts before letters.", "0 0 * * *", "# A1\n")),
				routines + "/ab/ROUTINE.md":  string(routineDeclarationDescribed("ab", "Letters last.", "0 0 * * *", "# AB\n")),
				routines + "/10/ROUTINE.md":  string(routineDeclarationDescribed(`"10"`, "Ten sorts before two.", "0 0 * * *", "# 10\n")),
				routines + "/2/ROUTINE.md":   string(routineDeclarationDescribed(`"2"`, "Two.", "0 0 * * *", "# 2\n")),
			},
			region: routineListing(
				"- 10 — `0 0 * * *` UTC — Ten sorts before two.",
				"- 2 — `0 0 * * *` UTC — Two.",
				"- a-b — `0 0 * * *` UTC — Hyphen sorts before digits and letters.",
				"- a1 — `0 0 * * *` UTC — Digit sorts before letters.",
				"- ab — `0 0 * * *` UTC — Letters last.",
				"- b — `0 0 * * *` UTC — Second letter.",
			),
		},
		{
			name: "description is escaped as catalog text",
			files: map[string]string{
				routines + "/sweep/ROUTINE.md": string(routineDeclarationDescribed("sweep", `"Uses [[links]], *stars*, <tags> & a | pipe — and _more_."`, "*/15 0-23/2 * 1,2,3 *", "# Sweep\n")),
			},
			region: routineListing("- sweep — `*/15 0-23/2 * 1,2,3 *` UTC — Uses \\[\\[links\\]\\], \\*stars\\*, &lt;tags&gt; &amp; a | pipe — and \\_more\\_."),
		},
		{
			name: "description left unescaped",
			files: map[string]string{
				routines + "/sweep/ROUTINE.md": string(routineDeclarationDescribed("sweep", `"Uses *stars*."`, "0 3 * * *", "# Sweep\n")),
			},
			region: routineListing("- sweep — `0 3 * * *` UTC — Uses *stars*."),
			want:   []string{"E406 README.md"},
		},
		{
			name: "invalid declaration is not listed",
			files: map[string]string{
				routines + "/alpha/ROUTINE.md": alphaFile,
				routines + "/sweep/ROUTINE.md": string(routineDeclaration("sweep", "61 3 * * *", "# Sweep\n")),
			},
			region: routineListing(alpha),
			want:   []string{"E309 " + routines + "/sweep/ROUTINE.md"},
		},
		{
			name: "only an invalid declaration forbids the region",
			files: map[string]string{
				routines + "/sweep/ROUTINE.md": string(routineDeclaration("sweep", "61 3 * * *", "# Sweep\n")),
			},
			region: routineListing("- sweep — `61 3 * * *` UTC — Sweeps the store."),
			want:   []string{"E309 " + routines + "/sweep/ROUTINE.md", "E406 README.md"},
			detail: "remove",
		},
		{
			name: "routine with an invalid layout is not listed",
			files: map[string]string{
				routines + "/alpha/ROUTINE.md":     alphaFile,
				routines + "/sweep/ROUTINE.md":     sweepFile,
				routines + "/sweep/data/bad name":  "x\n",
				routines + "/sweep/data/valid.txt": "x\n",
			},
			region: routineListing(alpha),
			want:   []string{"E309 " + routines + "/sweep/data"},
		},
		{
			name: "routine without a declaration is not listed",
			files: map[string]string{
				routines + "/alpha/ROUTINE.md": alphaFile,
				routines + "/sweep/notes.md":   "Notes.\n",
			},
			region: routineListing(alpha),
			want:   []string{"E309 " + routines + "/sweep"},
		},
		{
			name: "declarations with a duplicated state name are not listed",
			files: map[string]string{
				routines + "/alpha/ROUTINE.md": string(routineDeclarationWithState("alpha", "state: shared", "0 0 * * *")),
				routines + "/sweep/ROUTINE.md": string(routineDeclarationWithState("sweep", "state: shared", "0 0 * * *")),
			},
			want: []string{"E309 " + routines + "/alpha/ROUTINE.md", "E309 " + routines + "/sweep/ROUTINE.md"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			root := routineStore(t, test.region)
			for name, data := range test.files {
				versionWrite(t, root, name, data)
			}
			checked := versionCheck(t, root)
			if got := routineFindings(checked); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("findings = %q, want %q", got, test.want)
			}
			if test.detail == "" {
				return
			}
			for _, finding := range checked.Validation.Findings {
				if finding.Code == "E406" && !strings.Contains(finding.Detail, test.detail) {
					t.Fatalf("E406 detail = %q, want it to mention %q", finding.Detail, test.detail)
				}
			}
		})
	}
}

// TestRoutineListingBelongsToItsDirectory checks that each README lists only
// the routines of its own directory, whatever its catalog mode.
func TestRoutineListingBelongsToItsDirectory(t *testing.T) {
	t.Parallel()
	root := routineStore(t, routineListing("- sweep — `0 3 * * *` UTC — Sweeps the store."))
	versionWrite(t, root, ".engram/routines/sweep/ROUTINE.md", string(routineDeclaration("sweep", "0 3 * * *", "# Sweep\n")))
	versionWrite(t, root, "topics/.engram/routines/digest/ROUTINE.md",
		string(routineDeclarationDescribed("digest", "Digests the topics.", "0 5 * * 0", "# Digest\n")))

	// topics/README.md has a generated catalog and no routines region yet.
	checked := versionCheck(t, root)
	if got, want := routineFindings(checked), []string{"E406 topics/README.md"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("findings = %q, want %q", got, want)
	}

	topics := filepath.Join(root, "topics", "README.md")
	data, err := os.ReadFile(topics)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, "\n## Routines\n\n"+routineListing("- digest — `0 5 * * 0` UTC — Digests the topics.")...)
	if err := os.WriteFile(topics, data, 0o644); err != nil {
		t.Fatal(err)
	}
	checked = versionCheck(t, root)
	if got := routineFindings(checked); len(got) != 0 {
		t.Fatalf("findings = %q, want none", got)
	}

	// The root lists only its own routine: the region of one directory in
	// the README of another is stale there.
	versionWrite(t, root, "README.md", routineReadme(routineListing(
		"- digest — `0 5 * * 0` UTC — Digests the topics.",
		"- sweep — `0 3 * * *` UTC — Sweeps the store.")))
	if got, want := routineFindings(versionCheck(t, root)), []string{"E406 README.md"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("findings = %q, want %q", got, want)
	}
}

// TestRetiredRoutineDeclarations checks that a retired declaration is
// ignored: it produces the advisory W905 and nothing else whatever its
// bytes, it is not a routine, and it is never a link target.
func TestRetiredRoutineDeclarations(t *testing.T) {
	t.Parallel()
	const (
		routines = ".engram/routines"
		retired  = routines + "/sweep.md"
		listing  = "- daily — `0 3 * * *` UTC — Sweeps the store."
	)
	v1 := "---\nengram: routine/v1\ncron: \"0 3 * * *\"\nstate: shared\n---\n# Sweep\n\nSee [[topics/missing]] and [gone](gone.md).\n"
	daily := string(routineDeclaration("daily", "0 3 * * *", "# Daily\n"))

	t.Run("alone", func(t *testing.T) {
		t.Parallel()
		root := routineStore(t, "")
		versionWrite(t, root, retired, v1)
		checked := versionCheck(t, root)
		if got, want := routineFindings(checked), []string{"W905 " + retired}; !reflect.DeepEqual(got, want) {
			t.Fatalf("findings = %q, want %q", got, want)
		}
		if checked.Validation.HasErrors() {
			t.Fatalf("a retired declaration made the snapshot non-conforming: %#v", checked.Validation)
		}
		if listable, unlistable := checked.ListRoutines(); len(listable)+len(unlistable) != 0 || len(checked.Routines) != 0 {
			t.Fatalf("routines = %#v, %q, %#v; a retired declaration is not a routine", listable, unlistable, checked.Routines)
		}
		if got, want := checked.ListRetiredRoutines(), []string{retired}; !reflect.DeepEqual(got, want) {
			t.Fatalf("retired = %q, want %q", got, want)
		}
		if file := checked.Tree.Files[retired]; file.Role != snapshot.RoleRetiredRoutine || string(file.Data) != v1 {
			t.Fatalf("tree file = %#v; a retired declaration stays a file of the logical tree", file)
		}
	})

	t.Run("region present without a listable routine", func(t *testing.T) {
		t.Parallel()
		root := routineStore(t, routineListing("- sweep — `0 3 * * *` UTC — Sweeps the store."))
		versionWrite(t, root, retired, v1)
		if got, want := routineFindings(versionCheck(t, root)), []string{"W905 " + retired, "E406 README.md"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("findings = %q, want %q", got, want)
		}
	})

	t.Run("beside routine directories", func(t *testing.T) {
		t.Parallel()
		root := routineStore(t, routineListing(listing))
		versionWrite(t, root, routines+"/daily/ROUTINE.md", daily)
		versionWrite(t, root, routines+"/daily.md", v1)
		versionWrite(t, root, retired, v1)
		checked := versionCheck(t, root)
		if got, want := routineFindings(checked), []string{"W905 " + routines + "/daily.md", "W905 " + retired}; !reflect.DeepEqual(got, want) {
			t.Fatalf("findings = %q, want %q", got, want)
		}
		if listable, unlistable := checked.ListRoutines(); len(listable) != 1 || listable[0].Path != routines+"/daily" || len(unlistable) != 0 {
			t.Fatalf("routines = %#v, %q", listable, unlistable)
		}
		if got, want := checked.ListRetiredRoutines(), []string{routines + "/daily.md", retired}; !reflect.DeepEqual(got, want) {
			t.Fatalf("retired = %q, want %q", got, want)
		}
	})

	// No byte of a retired declaration is decoded: text that would be E108
	// in routine Markdown, a frontmatter that would be E309, and links that
	// would be E401 or E404 produce nothing.
	for name, data := range map[string]string{
		"invalid UTF-8":       "\xff\xfe\x00",
		"CRLF":                "---\r\nengram: routine/v1\r\n---\r\n# Sweep\r\n",
		"byte-order mark":     "\xef\xbb\xbf" + v1,
		"no final line break": "# Sweep",
		"empty":               "",
		"version 2 text":      string(routineDeclaration("other", "61 3 * * *", "See [[topics/missing]].\n")),
		"unclosed front":      "---\nengram: [\n",
	} {
		t.Run("bytes are ignored: "+name, func(t *testing.T) {
			t.Parallel()
			root := routineStore(t, "")
			versionWrite(t, root, retired, data)
			if got, want := routineFindings(versionCheck(t, root)), []string{"W905 " + retired}; !reflect.DeepEqual(got, want) {
				t.Fatalf("findings = %q, want %q", got, want)
			}
		})
	}

	// The state name of a retired declaration is not a declared state: two
	// retired declarations, and a routine beside them, may repeat it.
	t.Run("state is not considered", func(t *testing.T) {
		t.Parallel()
		root := routineStore(t, routineListing(listing))
		versionWrite(t, root, routines+"/daily/ROUTINE.md", string(routineDeclarationWithState("daily", "state: shared", "0 3 * * *")))
		versionWrite(t, root, routines+"/first.md", v1)
		versionWrite(t, root, routines+"/second.md", v1)
		versionWrite(t, root, "topics/.engram/routines/third.md", v1)
		want := []string{"W905 " + routines + "/first.md", "W905 " + routines + "/second.md", "W905 topics/.engram/routines/third.md"}
		if got := routineFindings(versionCheck(t, root)); !reflect.DeepEqual(got, want) {
			t.Fatalf("findings = %q, want %q", got, want)
		}
	})

	// A retired declaration is configuration that nothing may link to: a
	// record cannot name a path inside `.engram`, and routine Markdown may
	// link only into its own routine directory.
	t.Run("never a link target", func(t *testing.T) {
		t.Parallel()
		root := routineStore(t, routineListing(listing))
		versionWrite(t, root, retired, v1)
		versionWrite(t, root, routines+"/daily/ROUTINE.md", string(routineDeclaration("daily", "0 3 * * *", "# Daily\n\nSee [the old one](../sweep.md).\n")))
		record := "topics/why-files.md"
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(record)))
		if err != nil {
			t.Fatal(err)
		}
		versionWrite(t, root, record, string(data)+"\nSee [the old routine](../.engram/routines/sweep.md) and [[sweep]].\n")
		want := []string{"E403 " + routines + "/daily/ROUTINE.md", "W905 " + retired, "E401 " + record, "E403 " + record}
		if got := routineFindings(versionCheck(t, root)); !reflect.DeepEqual(got, want) {
			t.Fatalf("findings = %q, want %q", got, want)
		}
	})

	var none *Snapshot
	if retired := none.ListRetiredRoutines(); retired == nil || len(retired) != 0 {
		t.Fatalf("nil snapshot retired = %#v; want an empty non-nil list", retired)
	}
}

func TestListRoutines(t *testing.T) {
	t.Parallel()
	root := routineStore(t, routineListing("- sweep — `0 3 * * *` UTC — Sweeps the store."))
	versionWrite(t, root, ".engram/routines/sweep/ROUTINE.md", string(routineDeclarationWithState("sweep", "state: sweep-cursor", "0 3 * * *")))
	versionWrite(t, root, ".engram/routines/broken/ROUTINE.md", string(routineDeclaration("broken", "61 3 * * *", "# Broken\n")))
	versionWrite(t, root, ".engram/routines/empty/notes.txt", "x\n")
	versionWrite(t, root, "topics/.engram/routines/digest/ROUTINE.md",
		string(routineDeclarationDescribed("digest", "Digests the topics.", "0 5 * * 0", "# Digest\n")))
	versionWrite(t, root, "topics/.engram/routines/digest/scripts/run.sh", "#!/bin/sh\n")

	checked := versionCheck(t, root)
	listable, unlistable := checked.ListRoutines()
	state := "sweep-cursor"
	wantListable := []RoutineDescription{
		{Path: ".engram/routines/sweep", Name: "sweep", Cron: "0 3 * * *", State: &state, Description: "Sweeps the store."},
		{Path: "topics/.engram/routines/digest", Name: "digest", Cron: "0 5 * * 0", Description: "Digests the topics."},
	}
	if !reflect.DeepEqual(listable, wantListable) {
		t.Fatalf("listable = %#v, want %#v", listable, wantListable)
	}
	if want := []string{".engram/routines/broken", ".engram/routines/empty"}; !reflect.DeepEqual(unlistable, want) {
		t.Fatalf("unlistable = %q, want %q", unlistable, want)
	}
	if len(checked.Routines) != 4 || checked.Routines[0].Path != ".engram/routines/broken" || checked.Routines[0].Listable ||
		checked.Routines[0].Declaration != ".engram/routines/broken/ROUTINE.md" || checked.Routines[3].Scope != "topics" || checked.Routines[2].Scope != "." {
		t.Fatalf("routines = %#v", checked.Routines)
	}

	var none *Snapshot
	if listable, unlistable := none.ListRoutines(); listable == nil || unlistable == nil || len(listable)+len(unlistable) != 0 {
		t.Fatalf("nil snapshot lists = %#v, %#v; want empty non-nil lists", listable, unlistable)
	}
}

func TestRoutineDirectoryOf(t *testing.T) {
	t.Parallel()
	for logicalPath, want := range map[string]string{
		".engram/routines/sweep/ROUTINE.md":                ".engram/routines/sweep",
		".engram/routines/sweep":                           ".engram/routines/sweep",
		"a/b/.engram/routines/sweep/references/x/scope.md": "a/b/.engram/routines/sweep",
		".engram/routines":                                 "",
		".engram/schemas/note@v1.md":                       "",
		"topics/why-files.md":                              "",
		"routines/sweep/ROUTINE.md":                        "",
	} {
		got, ok := routineDirectoryOf(logicalPath)
		if got != want || ok != (want != "") {
			t.Fatalf("routineDirectoryOf(%q) = %q, %t; want %q", logicalPath, got, ok, want)
		}
	}
}

// routineStore copies the minimal example and replaces its root map with one
// that has no catalog and the given routines region.
func routineStore(t *testing.T, region string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.CopyFS(root, os.DirFS(filepath.Join(repositoryRoot(t), "examples", "minimal"))); err != nil {
		t.Fatal(err)
	}
	versionWrite(t, root, "README.md", routineReadme(region))
	return root
}

func routineReadme(region string) string {
	return "---\ndescription: Routine test store.\ncatalog: none\n---\n# Store\n\n" + region
}

// routineListing wraps entry lines in the routines markers.
func routineListing(lines ...string) string {
	var result strings.Builder
	result.WriteString("<!-- engram:routines -->\n")
	for _, line := range lines {
		result.WriteString(line + "\n")
	}
	result.WriteString("<!-- /engram:routines -->\n")
	return result.String()
}

// routineFindings returns every finding of a checked snapshot as "CODE path".
func routineFindings(checked *Snapshot) []string {
	var result []string
	for _, finding := range checked.Validation.Findings {
		result = append(result, finding.Code+" "+finding.Path)
	}
	return result
}

// routineDeclaration returns a complete declaration for the routine directory
// named name.
func routineDeclaration(name, cron, body string) []byte {
	return routineDeclarationDescribed(name, "Sweeps the store.", cron, body)
}

// routineDeclarationDescribed takes the raw YAML of the name and description
// values.
func routineDeclarationDescribed(name, description, cron, body string) []byte {
	return []byte("---\nengram: routine/v2\nname: " + name + "\ndescription: " + description + "\ncron: \"" + cron + "\"\n---\n" + body)
}

// routineDeclarationWithState adds one raw frontmatter line, normally a
// `state` field, to an otherwise complete declaration.
func routineDeclarationWithState(name, field, cron string) []byte {
	return []byte("---\nengram: routine/v2\nname: " + name + "\ndescription: Sweeps the store.\ncron: \"" + cron + "\"\n" + field + "\n---\n# Instructions\n")
}
