package changeset

import (
	"reflect"
	"testing"

	"github.com/ontopix/engram/internal/snapshot"
)

func TestDiffIsByteExactAndOrdered(t *testing.T) {
	t.Parallel()
	base := &snapshot.Tree{Files: map[string]snapshot.File{
		"z.md":                                   {Path: "z.md", Data: []byte("same")},
		"b.md":                                   {Path: "b.md", Data: []byte("old")},
		"d.md":                                   {Path: "d.md", Data: []byte("gone")},
		".engram/routines/daily/ROUTINE.md":      {Path: ".engram/routines/daily/ROUTINE.md", Role: snapshot.RoleRoutine, Data: []byte("old routine")},
		".engram/routines/daily/assets/data.bin": {Path: ".engram/routines/daily/assets/data.bin", Role: snapshot.RoleRoutineSupport, Data: []byte{0xff, 0x00}},
		".engram/routines/daily/notes.md":        {Path: ".engram/routines/daily/notes.md", Role: snapshot.RoleRoutineMarkdown, Data: []byte("same notes")},
		".engram/routines/daily/scripts/old.sh":  {Path: ".engram/routines/daily/scripts/old.sh", Role: snapshot.RoleRoutineSupport, Data: []byte("old")},
	}}
	candidate := &snapshot.Tree{Files: map[string]snapshot.File{
		"z.md":                                   {Path: "z.md", Data: []byte("same")},
		"b.md":                                   {Path: "b.md", Data: []byte("new")},
		"a.md":                                   {Path: "a.md", Data: []byte("added")},
		".engram/routines/daily/ROUTINE.md":      {Path: ".engram/routines/daily/ROUTINE.md", Role: snapshot.RoleRoutine, Data: []byte("new routine")},
		".engram/routines/daily/assets/data.bin": {Path: ".engram/routines/daily/assets/data.bin", Role: snapshot.RoleRoutineSupport, Data: []byte{0xff, 0x01}},
		".engram/routines/daily/notes.md":        {Path: ".engram/routines/daily/notes.md", Role: snapshot.RoleRoutineMarkdown, Data: []byte("same notes")},
		".engram/routines/daily/scripts/new.sh":  {Path: ".engram/routines/daily/scripts/new.sh", Role: snapshot.RoleRoutineSupport, Data: []byte("new")},
	}}
	want := []Change{
		{Operation: Modified, Path: ".engram/routines/daily/ROUTINE.md"},
		{Operation: Modified, Path: ".engram/routines/daily/assets/data.bin"},
		{Operation: Added, Path: ".engram/routines/daily/scripts/new.sh"},
		{Operation: Deleted, Path: ".engram/routines/daily/scripts/old.sh"},
		{Operation: Added, Path: "a.md"},
		{Operation: Modified, Path: "b.md"},
		{Operation: Deleted, Path: "d.md"},
	}
	if got := Diff(base, candidate); !reflect.DeepEqual(got, want) {
		t.Fatalf("Diff = %#v, want %#v", got, want)
	}
}

func TestPreflight(t *testing.T) {
	t.Parallel()
	if !PreflightOK(&snapshot.Tree{}) {
		t.Fatal("empty tree should pass preflight")
	}
	if !PreflightOK(&snapshot.Tree{Issues: []snapshot.Issue{{Code: "E102", Path: "nested/.engram/root.yaml"}}}) {
		t.Fatal("repairable nested-root finding should not fail preflight")
	}
	if PreflightOK(&snapshot.Tree{Issues: []snapshot.Issue{{Code: "E107", Path: "."}}}) {
		t.Fatal("boundary issue should fail preflight")
	}
	if PreflightOK(&snapshot.Tree{Issues: []snapshot.Issue{{Code: "E111", Path: ".engram/pubkeys"}}}) {
		t.Fatal("pubkey layout issue should fail preflight")
	}
	for _, routinePath := range []string{".engram/routines", ".engram/routines/daily", ".engram/routines/daily/scripts"} {
		if PreflightOK(&snapshot.Tree{Issues: []snapshot.Issue{{Code: "E309", Path: routinePath}}}) {
			t.Fatalf("routine-tree layout issue at %s should fail preflight", routinePath)
		}
	}
}
