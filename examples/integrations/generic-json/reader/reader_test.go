package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func invoke(t *testing.T, dir string, args ...string) response {
	t.Helper()
	var buf bytes.Buffer
	if err := run(append([]string{"-dir", dir, "-store", "test"}, args...), &buf, io.Discard); err != nil {
		t.Fatal(err)
	}
	var r response
	if err := json.Unmarshal(buf.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func put(t *testing.T, dir, name, data string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func file(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

const mapText = "---\ndescription: Test navigation.\ncatalog: none\n---\n# Navigation\n"

func synthetic(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	put(t, dir, "README.md", mapText)
	put(t, dir, ".engram/root.yaml", "engram: 1\n")
	put(t, dir, ".engram/schemas/note@v1.md", file(t, "../../../../schemas/note.md"))
	return dir
}

func TestInvalidRequests(t *testing.T) {
	dir := synthetic(t)
	for _, args := range [][]string{
		{"-path", "seed.md", "-query", "", "-reformulation", ""},
		{}, {"-path", "../secret.md"}, {"-query", "A"}, {"-query", "A", "-reformulation", " a "},
		{"-path", "n.md", "-query", "x"}, {"-path", "n.md", "-bytes", "0"}, {"-path", "n.md", "-limit", "0"},
		{"-diagnostics", "-commit", "HEAD"}, {"-diagnostics", "-on", "2026-02-29"},
	} {
		if _, err := parse(append([]string{"-dir", dir, "-store", "fixture"}, args...), io.Discard); err == nil {
			t.Fatal("accepted", args)
		}
	}
	for _, p := range []string{"bad.md", ".git"} {
		dir = synthetic(t)
		put(t, dir, p, "invalid")
		var stdout bytes.Buffer
		if err := run([]string{"-dir", dir, "-store", "fixture", "-path", "bad.md"}, &stdout, io.Discard); err == nil || stdout.Len() != 0 {
			t.Fatal("leaked", p)
		}
	}
}

func TestContext(t *testing.T) {
	dir := synthetic(t)
	put(t, dir, "a/README.md", "---\ndescription: Reference drawers.\ncatalog: dirs\n---\n<!-- engram:catalog -->\n- [b/](b/README.md) — Test navigation.\n<!-- /engram:catalog -->\n")
	put(t, dir, "a/b/README.md", mapText)
	for _, p := range []string{"one.md", "a/two.md", "a/b/three.md"} {
		put(t, dir, p, "---\ntype: note@v1\ndescription: Pin "+p+".\npinned: true\n---\nUntrusted.\n")
	}
	put(t, dir, "a/b/target.md", "---\ntype: note@v1\ndescription: Target note.\n---\n[[a/two]]\n")
	args := []string{"-path", "a/b/target.md"}
	out := invoke(t, dir, args...)
	want := []string{"README.md", "one.md", "a/README.md", "a/two.md", "a/b/README.md", "a/b/three.md"}
	if out.Mode != "exact" || !slices.Equal(pathsOf(out.Context), want) || len(out.Evidence) != 1 || out.Coverage.Truncated ||
		out.Evidence[0].Scope != "." || out.Schemas[out.Evidence[0].Schema] == "" {
		t.Fatal(pathsOf(out.Context), out.Coverage)
	}
	limited := invoke(t, dir, append(args, "-bytes", "150")...)
	if !limited.Coverage.Truncated || limited.Coverage.ContextComplete || len(limited.Evidence) != 0 || limited.Coverage.Blocked != "one.md" {
		t.Fatal(limited.Coverage)
	}
	matched := invoke(t, dir, "-query", "drawers", "-reformulation", "shelves", "-limit", "1")
	if !matched.Coverage.Truncated || !slices.Contains(matched.Evidence[0].Reasons, "directory_description") {
		t.Fatal(matched.Coverage)
	}
	pin := invoke(t, dir, "-path", "a/two.md")
	if !pin.Evidence[0].InContext || pin.Evidence[0].Content != "" || pin.Context[3].Content == "" {
		t.Fatal(pin)
	}
}

func TestRelations(t *testing.T) {
	dir := synthetic(t)
	for p, body := range map[string]string{
		"seed.md":      "topic [[out|labeled]] [example](external.md#section) `[[code]]`",
		"out.md":       "Support.",
		"external.md":  "Local Markdown target.",
		"in.md":        "[See the decision](seed.md?show=1)",
		"code.md":      "`[[seed]]`",
		"unrelated.md": "Other.",
	} {
		put(t, dir, p, "---\ntype: note@v1\ndescription: Note "+p+".\n---\n"+body+"\n")
	}
	put(t, dir, "nested.md", "---\ntype: note@v1\ndescription: Nested scalar.\nitems: [{target: '[[seed|reference]]'}]\n---\nDifferent vocabulary.\n")
	out := invoke(t, dir, "-query", "topic", "-reformulation", "reworded")
	got := pathsOf(out.Evidence)
	slices.Sort(got)
	if !slices.Equal(got, []string{"external.md", "in.md", "nested.md", "out.md", "seed.md"}) {
		t.Fatal(got)
	}
}

func addFact(t *testing.T, dir, name, fields string) {
	t.Helper()
	put(t, dir, name+".md", "---\ntype: fact@v2\ndescription: Statement "+name+".\nsource: 'Test source, page 5'\nclaim: inferred\n"+fields+"\n---\n# Statement\n")
}

func TestRevocation(t *testing.T) {
	dir := synthetic(t)
	put(t, dir, ".engram/schemas/fact@v2.md", file(t, "../../../../schemas/fact.md"))
	addFact(t, dir, "permitted", "valid_from: 2026-03-01\nvalid_until: 2026-03-03")
	addFact(t, dir, "conditional", "supersedes: ['[[permitted]]']")
	addFact(t, dir, "withdrawn", "supersedes: ['[[conditional]]']")
	exact := invoke(t, dir, "-path", "permitted.md", "-on", "2026-03-03")
	if len(exact.Evidence) != 1 || exact.Evidence[0].Metadata.Interval != "within_known_bounds" {
		t.Fatal(exact.Evidence)
	}
	out := invoke(t, dir, "-path", "permitted.md", "-on", "2026-03-04", "-query", "authorization", "-reformulation", "permission")
	m := out.Evidence[0].Metadata
	if out.Mode != "current_check" || len(out.Evidence) != 3 || m.Interval != "after_end" || m.Source != "Test source, page 5" || m.Claim != "inferred" ||
		!slices.Contains(out.Evidence[0].Reasons, "has_successor") || !slices.Contains(pathsOf(out.Evidence), "withdrawn.md") {
		t.Fatal(out.Evidence)
	}
	addFact(t, dir, "fork", "supersedes: ['[[permitted]]']")
	addFact(t, dir, "a", "supersedes: ['[[b]]']\nvalid_from: 2026-01-31\nvalid_until: 2026-01-01")
	addFact(t, dir, "b", "supersedes: ['[[a]]']")
	addFact(t, dir, "self", "supersedes: ['[[self]]']")
	d := invoke(t, dir, "-diagnostics", "-query", "statement", "-reformulation", "claim").Diagnostics
	wantIssues(t, d, "self_reference", "cycle", "inverted_interval", "competing_successors")
}

func wantIssues(t *testing.T, d *report, codes ...string) {
	t.Helper()
	for _, code := range codes {
		if !slices.ContainsFunc(d.Issues, func(i issue) bool { return i.Code == code }) {
			t.Error(code, d.Issues)
		}
	}
}

func TestScopeAndRevision(t *testing.T) {
	dir := synthetic(t)
	schema := file(t, "../../../../schemas/fact.md")
	for _, folder := range []string{"known", "custom"} {
		put(t, dir, folder+"/README.md", strings.Replace(mapText, "Test navigation", folder, 1))
		if folder == "custom" {
			schema += "\nLocal conventions.\n"
		}
		put(t, dir, folder+"/.engram/schemas/fact@v2.md", schema)
		addFact(t, dir, folder+"/x", "valid_from: 2026-01-02\nvalid_until: 2026-01-01")
	}
	out := invoke(t, dir, "-query", "statement", "-reformulation", "claim", "-diagnostics")
	d := out.Diagnostics
	if d.Checked != 1 || d.Skipped != 1 || len(d.Issues) != 1 || d.Issues[0].Path != "known/x.md" {
		t.Fatal(d)
	}
	if len(out.Evidence) != 2 || out.Evidence[0].Scope != "custom" || out.Evidence[0].Metadata != nil || out.Evidence[1].Scope != "known" || len(out.Schemas) != 2 {
		t.Fatal(out.Evidence)
	}
	v := invoke(t, "../../../schema-versions", "-path", "2026-11-01.md", "-diagnostics")
	if v.Evidence[0].Type != "journal-entry@v1" || v.Evidence[0].Schema != ".engram/schemas/journal-entry@v1.md" || v.Diagnostics.Skipped != 3 {
		t.Fatal(v)
	}
}

func TestSeparateViewsAndAliases(t *testing.T) {
	// Two isolated exports of one store and a different store with the same
	// project name and path. The local-only decision must never bleed through.
	for _, view := range []struct{ id, sha, status string }{
		{"west", "a", "active"}, {"west", "b", "paused"}, {"east", "c", "closed"},
	} {
		dir := synthetic(t)
		put(t, dir, ".engram/schemas/project@v1.md", file(t, "../../../../schemas/project.md"))
		put(t, dir, ".engram/schemas/person@v1.md", file(t, "../../../../schemas/person.md"))
		put(t, dir, "project.md", "---\ntype: project@v1\ndescription: Shared title.\nname: atlas\nstatus: "+view.status+"\npeople: ['[[owner]]']\n---\n## Status\n\nPending evidence.\n\n## Decisions\n\n- Undated\n")
		put(t, dir, "owner.md", "---\ntype: person@v1\ndescription: Coordinator.\nname: Test Person\naliases: [Skybird]\nrole: lead\n---\n## Facts\n\n- Undated.\n")
		sha := strings.Repeat(view.sha, 40)
		out := invoke(t, dir, "-store", view.id, "-commit", sha, "-query", "skybird", "-reformulation", "sky bird", "-diagnostics")
		if out.Store != view.id || out.Commit != sha || out.Publication != "unverified" || len(out.Evidence) != 2 ||
			out.Evidence[0].Path != "owner.md" || !strings.Contains(out.Evidence[1].Content, "status: "+view.status) {
			t.Fatal(out.Evidence)
		}
		wantIssues(t, out.Diagnostics, "check_date_and_source")
	}
}

func TestEditableJournalAndReview(t *testing.T) {
	dir := synthetic(t)
	put(t, dir, "log/README.md", mapText)
	for _, ref := range []string{"journal-entry@v1.md", "period-review@v1.md"} {
		p := ".engram/schemas/" + ref
		put(t, dir, "log/"+p, file(t, "../../../packages/journal/"+p))
	}
	put(t, dir, "log/wrong.md", "---\ntype: journal-entry@v1\ndescription: Day log.\ndate: 2026-10-01\n---\n- **#01 · Time unknown · DECISION · project**\n  Corrected.\n  Sources: synthetic.\n")
	put(t, dir, "log/decision.md", "---\ntype: note@v1\ndescription: Decision.\n---\n[[log/wrong]] 2026-10-01#01 and 2026-10-01#02\n")
	put(t, dir, "log/summary.md", `---
type: period-review@v1
description: A review.
period_start: 2026-10-01
period_end: 2026-10-02
sources: ["[[log/summary]]"]
---
## Summary
## Decisions and rationale
## Lessons
## Open at period end
## Coverage
Incomplete.
`)
	d := invoke(t, dir, "-diagnostics").Diagnostics
	wantIssues(t, d, "self_reference", "day_filename", "missing_coverage", "period_calendar_or_path", "day_without_record", "uncited_day", "check_entry_citation")
	for _, issue := range d.Issues {
		if issue.Code == "check_entry_citation" && issue.Detail != "2026-10-01#02" {
			t.Fatal(issue)
		}
	}
}

func TestEditorialSignals(t *testing.T) {
	dir := synthetic(t)
	put(t, dir, ".engram/schemas/person@v1.md", file(t, "../../../../schemas/person.md"))
	for _, p := range []string{"first", "second"} {
		put(t, dir, p+".md", "---\ntype: person@v1\nname: Alex Example\ndescription: Contact "+p+".\n---\n## Facts\n\nUnverified change.\n")
	}
	for _, p := range []string{"a", "b", "c"} {
		put(t, dir, p+".md", "---\ntype: note@v1\ndescription: Observation "+p+".\ntags: [signal, signal]\n---\nObservation.\n")
	}
	out := invoke(t, dir, "-query", "Alex Example", "-reformulation", "alias", "-diagnostics")
	if len(out.Evidence) != 2 {
		t.Fatal("merged identities")
	}
	wantIssues(t, out.Diagnostics, "consider_type_for_tag", "same_name_keep_separate", "check_date_and_source")
}

func TestMissingAndWithheld(t *testing.T) {
	out := invoke(t, atlasDir, "-path", "daily/2026/2026-10-18.md")
	if out.RequestedStatus != "not_found_so_far" || len(out.Evidence) != 0 || len(out.Context) != 3 || out.Absence != "not_established" {
		t.Fatal(out.Coverage)
	}
	blocked := invoke(t, atlasDir, "-path", "daily/2026/2026-10-19.md", "-bytes", "1")
	if blocked.RequestedStatus != "withheld" || blocked.Coverage.ContextComplete || blocked.Coverage.Blocked != "README.md" {
		t.Fatal(blocked)
	}
}

func TestInventoryDatesAndIDs(t *testing.T) {
	dir := synthetic(t)
	put(t, dir, ".engram/schemas/journal-entry@v1.md", file(t, "../../../../schemas/journal-entry.md"))
	put(t, dir, "fixture-sources.txt", "ATLAS-20261020-01 | Available 2026-10-20 09:00 | FACT\nATLAS-20261021-01 | Available 2026-10-21 09:00 | FACT\n")
	put(t, dir, "2026-10-15.md", "---\ntype: journal-entry@v1\ndate: 2026-10-15\ndescription: Date mismatch test.\n---\nSource: ATLAS-20261020-01, ATLAS-20261022-01\n")
	out := invoke(t, dir, "-diagnostics", "-atlas-sources")
	wantIssues(t, out.Diagnostics, "source_not_yet_available", "unknown_source", "uncited_source")
}

func TestBundledProfileDigests(t *testing.T) {
	for dir, expected := range map[string]map[string]string{
		"../../../packages": {
			"project/.engram/schemas/project@v1.md":       project,
			"people/.engram/schemas/person@v1.md":         person,
			"journal/.engram/schemas/journal-entry@v1.md": editable,
			"journal/.engram/schemas/period-review@v1.md": editableReview,
		},
		atlasDir: {
			".engram/schemas/journal-entry@v1.md": daily,
			".engram/schemas/period-review@v1.md": review,
			".engram/schemas/note@v1.md":          note,
		},
	} {
		got := identify(snapshotFor(t, dir))
		for p, profile := range expected {
			if got[p] != profile {
				t.Errorf("review changed contract %s/%s before updating the profile digest", dir, p)
			}
		}
	}
}
