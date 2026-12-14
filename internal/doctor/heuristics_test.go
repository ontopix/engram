package doctor

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/documentprofile"
	"github.com/ontopix/engram/internal/markdownprofile"
	"github.com/ontopix/engram/internal/yamlprofile"
)

func TestHeuristicsSeparateNavigationRoutineAndSelfFromEditorialLinks(t *testing.T) {
	root := healthyStore(t)
	write := func(name, data string) {
		t.Helper()
		full := filepath.Join(root, "topics", filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	write("why-files.md", "---\ntype: note@v1\ndescription: Pinned record.\npinned: true\n---\n# Why\n\n`[[topics/derived-state]]`\n")
	write("derived-state.md", "---\ntype: note@v1\ndescription: Derived record.\nrelated: ['[[topics/derived-state]]', '[[topics/related]]']\n---\n# Derived\n")
	write("related.md", "---\ntype: note@v1\ndescription: Related record.\n---\n# Related\n")
	write("cited.md", "---\ntype: note@v1\ndescription: Cited record.\n---\n# Cited\n")
	write("alone.md", "---\ntype: note@v1\ndescription: Alone.\n---\n# Alone\n\n[Back to top](#alone)\n")
	write(".engram/routines/sweep/ROUTINE.md", "---\nengram: routine/v2\nname: sweep\ndescription: Check topics.\ncron: \"0 3 * * *\"\n---\n# Sweep\n\nSee [[topics/why-files]].\n")
	write(".engram/routines/sweep/references/guide.md", "[Guide](../../../../derived-state.md#top)\n")
	write(".engram/routines/sweep/scripts/ignore.sh", "# [[topics/alone]]\n")
	records := []documentprofile.CatalogRecord{
		{Name: "why-files.md", Description: "Pinned record.", Pinned: true},
		{Name: "derived-state.md", Description: "Derived record."},
		{Name: "related.md", Description: "Related record."},
		{Name: "cited.md", Description: "Cited record."},
		{Name: "alone.md", Description: "Alone."},
	}
	for _, mode := range []documentprofile.CatalogMode{documentprofile.CatalogAll, documentprofile.CatalogDirs, documentprofile.CatalogNone} {
		t.Run(string(mode), func(t *testing.T) {
			catalog, err := documentprofile.GenerateCatalog(mode, nil, records)
			if err != nil {
				t.Fatal(err)
			}
			write("README.md", "---\ndescription: Standalone notes, one self-contained topic per record.\ncatalog: "+string(mode)+"\n---\n# Topics\n\nRead [the evidence][ref].\n\n"+
				string(catalog)+"\n<!-- engram:routines -->\n- sweep — `0 3 * * *` UTC — Check topics.\n<!-- /engram:routines -->\n\n[ref]: cited.md?q=1#heading\n")
			runTestGit(t, root, "add", "--all")
			runTestGit(t, root, "commit", "--no-verify", "-m", "Use catalog "+string(mode))
			result, err := Inspect(context.Background(), root, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if result.HasRequiredErrors() {
				t.Fatalf("unexpected required failures: %+v", result.Checks)
			}
			var paths []string
			for _, check := range result.Checks {
				if check.Name != "heuristic.orphan" {
					continue
				}
				name, message := *check.Path, *check.Detail
				paths = append(paths, name)
				if check.Class != Heuristic || check.Status != Warning || !strings.Contains(message, "editorial") ||
					strings.Contains(message, "generated catalog") != (mode == documentprofile.CatalogAll) ||
					strings.Contains(message, "Pinned") != (name == "topics/why-files.md") ||
					strings.Contains(message, "routine") != (name != "topics/alone.md") ||
					strings.Contains(message, "self-link") != (name != "topics/why-files.md") {
					t.Errorf("unexpected evidence for %q: %s", name, message)
				}
			}
			if want := []string{"topics/alone.md", "topics/derived-state.md", "topics/why-files.md"}; !reflect.DeepEqual(paths, want) {
				t.Fatalf("orphan paths = %v, want %v", paths, want)
			}
		})
	}
}

func TestHeuristicsMaskBothGeneratedRegionsWithoutMutatingTheMap(t *testing.T) {
	const source = "# Map\n\n[[before]]\n\n<!-- engram:routines -->\n[[generated]]\n<!-- /engram:routines -->\n\n" +
		"<!-- engram:catalog -->\n- [Generated](listed.md)\n<!-- /engram:catalog -->\n\n[Authored](after.md)\n"
	directoryMap := &checker.Map{Body: []byte(source), Markdown: markdownprofile.Parse([]byte(source))}
	links := make(inboundLinks)
	links.collect("README.md", mapProse(directoryMap), editorialLink)
	want := inboundLinks{"before.md": editorialLink, "after.md": editorialLink}
	if !reflect.DeepEqual(links, want) || !bytes.Equal(directoryMap.Body, []byte(source)) {
		t.Fatalf("links = %v, source = %q", links, directoryMap.Body)
	}
}

func TestHeuristicsRecognizeOnlyCorroboratedCalendarAddresses(t *testing.T) {
	for _, test := range []struct {
		stem, fields string
		want         bool
	}{
		{"2024-02-29", "date: 2024-02-29", true},
		{"2026-02-29", "date: 2026-02-29", false},
		{"2026-01-01", "date: 2026-01-02", false},
		{"2026-01-01", "description: Date-like title.", false},
		{"2026-w01", "period_start: 2025-12-29\nperiod_end: 2026-01-04", true},
		{"2025-w01", "period_start: 2025-12-29\nperiod_end: 2026-01-04", false},
		{"2024-02", "period_start: 2024-02-01\nperiod_end: 2024-02-29", true},
		{"2024-02", "period_start: 2024-02-01\nperiod_end: 2024-02-28", false},
		{"meeting", "date: 2026-01-01", false},
	} {
		doc, err := yamlprofile.Parse([]byte(test.fields + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		record := &checker.Record{Path: "history/" + test.stem + ".md", Frontmatter: doc.Root}
		if got := dateAddressed(record); got != test.want {
			t.Errorf("%s with %q: dateAddressed = %t", record.Path, test.fields, got)
		}
	}
	// The distributed journal includes daily, weekly and monthly records.
	// Even the latest review can be reached by date without inbound links.
	view, err := checker.CheckFS(filepath.Join(repositoryRoot(t), "examples", "journal"))
	if err != nil || view.Validation.HasErrors() || len(view.Records) == 0 {
		t.Fatalf("journal fixture unavailable: %v", err)
	}
	current := inspection{accepted: view}
	appendHeuristics(&current)
	for _, check := range current.result.Checks {
		if check.Name == "heuristic.orphan" {
			t.Errorf("spurious orphan in journal: %s", *check.Path)
		}
	}
}
