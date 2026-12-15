package checker

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ontopix/engram/internal/changeset"
)

func TestPubkeyChangesFollowPathsAndBytes(t *testing.T) {
	root := versionStore(t)
	load := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("..", "snapshot", "testdata", name+".pub"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	alice, bob := load("alice"), load("bob")
	const first = ".engram/pubkeys/first.pub"
	const alias = "topics/.engram/pubkeys/other_name.pub"
	const next = "topics/.engram/pubkeys/another.pub"
	versionWrite(t, root, first, alice)
	versionWrite(t, root, alias, alice)
	base := versionCheck(t, root)
	if len(base.Validation.Findings) != 0 {
		t.Fatal(base.Validation)
	}
	versionWrite(t, root, first, bob)
	if err := os.Rename(filepath.Join(root, filepath.FromSlash(alias)), filepath.Join(root, filepath.FromSlash(next))); err != nil {
		t.Fatal(err)
	}
	candidate := versionCheck(t, root)
	result, changes := CheckTransition(base, candidate, false)
	want := []changeset.Change{
		{Operation: changeset.Modified, Path: first},
		{Operation: changeset.Added, Path: next},
		{Operation: changeset.Deleted, Path: alias},
	}
	if result.Status != StatusComplete || len(result.Findings) != 0 || !reflect.DeepEqual(changes, want) {
		t.Fatalf("transition = %#v, changes = %v", result, changes)
	}
}

func TestPubkeyLayoutBlocksBothSidesOfTransition(t *testing.T) {
	root := versionStore(t)
	valid := versionCheck(t, root)
	const dir = "topics/.engram/pubkeys"
	versionWrite(t, root, dir+"/nested/key.pub", "unobserved\n")
	invalid := versionCheck(t, root)
	for _, pair := range [][2]*Snapshot{{valid, invalid}, {invalid, valid}} {
		result, changes := CheckTransition(pair[0], pair[1], false)
		if result.Status != StatusIndeterminate || changes != nil || !versionFinding(result, "E111", dir) {
			t.Fatalf("result = %#v, changes = %v", result, changes)
		}
	}
}

func TestPubkeyFramingRemainsAvailableToDeclarationValidator(t *testing.T) {
	root := versionStore(t)
	const name = ".engram/pubkeys/alice.pub"
	data, err := os.ReadFile(filepath.Join("..", "snapshot", "testdata", "alice.pub"))
	if err != nil {
		t.Fatal(err)
	}
	missingLF := string(data[:len(data)-1])
	versionWrite(t, root, name, missingLF)
	s := versionCheck(t, root)
	if versionFinding(s.Validation, "E108", name) || !changeset.PreflightOK(s.Tree) || string(s.Tree.Files[name].Data) != missingLF {
		t.Fatalf("public key framing treated as a generic text or layout error: %v", s.Validation)
	}
}
