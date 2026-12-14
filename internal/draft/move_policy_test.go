package draft

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/checker"
)

func TestMoveRejectsIndependentFamiliesAndMissingExactRevision(t *testing.T) {
	editable := readFile(t, filepath.Join(repositoryRoot(t), "examples", "packages", "journal", ".engram", "schemas", "journal-entry@v1.md"))
	protected := readFile(t, filepath.Join(repositoryRoot(t), "schemas", "journal-entry.md"))
	v2 := bytes.ReplaceAll(bytes.Replace(editable, []byte("version: 1"), []byte("version: 2"), 1), []byte("journal-entry@v1"), []byte("journal-entry@v2"))
	for _, test := range []struct {
		name, revision string
		source, schema []byte
		want           []string
	}{
		{"policy changes", "v1", editable, protected, []string{"explicit migration", "editable", "append-only", "archive/.engram/schemas/journal-entry@v1.md"}},
		{"protected source", "v1", protected, editable, []string{"E502", "explicit migration", "append-only", "editable"}},
		{"identical sibling", "v1", editable, editable, []string{"explicit migration", "archive/.engram/schemas/journal-entry@v1.md"}},
		{"only another revision", "v2", editable, v2, []string{"E310"}},
		{"missing family", "", editable, nil, []string{"E203"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := moveStore(t)
			installMoveSchema(t, store, "topics", "journal-entry@v1", test.source)
			if test.schema != nil {
				installMoveSchema(t, store, "archive", "journal-entry@"+test.revision, test.schema)
			}
			const from = "topics/2026-02-01.md"
			writeFile(t, filepath.Join(store, from), []byte("---\ntype: journal-entry@v1\ndescription: Daily evidence.\ndate: 2026-02-01\n---\n# Entry\n"), 0o644)
			base := moveBase(t, store)
			rejectMove(t, store, base, from, "archive/2026-02-01.md", append(test.want, "topics/.engram/schemas/journal-entry@v1.md")...)
		})
	}
}

func TestMoveProtectedSourcesAndInboundRecords(t *testing.T) {
	store := protectedMoveStore(t)
	const target = "topics/why-files.md"
	const immutable = "topics/frozen.md"
	const journal = "topics/2026-02-01.md"
	writeFile(t, filepath.Join(store, immutable), []byte("---\ntype: frozen@v1\ndescription: Frozen.\nsource: '[[topics/why-files]]'\n---\n# Evidence\n"), 0o644)
	writeFile(t, filepath.Join(store, journal), []byte("---\ntype: journal-entry@v1\ndescription: Daily evidence.\ndate: 2026-02-01\n---\n# Entry\n\n[Source](why-files.md#top)\n"), 0o644)
	base := moveBase(t, store)
	rejectMove(t, store, base, immutable, "topics/new.md", "E501", immutable)
	rejectMove(t, store, base, journal, "topics/new.md", "E502", journal)
	rejectMove(t, store, base, target, "topics/new.md", "E501", immutable, "E502", journal)
	// The portable fallback protects the current image too.
	rejectMove(t, store, nil, target, "topics/new.md", "E501", immutable, "E502", journal)

	// A draft edit that hides a protected link cannot make the move safe.
	name := filepath.Join(store, journal)
	writeFile(t, name, bytes.ReplaceAll(readFile(t, name), []byte("[Source](why-files.md#top)"), []byte("Removed.")), 0o644)
	if err := os.Remove(filepath.Join(store, immutable)); err != nil {
		t.Fatal(err)
	}
	if _, err := Fmt(context.Background(), store, FmtOptions{}); err != nil {
		t.Fatal(err)
	}
	rejectMove(t, store, base, target, "topics/new.md", "E501", immutable, "E502", journal)
	rejectMove(t, store, base, "topics/derived-state.md", immutable, "E501", immutable)
}

func TestMoveRespectsAcceptedPrefixAndIgnoresUnrelatedPolicyViolation(t *testing.T) {
	store := protectedMoveStore(t)
	frozen := filepath.Join(store, "topics", "frozen.md")
	journal := filepath.Join(store, "topics", "2026-02-01.md")
	writeFile(t, frozen, []byte("---\ntype: frozen@v1\ndescription: Unrelated.\n---\n# Evidence\n"), 0o644)
	prefix := []byte("---\ntype: journal-entry@v1\ndescription: Daily evidence.\ndate: 2026-02-01\n---\n# Entry\n")
	writeFile(t, journal, prefix, 0o644)
	base := moveBase(t, store)
	unrelated := append(readFile(t, frozen), []byte("Unrelated draft change.\n")...)
	writeFile(t, frozen, unrelated, 0o644)
	writeFile(t, journal, append(prefix, []byte("See [[topics/why-files]].\n")...), 0o644)
	before := snapshotDraftFiles(t, store)
	for _, dry := range []bool{true, false} {
		_, err := Move(context.Background(), store, "topics/why-files.md", "topics/new.md", MoveOptions{Accepted: base, DryRun: dry})
		if err != nil {
			t.Fatal(err)
		}
		if dry {
			assertDraftFiles(t, store, before)
		}
	}
	if !bytes.Equal(readFile(t, journal), append(prefix, []byte("See [[topics/new]].\n")...)) || !bytes.Equal(readFile(t, frozen), unrelated) {
		t.Fatal("move changed the accepted prefix or unrelated draft bytes")
	}
}

func protectedMoveStore(t *testing.T) string {
	t.Helper()
	store := minimalStore(t)
	installMoveSchema(t, store, ".", "journal-entry@v1", readFile(t, filepath.Join(repositoryRoot(t), "schemas", "journal-entry.md")))
	installMoveSchema(t, store, ".", "frozen@v1", []byte("---\ntype: frozen\nversion: 1\ndescription: Frozen evidence.\nschema:\n  type: object\n  properties:\n    type: {const: frozen@v1}\npolicy: {immutable: true}\n---\n# Evidence\n"))
	return store
}

func installMoveSchema(t *testing.T, store, scope, ref string, schema []byte) {
	t.Helper()
	dir := filepath.Join(store, scope, ".engram", "schemas")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, ref+".md"), schema, 0o644)
}

func moveBase(t *testing.T, store string) *checker.Snapshot {
	t.Helper()
	if _, err := Fmt(context.Background(), store, FmtOptions{}); err != nil {
		t.Fatal(err)
	}
	checked, err := checker.CheckFS(store)
	if err != nil {
		t.Fatal(err)
	}
	if checked.Validation.HasErrors() {
		t.Fatal(checked.Validation.Findings)
	}
	return checked
}

func rejectMove(t *testing.T, store string, base *checker.Snapshot, from, to string, want ...string) {
	t.Helper()
	before := snapshotDraftFiles(t, store)
	var message string
	for _, dry := range []bool{true, false} {
		_, err := Move(context.Background(), store, from, to, MoveOptions{Accepted: base, DryRun: dry})
		if KindOf(err) != ErrorConflict {
			t.Fatalf("move %s to %s, dry run %t: %v", from, to, dry, err)
		}
		for _, part := range want {
			if !strings.Contains(err.Error(), part) {
				t.Fatalf("missing %q in %v", part, err)
			}
		}
		if !dry && message != err.Error() {
			t.Fatalf("dry run %q, actual %q", message, err)
		}
		message = err.Error()
		assertDraftFiles(t, store, before)
	}
}
