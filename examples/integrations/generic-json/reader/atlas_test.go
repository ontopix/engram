package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/checker"
)

const atlasDir = "../../../journal"

func snapshotFor(t *testing.T, dir string) *checker.Snapshot {
	t.Helper()
	s, err := load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Reproduce the review's first 80 matching lines and deduplication order
// on these ASCII paths and terms without invoking Git or initializing a clone.
func literal(s *checker.Snapshot, terms []string) []string {
	var paths []string
	count := 0
	for _, p := range slices.Sorted(maps.Keys(s.Records)) {
		hits := matchLines(strings.ToLower(string(s.Records[p].Bytes)), terms)
		if len(hits) > 0 {
			paths = append(paths, p)
		}
		count += len(hits)
		if count >= 80 {
			break
		}
	}
	return paths
}

func ranks(paths, days []string) []int {
	var positions []int
	for _, day := range days {
		positions = append(positions, 1+slices.Index(paths, "daily/2026/"+day+".md"))
	}
	return positions
}

func pathsOf(records []evidence) []string {
	var paths []string
	for _, r := range records {
		paths = append(paths, r.Path)
	}
	return paths
}

func TestAtlasEvaluation(t *testing.T) {
	var cases []struct {
		Question, Query, Reformulation, Answer, Reject, Context string
		Daily, Sources                                          []string
	}
	data, err := os.ReadFile("atlas.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &cases); err != nil || len(cases) != 10 {
		t.Fatalf("fixture: %v, %d cases", err, len(cases))
	}
	s := snapshotFor(t, atlasDir)
	inventory := string(s.Tree.Files["fixture-sources.txt"].Data)
	var baseline, all, top, totalBytes, hits, required int
	for _, tc := range cases {
		if tc.Question == "" || tc.Answer == "" || tc.Reject == "" || len(tc.Daily) == 0 || len(tc.Sources) != len(tc.Daily) || s.Records[tc.Context] == nil {
			t.Fatal("incomplete case", tc)
		}
		o, err := parse([]string{"-store", "atlas", "-dir", atlasDir, "-query", tc.Query, "-reformulation", tc.Reformulation}, &bytes.Buffer{})
		if err != nil {
			t.Fatal(err)
		}
		before := ranks(literal(s, o.terms), tc.Daily)
		if !slices.Contains(before, 0) {
			all++
			if slices.Max(before) <= 5 {
				baseline++
			}
		}
		out, err := read(s, o)
		if err != nil {
			t.Fatal(err)
		}
		if out.Coverage.RecordsScanned != 40 || out.Coverage.MapsScanned != 7 || !out.Coverage.ContextComplete ||
			out.Absence != "not_established" || out.Publication != "unverified" || out.Certainty != "recorded_only" || len(out.Evidence) > 5 {
			t.Fatal("unsafe or incomplete search", out.Coverage)
		}
		after := ranks(pathsOf(out.Evidence), tc.Daily)
		totalBytes += out.Coverage.Bytes
		for i, rank := range after {
			required++
			id := tc.Sources[i]
			if rank == 0 {
				t.Errorf("%s missing %s", tc.Question, tc.Daily[i])
				continue
			}
			e := out.Evidence[rank-1]
			if !strings.Contains(inventory, "\n"+id+" |") || !strings.Contains(e.Content, id) || e.Content != string(s.Records[e.Path].Bytes) || e.Metadata.Date != tc.Daily[i] {
				t.Errorf("unbacked evidence %s %s", id, e.Path)
				continue
			}
			hits++
		}
		if !slices.Contains(after, 0) {
			top++
		}
		t.Logf("%-18s literal %v reader %v raw bytes %d", tc.Query, before, after, out.Coverage.Bytes)
	}
	t.Logf("literal top five %d/10, displayed %d/10; reader top five %d/10, required paths with source IDs %d/%d, raw bytes %d", baseline, all, top, hits, required, totalBytes)
	if baseline != 7 || all != 9 || top != 10 || hits != required {
		t.Fail()
	}
}

func TestAtlasDiagnostics(t *testing.T) {
	out := invoke(t, atlasDir, "-diagnostics", "-atlas-sources")
	d := out.Diagnostics
	if d.Checked != 40 || d.Skipped != 0 || len(d.Issues) != 3 || d.Issues[0].Detail != "2026-10-18" ||
		d.Issues[1].Code != "review_late_evidence" || d.Issues[2].Detail != "2026-10-18" {
		t.Fatalf("%+v", d)
	}
	s := snapshotFor(t, atlasDir)
	var mentions int
	distinct := map[string]bool{}
	for _, r := range s.Records {
		if strings.HasPrefix(r.Path, "daily/") {
			for _, id := range atlasID.FindAll(r.Body, -1) {
				mentions++
				distinct[string(id)] = true
			}
		}
	}
	if mentions != 42 || len(distinct) != 39 {
		t.Fatal(mentions, len(distinct))
	}
}

func TestAtlasLanguage(t *testing.T) {
	args := []string{"-query", "registros únicos", "-reformulation", "rechazos"}
	miss := invoke(t, atlasDir, args...)
	if len(miss.Evidence) != 0 || miss.Absence != "not_established" {
		t.Fatal(miss.Coverage)
	}
	hit := invoke(t, atlasDir, append(args, "-term", "unique records", "-term", "rejection events")...)
	if slices.Contains(ranks(pathsOf(hit.Evidence), []string{"2026-10-06", "2026-10-09"}), 0) {
		t.Fatal(pathsOf(hit.Evidence))
	}
}

// The shipped journal is a final snapshot. Build a distinct, valid synthetic
// export for the past, from dated source rows and append blocks. Never just
// filter filenames: a later correction can sit inside an earlier daily record.
func TestAtlasHistorical(t *testing.T) {
	const cutoff = "2026-10-18"
	dir := synthetic(t)
	s := snapshotFor(t, atlasDir)
	for _, p := range []string{"daily/README.md", "daily/2026/README.md", ".engram/schemas/journal-entry@v1.md"} {
		put(t, dir, p, string(s.Tree.Files[p].Data))
	}
	var inventory strings.Builder
	for _, row := range strings.Split(string(s.Tree.Files["fixture-sources.txt"].Data), "\n\n") {
		if match := atlasRow.FindStringSubmatch(row); match != nil && match[2] <= cutoff {
			inventory.WriteString(row + "\n\n")
		}
	}
	put(t, dir, "fixture-sources.txt", inventory.String())
	for p, r := range s.Records {
		if !strings.HasPrefix(p, "daily/") || p > "daily/2026/"+cutoff+".md" {
			continue
		}
		var content strings.Builder
		for line := range strings.Lines(string(r.Bytes)) {
			if m := recorded.FindStringSubmatch(line); m != nil && m[1] > cutoff {
				break
			}
			content.WriteString(line)
		}
		put(t, dir, p, content.String())
	}
	out := invoke(t, dir, "-query", "timeout", "-reformulation", "timed out", "-diagnostics", "-atlas-sources")
	data, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Diagnostics.Issues) > 0 || !bytes.Contains(data, []byte("ATLAS-20261015-01")) ||
		!bytes.Contains(data, []byte("outcome were not established")) || bytes.Contains(data, []byte("ATLAS-20261020")) ||
		bytes.Contains(data, []byte("duplicate staging")) || bytes.Contains(data, []byte("2026-10-20")) {
		t.Fatal("future evidence or missing historical uncertainty", out.Diagnostics, pathsOf(out.Evidence))
	}
	later := invoke(t, atlasDir, "-path", "daily/2026/2026-10-15.md")
	if later.Digest == out.Digest || !strings.Contains(later.Evidence[0].Content, "Recorded 2026-10-20") {
		t.Fatal("missing retrospective qualification")
	}
}

func TestAtlasDeterminismAndLimits(t *testing.T) {
	args := []string{"-store", "atlas", "-dir", atlasDir, "-query", "sender-mapping", "-reformulation", "production", "-diagnostics", "-atlas-sources"}
	var a, b bytes.Buffer
	for _, buf := range []*bytes.Buffer{&a, &b} {
		if err := run(args, buf, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatal("identical inputs produced different evidence")
	}
	bounded := invoke(t, atlasDir, append(args, "-limit", "2")...)
	if !bounded.Coverage.Truncated || bounded.Coverage.Returned != 2 || bounded.Absence != "not_established" ||
		slices.Contains(pathsOf(bounded.Evidence), "daily/2026/2026-10-30.md") {
		t.Fatal(bounded.Coverage)
	}
}
