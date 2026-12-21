package gitraw

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/snapshot"
)

type memoryReader struct {
	objects map[OID]Object
	reads   []OID
}

func (m *memoryReader) ReadObject(_ context.Context, oid OID) (Object, error) {
	m.reads = append(m.reads, oid)
	object, ok := m.objects[oid]
	if !ok {
		return Object{}, &Error{Kind: FailureMissing, Op: "memory", OID: oid}
	}
	return object, nil
}

func TestTreeSourceDoesNotResolvePrunedOrTargetFreeEntries(t *testing.T) {
	t.Parallel()
	root := mustOID(t, SHA1, '1')
	missingDot := mustOID(t, SHA1, '2')
	missingLink := mustOID(t, SHA1, '3')
	missingGitlink := mustOID(t, SHA1, '4')
	raw := appendTreeEntry(nil, SHA1, ModeRegular, ".hidden", 2)
	raw = appendTreeEntry(raw, SHA1, ModeSymlink, "link", 3)
	raw = appendTreeEntry(raw, SHA1, ModeGitlink, "module", 4)
	reader := &memoryReader{objects: map[OID]Object{
		root: {OID: root, Type: TypeTree, Data: raw},
	}}
	source := NewTreeSource(context.Background(), reader, root)
	projected, err := snapshot.Load(source)
	if err != nil {
		t.Fatal(err)
	}
	if len(reader.reads) != 1 || reader.reads[0] != root {
		t.Fatalf("resolved targets = %v; missing IDs %s %s %s must remain unread", reader.reads, missingDot, missingLink, missingGitlink)
	}
	if got := source.PrunedWithoutCoreFinding(); len(got) != 1 || got[0] != ".hidden" {
		t.Fatalf("pruned = %v", got)
	}
	if len(projected.Issues) != 2 || projected.Issues[0].Code != "E103" || projected.Issues[1].Code != "E104" {
		t.Fatalf("issues = %#v", projected.Issues)
	}
}

func TestTreeSourceProjectsRoutineDirectories(t *testing.T) {
	t.Parallel()
	root := mustOID(t, SHA1, '1')
	config := mustOID(t, SHA1, '2')
	routines := mustOID(t, SHA1, '3')
	routine := mustOID(t, SHA1, '4')
	declaration := mustOID(t, SHA1, '5')
	assets := mustOID(t, SHA1, '6')
	scripts := mustOID(t, SHA1, '7')
	binary := mustOID(t, SHA1, '8')
	program := mustOID(t, SHA1, '9')
	deep := mustOID(t, SHA1, 'a')
	document := mustOID(t, SHA1, 'b')
	empty := mustOID(t, SHA1, 'c')
	binaryBytes := []byte{0xff, 0xfe, 0x00, '\r', '\n', 0x80}

	rootTree := appendTreeEntry(nil, SHA1, ModeDirectory, ".engram", 0x22)
	configTree := appendTreeEntry(nil, SHA1, ModeDirectory, "routines", 0x33)
	routinesTree := appendTreeEntry(nil, SHA1, ModeDirectory, "daily-journal", 0x44)
	routineTree := appendTreeEntry(nil, SHA1, ModeRegular, "ROUTINE.md", 0x55)
	routineTree = appendTreeEntry(routineTree, SHA1, ModeDirectory, "assets", 0x66)
	routineTree = appendTreeEntry(routineTree, SHA1, ModeDirectory, "empty", 0xcc)
	routineTree = appendTreeEntry(routineTree, SHA1, ModeDirectory, "scripts", 0x77)
	assetsTree := appendTreeEntry(nil, SHA1, ModeRegular, "data.bin", 0x88)
	scriptsTree := appendTreeEntry(nil, SHA1, ModeExecutable, "collect.sh", 0x99)
	scriptsTree = appendTreeEntry(scriptsTree, SHA1, ModeDirectory, "lib", 0xaa)
	deepTree := appendTreeEntry(nil, SHA1, ModeRegular, "notes.md", 0xbb)
	reader := &memoryReader{objects: map[OID]Object{
		root:        {OID: root, Type: TypeTree, Data: rootTree},
		config:      {OID: config, Type: TypeTree, Data: configTree},
		routines:    {OID: routines, Type: TypeTree, Data: routinesTree},
		routine:     {OID: routine, Type: TypeTree, Data: routineTree},
		declaration: {OID: declaration, Type: TypeBlob, Data: []byte("routine\n")},
		assets:      {OID: assets, Type: TypeTree, Data: assetsTree},
		scripts:     {OID: scripts, Type: TypeTree, Data: scriptsTree},
		binary:      {OID: binary, Type: TypeBlob, Data: binaryBytes},
		program:     {OID: program, Type: TypeBlob, Data: []byte("#!/bin/sh\n")},
		deep:        {OID: deep, Type: TypeTree, Data: deepTree},
		document:    {OID: document, Type: TypeBlob, Data: []byte("notes\n")},
		empty:       {OID: empty, Type: TypeTree},
	}}
	source := NewTreeSource(context.Background(), reader, root)
	tree, err := snapshot.Load(source)
	if err != nil {
		t.Fatal(err)
	}
	if pruned := source.PrunedWithoutCoreFinding(); len(pruned) != 0 {
		t.Fatalf("pruned = %v", pruned)
	}
	if len(tree.Issues) != 0 {
		t.Fatalf("issues = %#v", tree.Issues)
	}
	const directory = ".engram/routines/daily-journal"
	wantRoles := map[string]snapshot.FileRole{
		directory + "/ROUTINE.md":           snapshot.RoleRoutine,
		directory + "/assets/data.bin":      snapshot.RoleRoutineSupport,
		directory + "/scripts/collect.sh":   snapshot.RoleRoutineSupport,
		directory + "/scripts/lib/notes.md": snapshot.RoleRoutineMarkdown,
	}
	if len(tree.Files) != len(wantRoles) {
		t.Fatalf("files = %#v", tree.Files)
	}
	for name, role := range wantRoles {
		if file, exists := tree.Files[name]; !exists || file.Role != role {
			t.Fatalf("%s = %#v, exists = %t, want role %d", name, file, exists, role)
		}
	}
	// An opaque support file is projected byte for byte, whatever it holds.
	if got := tree.Files[directory+"/assets/data.bin"].Data; string(got) != string(binaryBytes) {
		t.Fatalf("binary support file = %x, want %x", got, binaryBytes)
	}
	wantRoutines := []snapshot.Routine{{Path: directory, Declared: true, LayoutValid: true, Directories: []string{
		directory, directory + "/assets", directory + "/empty", directory + "/scripts", directory + "/scripts/lib",
	}}}
	if !reflect.DeepEqual(tree.Routines, wantRoutines) {
		t.Fatalf("routines = %#v, want %#v", tree.Routines, wantRoutines)
	}
}

func TestTreeSourceRejectsLinksInRoutineDirectories(t *testing.T) {
	t.Parallel()
	root := mustOID(t, SHA1, '1')
	config := mustOID(t, SHA1, '2')
	routines := mustOID(t, SHA1, '3')
	routine := mustOID(t, SHA1, '4')
	declaration := mustOID(t, SHA1, '5')
	scripts := mustOID(t, SHA1, '6')
	program := mustOID(t, SHA1, '7')
	// The targets of the symbolic links and gitlinks are deliberately absent:
	// a pruned entry is never resolved.
	rootTree := appendTreeEntry(nil, SHA1, ModeDirectory, ".engram", 0x22)
	configTree := appendTreeEntry(nil, SHA1, ModeDirectory, "routines", 0x33)
	routinesTree := appendTreeEntry(nil, SHA1, ModeDirectory, "daily-journal", 0x44)
	routinesTree = appendTreeEntry(routinesTree, SHA1, ModeSymlink, "linked", 0xaa)
	routinesTree = appendTreeEntry(routinesTree, SHA1, ModeGitlink, "module", 0xbb)
	routineTree := appendTreeEntry(nil, SHA1, ModeRegular, "ROUTINE.md", 0x55)
	routineTree = appendTreeEntry(routineTree, SHA1, ModeSymlink, "link.md", 0xcc)
	routineTree = appendTreeEntry(routineTree, SHA1, ModeDirectory, "scripts", 0x66)
	scriptsTree := appendTreeEntry(nil, SHA1, ModeExecutable, "collect.sh", 0x77)
	scriptsTree = appendTreeEntry(scriptsTree, SHA1, ModeGitlink, "vendor", 0xdd)
	reader := &memoryReader{objects: map[OID]Object{
		root:        {OID: root, Type: TypeTree, Data: rootTree},
		config:      {OID: config, Type: TypeTree, Data: configTree},
		routines:    {OID: routines, Type: TypeTree, Data: routinesTree},
		routine:     {OID: routine, Type: TypeTree, Data: routineTree},
		declaration: {OID: declaration, Type: TypeBlob, Data: []byte("routine\n")},
		scripts:     {OID: scripts, Type: TypeTree, Data: scriptsTree},
		program:     {OID: program, Type: TypeBlob, Data: []byte("#!/bin/sh\n")},
	}}
	source := NewTreeSource(context.Background(), reader, root)
	tree, err := snapshot.Load(source)
	if err != nil {
		t.Fatal(err)
	}
	// A symbolic link is reported by core E103 at its own path and a gitlink
	// by E309 at its containing directory, so none is additionally a
	// projection entry pruned without a finding.
	if pruned := source.PrunedWithoutCoreFinding(); len(pruned) != 0 {
		t.Fatalf("pruned = %v", pruned)
	}
	wantIssues := []snapshot.Issue{
		{Code: "E309", Path: ".engram/routines"},
		{Code: "E103", Path: ".engram/routines/daily-journal/link.md"},
		{Code: "E309", Path: ".engram/routines/daily-journal/scripts"},
		{Code: "E103", Path: ".engram/routines/linked"},
	}
	if !reflect.DeepEqual(tree.Issues, wantIssues) {
		t.Fatalf("issues = %#v, want %#v", tree.Issues, wantIssues)
	}
	if len(tree.Files) != 2 || len(tree.Routines) != 1 || tree.Routines[0].LayoutValid {
		t.Fatalf("files = %#v, routines = %#v", tree.Files, tree.Routines)
	}
	for _, oid := range reader.reads {
		if _, known := reader.objects[oid]; !known {
			t.Fatalf("pruned target %s was resolved", oid)
		}
	}
}

// A retired declaration, a direct regular `<slug>.md` of a routines tree, is
// projected as an ordinary file with either regular mode. The same name with
// another kind is rejected by a core finding and never resolved.
func TestTreeSourceProjectsRetiredRoutineDeclarations(t *testing.T) {
	t.Parallel()
	root := mustOID(t, SHA1, '1')
	config := mustOID(t, SHA1, '2')
	routines := mustOID(t, SHA1, '3')
	legacy := mustOID(t, SHA1, '4')
	old := mustOID(t, SHA1, '5')
	undecodable := []byte{0xff, 0xfe, 0x00, '\r', '\n'}

	rootTree := appendTreeEntry(nil, SHA1, ModeDirectory, ".engram", 0x22)
	configTree := appendTreeEntry(nil, SHA1, ModeDirectory, "routines", 0x33)
	routinesTree := appendTreeEntry(nil, SHA1, ModeRegular, "legacy.md", 0x44)
	routinesTree = appendTreeEntry(routinesTree, SHA1, ModeGitlink, "module.md", 0xaa)
	routinesTree = appendTreeEntry(routinesTree, SHA1, ModeDirectory, "nested.md", 0xbb)
	routinesTree = appendTreeEntry(routinesTree, SHA1, ModeExecutable, "old.md", 0x55)
	routinesTree = appendTreeEntry(routinesTree, SHA1, ModeSymlink, "symlinked.md", 0xcc)
	reader := &memoryReader{objects: map[OID]Object{
		root:     {OID: root, Type: TypeTree, Data: rootTree},
		config:   {OID: config, Type: TypeTree, Data: configTree},
		routines: {OID: routines, Type: TypeTree, Data: routinesTree},
		legacy:   {OID: legacy, Type: TypeBlob, Data: undecodable},
		old:      {OID: old, Type: TypeBlob, Data: []byte("---\nengram: routine/v1\n---\n")},
	}}
	source := NewTreeSource(context.Background(), reader, root)
	tree, err := snapshot.Load(source)
	if err != nil {
		t.Fatal(err)
	}
	if pruned := source.PrunedWithoutCoreFinding(); len(pruned) != 0 {
		t.Fatalf("pruned = %v", pruned)
	}
	wantIssues := []snapshot.Issue{
		{Code: "E309", Path: ".engram/routines"},
		{Code: "E103", Path: ".engram/routines/symlinked.md"},
	}
	if !reflect.DeepEqual(tree.Issues, wantIssues) {
		t.Fatalf("issues = %#v, want %#v", tree.Issues, wantIssues)
	}
	wantFiles := map[string]snapshot.File{
		".engram/routines/legacy.md": {Path: ".engram/routines/legacy.md", Role: snapshot.RoleRetiredRoutine, Data: undecodable},
		".engram/routines/old.md":    {Path: ".engram/routines/old.md", Role: snapshot.RoleRetiredRoutine, Data: []byte("---\nengram: routine/v1\n---\n")},
	}
	if !reflect.DeepEqual(tree.Files, wantFiles) || len(tree.Routines) != 0 {
		t.Fatalf("files = %#v, routines = %#v", tree.Files, tree.Routines)
	}
	for _, oid := range reader.reads {
		if _, known := reader.objects[oid]; !known {
			t.Fatalf("pruned target %s was resolved", oid)
		}
	}
}

func TestAuditStopsAtMergeBeforeTreeAndParents(t *testing.T) {
	t.Parallel()
	commitID := mustOID(t, SHA1, '1')
	treeID := mustOID(t, SHA1, '2')
	parentOne := mustOID(t, SHA1, '3')
	parentTwo := mustOID(t, SHA1, '4')
	reader := &memoryReader{objects: map[OID]Object{
		commitID: {OID: commitID, Type: TypeCommit, Data: rawCommit(treeID, parentOne, parentTwo)},
	}}
	audit, err := AuditLineage(context.Background(), reader, commitID)
	if err != nil {
		t.Fatal(err)
	}
	if !audit.Complete || !hasFinding(audit, "E602") {
		t.Fatalf("audit = %#v", audit)
	}
	if len(reader.reads) != 1 || reader.reads[0] != commitID {
		t.Fatalf("merge resolved forbidden targets: %v", reader.reads)
	}
}

func TestAuditReportsMissingRequiredObjectAsTypedCapabilityFailure(t *testing.T) {
	t.Parallel()
	commitID := mustOID(t, SHA1, '1')
	treeID := mustOID(t, SHA1, '2')
	reader := &memoryReader{objects: map[OID]Object{
		commitID: {OID: commitID, Type: TypeCommit, Data: rawCommit(treeID)},
	}}
	audit, err := AuditLineage(context.Background(), reader, commitID)
	if !errors.Is(err, ErrMissingObject) {
		t.Fatalf("error = %v, want missing object", err)
	}
	if audit.Complete || hasFinding(audit, "E601") {
		t.Fatalf("missing object must not become E601: %#v", audit)
	}
}

func TestAuditMalformedTreeIsE601AndParentTraversalContinues(t *testing.T) {
	t.Parallel()
	rootCommit := mustOID(t, SHA1, '1')
	tipCommit := mustOID(t, SHA1, '2')
	rootTree := mustOID(t, SHA1, '3')
	badTree := mustOID(t, SHA1, '4')
	reader := &memoryReader{objects: map[OID]Object{
		rootCommit: {OID: rootCommit, Type: TypeCommit, Data: rawCommit(rootTree)},
		tipCommit:  {OID: tipCommit, Type: TypeCommit, Data: rawCommit(badTree, rootCommit)},
		rootTree:   {OID: rootTree, Type: TypeTree, Data: nil},
		badTree:    {OID: badTree, Type: TypeTree, Data: []byte("bad")},
	}}
	audit, err := AuditLineage(context.Background(), reader, tipCommit)
	if err != nil {
		t.Fatal(err)
	}
	if !audit.Complete || !hasFinding(audit, "E601") || len(audit.Commits) != 2 || audit.Commits[0].ID != rootCommit || audit.Commits[1].ID != tipCommit {
		t.Fatalf("audit = %#v", audit)
	}
}

func TestAuditE603DoesNotRequirePrunedTarget(t *testing.T) {
	t.Parallel()
	commitID := mustOID(t, SHA1, '1')
	treeID := mustOID(t, SHA1, '2')
	rawTree := appendTreeEntry(nil, SHA1, ModeRegular, ".private", 9)
	reader := &memoryReader{objects: map[OID]Object{
		commitID: {OID: commitID, Type: TypeCommit, Data: rawCommit(treeID)},
		treeID:   {OID: treeID, Type: TypeTree, Data: rawTree},
	}}
	audit, err := AuditLineage(context.Background(), reader, commitID)
	if err != nil {
		t.Fatal(err)
	}
	if !hasFinding(audit, "E603") || len(reader.reads) != 2 {
		t.Fatalf("audit = %#v, reads = %v", audit, reader.reads)
	}
}

func TestAuditLinearHistoryIsRootToTip(t *testing.T) {
	t.Parallel()
	rootCommit := mustOID(t, SHA256, '1')
	tipCommit := mustOID(t, SHA256, '2')
	treeID := mustOID(t, SHA256, '3')
	reader := &memoryReader{objects: map[OID]Object{
		rootCommit: {OID: rootCommit, Type: TypeCommit, Data: rawCommit(treeID)},
		tipCommit:  {OID: tipCommit, Type: TypeCommit, Data: rawCommit(treeID, rootCommit)},
		treeID:     {OID: treeID, Type: TypeTree, Data: nil},
	}}
	audit, err := AuditLineage(context.Background(), reader, tipCommit)
	if err != nil {
		t.Fatal(err)
	}
	if !audit.Complete || len(audit.Findings) != 0 || len(audit.Commits) != 2 || audit.Commits[0].ID != rootCommit || audit.Commits[1].ID != tipCommit {
		t.Fatalf("audit = %#v", audit)
	}
}

func TestFindLinearCommitStopsAtTargetWithoutReadingTreesOrOlderParents(t *testing.T) {
	t.Parallel()
	rootCommit := mustOID(t, SHA1, '1')
	targetCommit := mustOID(t, SHA1, '2')
	tipCommit := mustOID(t, SHA1, '3')
	rootTree := mustOID(t, SHA1, '4')
	targetTree := mustOID(t, SHA1, '5')
	tipTree := mustOID(t, SHA1, '6')
	reader := &memoryReader{objects: map[OID]Object{
		rootCommit:   {OID: rootCommit, Type: TypeCommit, Data: rawCommit(rootTree)},
		targetCommit: {OID: targetCommit, Type: TypeCommit, Data: rawCommit(targetTree, rootCommit)},
		tipCommit:    {OID: tipCommit, Type: TypeCommit, Data: rawCommit(tipTree, targetCommit)},
	}}

	commit, found, err := findLinearCommit(context.Background(), reader, tipCommit, targetCommit)
	if err != nil || !found || commit == nil || !commit.Tree.Equal(targetTree) {
		t.Fatalf("find = %#v, %t, %v", commit, found, err)
	}
	if len(reader.reads) != 2 || !reader.reads[0].Equal(tipCommit) || !reader.reads[1].Equal(targetCommit) {
		t.Fatalf("reads = %v, want only tip and target commits", reader.reads)
	}
}

func mustOID(t *testing.T, format ObjectFormat, fill byte) OID {
	t.Helper()
	oid, err := ParseOID(format, strings.Repeat(string(fill), format.HexWidth()))
	if err != nil {
		t.Fatal(err)
	}
	return oid
}

func rawCommit(tree OID, parents ...OID) []byte {
	var builder strings.Builder
	fmt.Fprintf(&builder, "tree %s\n", tree)
	for _, parent := range parents {
		fmt.Fprintf(&builder, "parent %s\n", parent)
	}
	builder.WriteString("\n")
	return []byte(builder.String())
}

func hasFinding(audit *Audit, code string) bool {
	for _, finding := range audit.Findings {
		if finding.Code == code {
			return true
		}
	}
	return false
}

func TestTreeSourceProjectsPubkeysWithoutResolvingRejectedEntries(t *testing.T) {
	t.Parallel()
	root := mustOID(t, SHA1, '1')
	config := mustOID(t, SHA1, '2')
	keys := mustOID(t, SHA1, '3')
	blob := mustOID(t, SHA1, '4')
	entries := appendTreeEntry(nil, SHA1, ModeDirectory, ".git", 0x99)
	entries = appendTreeEntry(entries, SHA1, ModeRegular, "BAD.pub", 0x55)
	entries = appendTreeEntry(entries, SHA1, ModeRegular, "a.pub", 0x44)
	entries = appendTreeEntry(entries, SHA1, ModeDirectory, "dir.pub", 0x66)
	entries = appendTreeEntry(entries, SHA1, ModeSymlink, "link.pub", 0x77)
	entries = appendTreeEntry(entries, SHA1, ModeGitlink, "module.pub", 0x88)
	reader := &memoryReader{objects: map[OID]Object{
		root:   {OID: root, Type: TypeTree, Data: appendTreeEntry(nil, SHA1, ModeDirectory, ".engram", 0x22)},
		config: {OID: config, Type: TypeTree, Data: appendTreeEntry(nil, SHA1, ModeDirectory, "pubkeys", 0x33)},
		keys:   {OID: keys, Type: TypeTree, Data: entries},
		blob:   {OID: blob, Type: TypeBlob, Data: []byte("exact bytes\n")},
	}}
	source := NewTreeSource(t.Context(), reader, root)
	tree, err := snapshot.Load(source)
	if err != nil {
		t.Fatal(err)
	}
	want := []snapshot.Issue{
		{Code: "E111", Path: ".engram/pubkeys"},
		{Code: "E110", Path: ".engram/pubkeys/.git"},
		{Code: "E103", Path: ".engram/pubkeys/link.pub"},
	}
	if !reflect.DeepEqual(tree.Issues, want) || len(source.PrunedWithoutCoreFinding()) != 0 {
		t.Fatalf("issues = %v, pruned = %v", tree.Issues, source.PrunedWithoutCoreFinding())
	}
	file := tree.Files[".engram/pubkeys/a.pub"]
	if len(tree.Files) != 1 || file.Role != snapshot.RolePubkey || string(file.Data) != "exact bytes\n" {
		t.Fatalf("files = %#v", tree.Files)
	}
	reader.objects[blob] = Object{OID: blob, Type: TypeTree}
	if _, err := snapshot.Load(NewTreeSource(t.Context(), reader, root)); !errors.Is(err, ErrWrongObjectType) {
		t.Fatalf("wrong pubkey blob type: %v", err)
	}
}
