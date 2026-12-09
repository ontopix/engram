package documentprofile

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestGenerateRoutineListingExactLayoutAndOrdering(t *testing.T) {
	t.Parallel()
	got, err := GenerateRoutineListing([]RoutineListingEntry{
		{Name: "weekly-review", Description: "Reviews the week.", Cron: "15 20 * * 1"},
		{Name: "b", Description: "Second letter.", Cron: "0 0 * * *"},
		{Name: "a1", Description: "Digit before letter.", Cron: "*/15 0-23/2 * 1,2,3 *"},
		{Name: "a-b", Description: "Hyphen before digit: [x] *y* _z_ `c` <t> & \\.", Cron: "0 0 1 * *"},
		{Name: "10", Description: "Ten before two.", Cron: "0 0 * * 0"},
		{Name: "2", Description: "Two.", Cron: "0 0 * * 0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "<!-- engram:routines -->\n" +
		"- 10 — `0 0 * * 0` UTC — Ten before two.\n" +
		"- 2 — `0 0 * * 0` UTC — Two.\n" +
		"- a-b — `0 0 1 * *` UTC — Hyphen before digit: \\[x\\] \\*y\\* \\_z\\_ \\`c\\` &lt;t&gt; &amp; \\\\.\n" +
		"- a1 — `*/15 0-23/2 * 1,2,3 *` UTC — Digit before letter.\n" +
		"- b — `0 0 * * *` UTC — Second letter.\n" +
		"- weekly-review — `15 20 * * 1` UTC — Reviews the week.\n" +
		"<!-- /engram:routines -->\n"
	if string(got) != want {
		t.Fatalf("listing =\n%s\nwant\n%s", got, want)
	}
	if strings.Count(string(got), " — ") != 12 {
		t.Fatal("separator is not space, em-dash, space")
	}
}

func TestGenerateRoutineListingWithoutEntriesHasNoMarkers(t *testing.T) {
	t.Parallel()
	for _, entries := range [][]RoutineListingEntry{nil, {}} {
		got, err := GenerateRoutineListing(entries)
		if err != nil || got != nil {
			t.Fatalf("GenerateRoutineListing(%#v) = %q, %v; want nil", entries, got, err)
		}
	}
}

func TestGenerateRoutineListingDoesNotReorderItsInput(t *testing.T) {
	t.Parallel()
	entries := []RoutineListingEntry{
		{Name: "b", Description: "B.", Cron: "0 0 * * *"},
		{Name: "a", Description: "A.", Cron: "0 0 * * *"},
	}
	if _, err := GenerateRoutineListing(entries); err != nil {
		t.Fatal(err)
	}
	if entries[0].Name != "b" || entries[1].Name != "a" {
		t.Fatalf("input was reordered: %#v", entries)
	}
}

func TestGenerateRoutineListingRejectsUnavailableInputs(t *testing.T) {
	t.Parallel()
	valid := RoutineListingEntry{Name: "sweep", Description: "Sweeps.", Cron: "0 0 * * *"}
	tests := []struct {
		name    string
		entries []RoutineListingEntry
	}{
		{"invalid name", []RoutineListingEntry{{Name: "Sweep", Description: "Sweeps.", Cron: "0 0 * * *"}}},
		{"empty name", []RoutineListingEntry{{Description: "Sweeps.", Cron: "0 0 * * *"}}},
		{"duplicated name", []RoutineListingEntry{valid, valid}},
		{"empty description", []RoutineListingEntry{{Name: "sweep", Cron: "0 0 * * *"}}},
		{"multi-line description", []RoutineListingEntry{{Name: "sweep", Description: "Sweeps\nall.", Cron: "0 0 * * *"}}},
		{"empty cron", []RoutineListingEntry{{Name: "sweep", Description: "Sweeps."}}},
		{"cron with a backtick", []RoutineListingEntry{{Name: "sweep", Description: "Sweeps.", Cron: "0 0 * * `"}}},
		{"cron with a line feed", []RoutineListingEntry{{Name: "sweep", Description: "Sweeps.", Cron: "0 0 * * *\n"}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got, err := GenerateRoutineListing(test.entries); err == nil {
				t.Fatalf("GenerateRoutineListing = %q, want an error", got)
			}
		})
	}
}

func TestDetectRoutineListingExactMarkersAndRegion(t *testing.T) {
	t.Parallel()
	body := []byte("# Map\n\n" +
		" <!-- engram:routines -->\n" + // indented: not a marker
		"<!-- engram:routines --> \n" + // trailing space: not a marker
		"text <!-- engram:routines -->\n" + // not a whole line
		"<!-- engram:catalog -->\n" + // another region's marker
		"<!-- /engram:catalog -->\n" +
		"<!-- engram:routines -->\n" +
		"- sweep — `0 0 * * *` UTC — Sweeps.\n" +
		"<!-- /engram:routines -->\n" +
		"tail\n")
	detection := DetectRoutineListing(body)
	if len(detection.Openings) != 1 || len(detection.Closings) != 1 || !detection.HasMarkers() {
		t.Fatalf("detection = %#v", detection)
	}
	region, ok := detection.Region()
	if !ok {
		t.Fatal("region not found")
	}
	want := "<!-- engram:routines -->\n- sweep — `0 0 * * *` UTC — Sweeps.\n<!-- /engram:routines -->\n"
	if got := string(body[region.Span.Start:region.Span.End]); got != want {
		t.Fatalf("region = %q, want %q", got, want)
	}
	if !detection.RegionMatches(body, []byte(want)) || detection.RegionMatches(body, []byte(strings.Replace(want, "Sweeps", "sweeps", 1))) {
		t.Fatal("RegionMatches is not byte-exact")
	}

	// The catalog markers of the same body are detected independently.
	if catalog, ok := DetectCatalog(body).Region(); !ok || string(body[catalog.Span.Start:catalog.Span.End]) != "<!-- engram:catalog -->\n<!-- /engram:catalog -->\n" {
		t.Fatal("catalog region was not detected beside the routines region")
	}

	// A closing marker without a final LF is not a whole line.
	if _, ok := DetectRoutineListing([]byte("<!-- engram:routines -->\n<!-- /engram:routines -->")).Region(); ok {
		t.Fatal("marker without LF was accepted")
	}
}

func TestDetectRoutineListingShapes(t *testing.T) {
	t.Parallel()
	const open, closing = RoutinesOpenMarker + "\n", RoutinesCloseMarker + "\n"
	tests := []struct {
		name    string
		body    string
		markers bool
		region  bool
	}{
		{"absent", "# Map\n", false, false},
		{"one region", open + closing, true, true},
		{"opening only", open, true, false},
		{"closing only", closing, true, false},
		{"wrong order", closing + open, true, false},
		{"duplicated region", open + closing + open + closing, true, false},
		{"duplicated opening", open + open + closing, true, false},
		{"duplicated closing", open + closing + closing, true, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			detection := DetectRoutineListing([]byte(test.body))
			_, region := detection.Region()
			if detection.HasMarkers() != test.markers || region != test.region {
				t.Fatalf("markers = %t, region = %t; want %t, %t", detection.HasMarkers(), region, test.markers, test.region)
			}
		})
	}
}

func TestReplaceRoutineListingPreservesOtherBytes(t *testing.T) {
	t.Parallel()
	prefix := "# Map\n\n<!-- engram:catalog -->\n- [a](a.md) — A.\n<!-- /engram:catalog -->\n\n## Routines\n\n"
	suffix := "\nTrailing prose with `<!-- engram:routines -->` inline.\n"
	body := []byte(prefix + "<!-- engram:routines -->\nstale\n<!-- /engram:routines -->\n" + suffix)
	generated := []byte("<!-- engram:routines -->\n- sweep — `0 0 * * *` UTC — Sweeps.\n<!-- /engram:routines -->\n")

	result, changed, err := ReplaceRoutineListing(body, generated)
	if err != nil || !changed {
		t.Fatalf("ReplaceRoutineListing = changed %t, %v", changed, err)
	}
	if want := prefix + string(generated) + suffix; string(result) != want {
		t.Fatalf("result =\n%s\nwant\n%s", result, want)
	}

	again, changed, err := ReplaceRoutineListing(result, generated)
	if err != nil || changed || !bytes.Equal(again, result) {
		t.Fatalf("idempotent replacement = changed %t, %v", changed, err)
	}
	again[0] = 'X'
	if result[0] == 'X' {
		t.Fatal("unchanged replacement aliases its input")
	}
}

func TestReplaceRoutineListingDoesNotRepairMarkerGrammar(t *testing.T) {
	t.Parallel()
	generated := []byte("<!-- engram:routines -->\n<!-- /engram:routines -->\n")
	for _, body := range []string{
		"# Map\n",
		"<!-- engram:routines -->\n",
		"<!-- /engram:routines -->\n<!-- engram:routines -->\n",
		"<!-- engram:routines -->\n<!-- /engram:routines -->\n<!-- engram:routines -->\n<!-- /engram:routines -->\n",
		// A catalog region is not a routines region.
		"<!-- engram:catalog -->\n<!-- /engram:catalog -->\n",
	} {
		result, changed, err := ReplaceRoutineListing([]byte(body), generated)
		if !errors.Is(err, ErrRoutinesMarkerShape) || changed || result != nil {
			t.Fatalf("ReplaceRoutineListing(%q) = %q, %t, %v; want the marker shape error", body, result, changed, err)
		}
	}
}
