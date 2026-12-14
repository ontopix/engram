package draft

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/documentprofile"
)

const (
	routineSweepLine  = "- sweep — `0 3 * * *` UTC — Sweeps the topics.\n"
	routineDigestLine = "- digest — `30 6 * * 1` UTC — Digests the week.\n"
	routineOpen       = documentprofile.RoutinesOpenMarker + "\n"
	routineClose      = documentprofile.RoutinesCloseMarker + "\n"
)

func TestFmtRegeneratesRoutineListing(t *testing.T) {
	store := routineStore(t)
	name := filepath.Join(store, "topics", "README.md")
	conforming := readFile(t, name)
	if !bytes.Contains(conforming, []byte(routineOpen+routineDigestLine+routineSweepLine+routineClose)) {
		t.Fatalf("fixture README is not conforming:\n%s", conforming)
	}

	// An empty region, a stale entry, and a hand-edited region are all
	// replaced by the exact regeneration, and nothing else changes.
	for _, stale := range []string{
		routineOpen + routineClose,
		routineOpen + routineSweepLine + routineClose,
		routineOpen + routineSweepLine + routineDigestLine + routineClose,
		routineOpen + "- digest — `30 6 * * 1` UTC — An older description.\n" + routineSweepLine + routineClose,
		routineOpen + "\nfree text\n\n" + routineClose,
	} {
		writeFile(t, name, bytes.Replace(conforming, []byte(routineOpen+routineDigestLine+routineSweepLine+routineClose), []byte(stale), 1), 0o644)

		check, err := Fmt(context.Background(), store, FmtOptions{Check: true})
		if err != nil {
			t.Fatal(err)
		}
		if !check.Changed || !reflect.DeepEqual(check.Paths, []string{"topics/README.md"}) {
			t.Fatalf("check result for %q = %#v", stale, check)
		}
		result, err := Fmt(context.Background(), store, FmtOptions{Paths: []string{"topics"}})
		if err != nil {
			t.Fatal(err)
		}
		if !result.Changed || !reflect.DeepEqual(result.Paths, []string{"topics/README.md"}) {
			t.Fatalf("result for %q = %#v", stale, result)
		}
		if got := readFile(t, name); !bytes.Equal(got, conforming) {
			t.Fatalf("fmt did not restore the exact README for %q:\n%s", stale, got)
		}
	}

	unchanged, err := Fmt(context.Background(), store, FmtOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if unchanged.Changed || len(unchanged.Paths) != 0 {
		t.Fatalf("unchanged result = %#v", unchanged)
	}
	assertConforming(t, store)
}

func TestFmtRegeneratesCatalogAndRoutineListingTogether(t *testing.T) {
	store := routineStore(t)
	name := filepath.Join(store, "topics", "README.md")
	conforming := readFile(t, name)
	stale := bytes.Replace(conforming,
		[]byte("- [why-files](why-files.md) — Why this store is plain markdown files instead of a database.\n"), nil, 1)
	stale = bytes.Replace(stale, []byte(routineDigestLine), nil, 1)
	writeFile(t, name, stale, 0o644)

	result, err := Fmt(context.Background(), store, FmtOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Paths, []string{"topics/README.md"}) {
		t.Fatalf("result = %#v", result)
	}
	if got := readFile(t, name); !bytes.Equal(got, conforming) {
		t.Fatalf("fmt did not regenerate both regions:\n%s", got)
	}
}

func TestFmtRoutineListingFollowsDeclarations(t *testing.T) {
	store := routineStore(t)
	name := filepath.Join(store, "topics", "README.md")

	// A changed declaration changes its line; a declaration that becomes
	// invalid leaves the listing.
	writeRoutine(t, store, "topics/.engram/routines/sweep/ROUTINE.md",
		"---\nengram: routine/v2\nname: sweep\ndescription: \"Sweeps *every* topic.\"\ncron: \"15 4 * * *\"\nstate: sweep\n---\n# Sweep\n")
	writeRoutine(t, store, "topics/.engram/routines/digest/ROUTINE.md",
		"---\nengram: routine/v2\nname: digest\ndescription: Digests the week.\ncron: \"61 6 * * 1\"\n---\n# Digest\n")
	if _, err := Fmt(context.Background(), store, FmtOptions{}); err != nil {
		t.Fatal(err)
	}
	want := routineOpen + "- sweep — `15 4 * * *` UTC — Sweeps \\*every\\* topic.\n" + routineClose
	if got := readFile(t, name); !bytes.Contains(got, []byte(want)) || bytes.Contains(got, []byte("digest —")) {
		t.Fatalf("listing does not follow the declarations:\n%s", got)
	}
	checked, err := checker.CheckFS(store)
	if err != nil {
		t.Fatal(err)
	}
	if hasFinding(checked, "E406", "topics/README.md") || !hasFinding(checked, "E309", "topics/.engram/routines/digest/ROUTINE.md") {
		t.Fatalf("findings = %#v", checked.Validation.Findings)
	}
}

func TestFmtNeverRepairsRoutineMarkers(t *testing.T) {
	region := routineOpen + routineDigestLine + routineSweepLine + routineClose
	tests := []struct {
		name    string
		replace string
		routine bool
		want    string
	}{
		{"missing region", "", true, "add one"},
		{"opening marker only", routineOpen, true, "add one"},
		{"duplicated region", region + region, true, "add one"},
		{"markers out of order", routineClose + routineOpen, true, "add one"},
		{"region without routines", region, false, "remove the"},
		{"lone marker without routines", routineClose, false, "remove the"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := routineStore(t)
			name := filepath.Join(store, "topics", "README.md")
			writeFile(t, name, bytes.Replace(readFile(t, name), []byte(region), []byte(test.replace), 1), 0o644)
			if !test.routine {
				if err := os.RemoveAll(filepath.Join(store, "topics", ".engram")); err != nil {
					t.Fatal(err)
				}
			}
			before := snapshotDraftFiles(t, store)
			_, err := Fmt(context.Background(), store, FmtOptions{})
			if KindOf(err) != ErrorConflict || !errors.Is(err, documentprofile.ErrRoutinesMarkerShape) {
				t.Fatalf("error = %v, kind %q; want a routines marker conflict", err, KindOf(err))
			}
			if !strings.Contains(err.Error(), test.want) || !strings.Contains(err.Error(), documentprofile.RoutinesOpenMarker) {
				t.Fatalf("error %q does not say what to change (%q)", err, test.want)
			}
			assertDraftFiles(t, store, before)

			// Another README is still formatted when it is selected alone.
			if _, err := Fmt(context.Background(), store, FmtOptions{Paths: []string{"."}}); err != nil {
				t.Fatalf("fmt of an unaffected README: %v", err)
			}
		})
	}
}

func TestFmtLeavesReadmeWithoutRoutinesUntouched(t *testing.T) {
	store := minimalStore(t)
	before := snapshotDraftFiles(t, store)
	result, err := Fmt(context.Background(), store, FmtOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Changed {
		t.Fatalf("result = %#v", result)
	}
	assertDraftFiles(t, store, before)
}

func TestFmtRefusesUndecodableRoutineDeclaration(t *testing.T) {
	store := routineStore(t)
	writeRoutine(t, store, "topics/.engram/routines/sweep/ROUTINE.md",
		"---\r\nengram: routine/v2\r\n---\r\n# Sweep\r\n")
	before := snapshotDraftFiles(t, store)
	_, err := Fmt(context.Background(), store, FmtOptions{})
	var typedError *Error
	if KindOf(err) != ErrorRepository || !errors.As(err, &typedError) || typedError.Path != "topics/.engram/routines/sweep/ROUTINE.md" {
		t.Fatalf("error = %v, kind %q", err, KindOf(err))
	}
	assertDraftFiles(t, store, before)
}

func TestFmtDetectsConcurrentRoutineChange(t *testing.T) {
	store := routineStore(t)
	name := filepath.Join(store, "topics", "README.md")
	writeFile(t, name, bytes.Replace(readFile(t, name), []byte(routineDigestLine), nil, 1), 0o644)

	for _, change := range []struct {
		name  string
		apply func(t *testing.T)
	}{
		{"declaration edited", func(t *testing.T) {
			writeRoutine(t, store, "topics/.engram/routines/sweep/ROUTINE.md",
				"---\nengram: routine/v2\nname: sweep\ndescription: Changed meanwhile.\ncron: \"0 3 * * *\"\n---\n# Sweep\n")
		}},
		{"routine added", func(t *testing.T) {
			writeRoutine(t, store, "topics/.engram/routines/extra/ROUTINE.md",
				"---\nengram: routine/v2\nname: extra\ndescription: Added meanwhile.\ncron: \"0 3 * * *\"\n---\n# Extra\n")
		}},
		{"support entry added", func(t *testing.T) {
			writeRoutine(t, store, "topics/.engram/routines/sweep/scripts/late.sh", "#!/bin/sh\n")
		}},
	} {
		plan, _, err := PlanFmt(context.Background(), store, FmtOptions{})
		if err != nil {
			t.Fatalf("%s: plan: %v", change.name, err)
		}
		change.apply(t)
		before := snapshotDraftFiles(t, store)
		if err := plan.Publish(context.Background()); KindOf(err) != ErrorConcurrency {
			t.Fatalf("%s: publish error = %v, kind %q", change.name, err, KindOf(err))
		}
		assertDraftFiles(t, store, before)
	}
}

func TestMoveRewritesInboundLinksInRoutineMarkdown(t *testing.T) {
	store := routineStore(t)
	if err := os.Mkdir(filepath.Join(store, "archive"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(store, "archive", "README.md"), []byte("---\ndescription: \"Archived records.\"\n---\n# archive\n\n<!-- engram:catalog -->\n<!-- /engram:catalog -->\n"), 0o644)
	if _, err := Fmt(context.Background(), store, FmtOptions{}); err != nil {
		t.Fatal(err)
	}

	declarationPath := "topics/.engram/routines/sweep/ROUTINE.md"
	supportPath := "topics/.engram/routines/sweep/references/scope.md"
	opaquePath := "topics/.engram/routines/sweep/scripts/run.sh"
	declaration := "---\nengram: routine/v2\nname: sweep\ndescription: Sweeps the topics.\ncron: \"0 3 * * *\"\n---\n# Sweep\n\n" +
		"Start from [[topics/why-files]] and [[topics/why-files|the reasons]], or [the file](../../../why-files.md#top \"Title\").\n" +
		"Keep [[topics/derived-state]], [the scope](references/scope.md) and `[[topics/why-files]]` as they are.\n"
	support := "# Scope\n\nSee [[topics/why-files|Why]] and [the record](../../../../why-files.md) and [ref][why].\n" +
		"Back to [the declaration](../ROUTINE.md).\n\n[why]: <../../../../why-files.md?q=1> 'Reference'\n"
	opaque := "#!/bin/sh\n# [[topics/why-files]] ../../../why-files.md\n"
	writeRoutine(t, store, declarationPath, declaration)
	writeRoutine(t, store, supportPath, support)
	writeRoutine(t, store, opaquePath, opaque)
	if err := os.Chmod(filepath.Join(store, filepath.FromSlash(opaquePath)), 0o755); err != nil {
		t.Fatal(err)
	}
	assertConforming(t, store)

	dry, err := Move(context.Background(), store, "topics/why-files.md", "archive/renamed.md", MoveOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	wantPaths := []string{"topics/.engram/routines/sweep/ROUTINE.md", "topics/.engram/routines/sweep/references/scope.md"}
	if !reflect.DeepEqual(dry.Paths, wantPaths) || !reflect.DeepEqual(dry.RoutinePaths, wantPaths) {
		t.Fatalf("dry-run result = %#v, want routine paths %#v", dry, wantPaths)
	}
	if got := string(readFile(t, filepath.Join(store, filepath.FromSlash(declarationPath)))); got != declaration {
		t.Fatal("dry-run changed the declaration")
	}

	result, err := Move(context.Background(), store, "topics/why-files.md", "archive/renamed.md", MoveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Paths, wantPaths) || !reflect.DeepEqual(result.RoutinePaths, wantPaths) {
		t.Fatalf("result = %#v, want routine paths %#v", result, wantPaths)
	}
	wantDeclaration := "---\nengram: routine/v2\nname: sweep\ndescription: Sweeps the topics.\ncron: \"0 3 * * *\"\n---\n# Sweep\n\n" +
		"Start from [[archive/renamed]] and [[archive/renamed|the reasons]], or [the file](../../../../archive/renamed.md#top \"Title\").\n" +
		"Keep [[topics/derived-state]], [the scope](references/scope.md) and `[[topics/why-files]]` as they are.\n"
	if got := string(readFile(t, filepath.Join(store, filepath.FromSlash(declarationPath)))); got != wantDeclaration {
		t.Fatalf("declaration =\n%s\nwant\n%s", got, wantDeclaration)
	}
	wantSupport := "# Scope\n\nSee [[archive/renamed|Why]] and [the record](../../../../../archive/renamed.md) and [ref][why].\n" +
		"Back to [the declaration](../ROUTINE.md).\n\n[why]: <../../../../../archive/renamed.md?q=1> 'Reference'\n"
	if got := string(readFile(t, filepath.Join(store, filepath.FromSlash(supportPath)))); got != wantSupport {
		t.Fatalf("support document =\n%s\nwant\n%s", got, wantSupport)
	}
	// An opaque support file is never read or rewritten, and keeps its mode.
	if got := string(readFile(t, filepath.Join(store, filepath.FromSlash(opaquePath)))); got != opaque {
		t.Fatalf("opaque support file was rewritten:\n%s", got)
	}
	info, err := os.Stat(filepath.Join(store, filepath.FromSlash(opaquePath)))
	if err != nil {
		t.Fatal(err)
	}
	if !equivalentPermissions(info.Mode(), 0o755) {
		t.Fatalf("opaque support file mode = %o, want 755", info.Mode().Perm())
	}
	assertConforming(t, store)
}

func TestMoveLeavesUnrelatedRoutineMarkdownUntouched(t *testing.T) {
	store := routineStore(t)
	before := snapshotDraftFiles(t, store)
	result, err := Move(context.Background(), store, "topics/why-files.md", "topics/renamed.md", MoveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.RoutinePaths) != 0 {
		t.Fatalf("spurious routine warnings: %v", result.RoutinePaths)
	}
	for _, name := range result.Paths {
		if strings.Contains(name, ".engram/routines") {
			t.Fatalf("unrelated routine file reported: %#v", result.Paths)
		}
	}
	after := snapshotDraftFiles(t, store)
	for name, data := range before {
		if strings.Contains(name, ".engram/routines") && !bytes.Equal(after[name], data) {
			t.Fatalf("routine file %s changed", name)
		}
	}
	assertConforming(t, store)
}

func TestMoveDetectsConcurrentRoutineMarkdown(t *testing.T) {
	store := routineStore(t)
	plan, _, err := PlanMove(context.Background(), store, "topics/why-files.md", "topics/renamed.md", MoveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// A support document that appears after the scan may hold an inbound
	// link the plan never saw.
	writeRoutine(t, store, "topics/.engram/routines/sweep/references/late.md", "See [[topics/why-files]].\n")
	before := snapshotDraftFiles(t, store)
	if err := plan.Publish(context.Background()); KindOf(err) != ErrorConcurrency {
		t.Fatalf("publish error = %v, kind %q", err, KindOf(err))
	}
	assertDraftFiles(t, store, before)
}

// A retired single-file declaration is ignored by `fmt`: it is never listed,
// never read, and never requires or admits a routines region by itself.
func TestFmtIgnoresRetiredRoutineDeclarations(t *testing.T) {
	store := routineStore(t)
	name := filepath.Join(store, "topics", "README.md")
	conforming := readFile(t, name)
	// One beside the routine directory of the same slug, one that is not
	// text at all, and one in a directory that declares no routine.
	retired := map[string]string{
		"topics/.engram/routines/sweep.md":  "---\nengram: routine/v1\ncron: \"0 3 * * *\"\n---\n# Sweep\n",
		"topics/.engram/routines/legacy.md": "\xff\xfe not text\r\n",
		".engram/routines/old.md":           "---\r\nengram: routine/v1\r\n---\r\n# Old\r\n",
	}
	for logicalPath, data := range retired {
		writeRoutine(t, store, logicalPath, data)
	}
	assertOnlyRetiredAdvisories(t, store, len(retired))

	writeFile(t, name, bytes.Replace(conforming, []byte(routineDigestLine), nil, 1), 0o644)
	result, err := Fmt(context.Background(), store, FmtOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Changed || !reflect.DeepEqual(result.Paths, []string{"topics/README.md"}) {
		t.Fatalf("result = %#v", result)
	}
	if got := readFile(t, name); !bytes.Equal(got, conforming) {
		t.Fatalf("fmt did not restore the exact README:\n%s", got)
	}
	for logicalPath, data := range retired {
		if got := string(readFile(t, filepath.Join(store, filepath.FromSlash(logicalPath)))); got != data {
			t.Fatalf("retired declaration %s was rewritten", logicalPath)
		}
	}
	assertOnlyRetiredAdvisories(t, store, len(retired))

	// A region in the map of a directory that holds only retired
	// declarations is still a region without a listable routine.
	root := filepath.Join(store, "README.md")
	writeFile(t, root, append(readFile(t, root), []byte("\n"+routineOpen+routineClose)...), 0o644)
	_, err = Fmt(context.Background(), store, FmtOptions{})
	if KindOf(err) != ErrorConflict || !errors.Is(err, documentprofile.ErrRoutinesMarkerShape) || !strings.Contains(err.Error(), "remove the") {
		t.Fatalf("error = %v, kind %q; want a routines marker conflict", err, KindOf(err))
	}
}

// A retired single-file declaration is not a link source: `mv` leaves the
// links it happens to contain as they are.
func TestMoveNeverRewritesRetiredRoutineDeclaration(t *testing.T) {
	store := routineStore(t)
	const retired = "topics/.engram/routines/old-sweep.md"
	data := "---\nengram: routine/v1\ncron: \"0 3 * * *\"\n---\n# Sweep\n\nRead [[topics/why-files]] and [the file](../../why-files.md).\n"
	writeRoutine(t, store, retired, data)
	assertOnlyRetiredAdvisories(t, store, 1)

	result, err := Move(context.Background(), store, "topics/why-files.md", "topics/renamed.md", MoveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range result.Paths {
		if strings.Contains(name, ".engram/routines") {
			t.Fatalf("retired declaration reported as rewritten: %#v", result.Paths)
		}
	}
	if got := string(readFile(t, filepath.Join(store, filepath.FromSlash(retired)))); got != data {
		t.Fatalf("retired declaration was rewritten:\n%s", got)
	}
	// Its stale links are not findings either: the file is never decoded.
	assertOnlyRetiredAdvisories(t, store, 1)
}

// assertOnlyRetiredAdvisories requires the store to conform and to produce
// exactly count findings, each the advisory for a retired declaration.
func assertOnlyRetiredAdvisories(t *testing.T, store string, count int) {
	t.Helper()
	checked, err := checker.CheckFS(store)
	if err != nil {
		t.Fatal(err)
	}
	if len(checked.Validation.Findings) != count {
		t.Fatalf("findings = %#v, want %d retired-declaration advisories", checked.Validation.Findings, count)
	}
	for _, finding := range checked.Validation.Findings {
		if finding.Code != "W905" {
			t.Fatalf("findings = %#v, want only retired-declaration advisories", checked.Validation.Findings)
		}
	}
}

// routineStore is the minimal example with two routines declared for
// `topics/` and the conforming listing in its README.
func routineStore(t *testing.T) string {
	t.Helper()
	store := minimalStore(t)
	writeRoutine(t, store, "topics/.engram/routines/sweep/ROUTINE.md",
		"---\nengram: routine/v2\nname: sweep\ndescription: Sweeps the topics.\ncron: \"0 3 * * *\"\n---\n# Sweep\n\nRead [the scope](references/scope.md).\n")
	writeRoutine(t, store, "topics/.engram/routines/sweep/references/scope.md", "# Scope\n\nEvery topic.\n")
	writeRoutine(t, store, "topics/.engram/routines/sweep/scripts/run.sh", "#!/bin/sh\n")
	writeRoutine(t, store, "topics/.engram/routines/digest/ROUTINE.md",
		"---\nengram: routine/v2\nname: digest\ndescription: Digests the week.\ncron: \"30 6 * * 1\"\n---\n# Digest\n")
	name := filepath.Join(store, "topics", "README.md")
	writeFile(t, name, append(readFile(t, name), []byte("\n## Routines\n\n"+routineOpen+routineDigestLine+routineSweepLine+routineClose)...), 0o644)
	assertConforming(t, store)
	return store
}

func writeRoutine(t *testing.T, store, logicalPath, data string) {
	t.Helper()
	name := filepath.Join(store, filepath.FromSlash(logicalPath))
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, name, []byte(data), 0o644)
}

func assertConforming(t *testing.T, store string) {
	t.Helper()
	checked, err := checker.CheckFS(store)
	if err != nil {
		t.Fatal(err)
	}
	if len(checked.Validation.Findings) != 0 {
		t.Fatalf("store is not conforming: %#v", checked.Validation.Findings)
	}
}
