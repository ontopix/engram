package snapshot

import (
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
)

type memoryNode struct {
	kind Kind
	data []byte
}

type memorySource map[string]memoryNode

func (m memorySource) ReadDir(directory string) ([]Entry, error) {
	node, exists := m[directory]
	if !exists || node.kind != KindDirectory {
		return nil, errors.New("not a directory")
	}
	prefix := ""
	if directory != "." {
		prefix = directory + "/"
	}
	seen := map[string]Kind{}
	for name, child := range m {
		if name == directory || len(name) <= len(prefix) || name[:len(prefix)] != prefix {
			continue
		}
		remainder := name[len(prefix):]
		for index, character := range remainder {
			if character == '/' {
				remainder = remainder[:index]
				break
			}
		}
		if remainder != "" {
			if direct, ok := m[join(directory, remainder)]; ok {
				seen[remainder] = direct.kind
			} else {
				seen[remainder] = child.kind
			}
		}
	}
	result := make([]Entry, 0, len(seen))
	for name, kind := range seen {
		result = append(result, Entry{Name: name, Kind: kind})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}

func (m memorySource) ReadFile(name string) ([]byte, error) {
	node, exists := m[name]
	if !exists || node.kind != KindRegular {
		return nil, errors.New("not a file")
	}
	return append([]byte(nil), node.data...), nil
}

func TestTraversalPrecedenceAndPruning(t *testing.T) {
	t.Parallel()
	source := memorySource{
		".":                               {kind: KindDirectory},
		"README.md":                       {kind: KindRegular, data: []byte("map\n")},
		".engram":                         {kind: KindDirectory},
		".engram/root.yaml":               {kind: KindRegular, data: []byte("engram: 1\n")},
		".engram/schemas":                 {kind: KindDirectory},
		".engram/schemas/note@v1.md":      {kind: KindRegular, data: []byte("schema\n")},
		".engram/schemas/BAD.md":          {kind: KindSymlink},
		".engram/hooks":                   {kind: KindDirectory},
		".engram/hooks/prepare-changeset": {kind: KindDirectory},
		".engram/hooks/prepare-changeset/20-ok.sh":  {kind: KindRegular, data: []byte("#!/usr/bin/env sh\n")},
		".engram/routines":                          {kind: KindDirectory},
		".engram/routines/daily-journal":            {kind: KindDirectory},
		".engram/routines/daily-journal/ROUTINE.md": {kind: KindRegular, data: []byte("routine\n")},
		".secret":                               {kind: KindSymlink},
		"bad name":                              {kind: KindSymlink},
		"nested":                                {kind: KindDirectory},
		"nested/README.md":                      {kind: KindRegular, data: []byte("map\n")},
		"nested/.git":                           {kind: KindDirectory},
		"nested/.engram":                        {kind: KindDirectory},
		"nested/.engram/hooks":                  {kind: KindSymlink},
		"local":                                 {kind: KindDirectory},
		"local/README.md":                       {kind: KindRegular, data: []byte("map\n")},
		"local/.engram":                         {kind: KindDirectory},
		"local/.engram/hooks":                   {kind: KindDirectory},
		"local/.engram/hooks/prepare-changeset": {kind: KindDirectory},
		"local/.engram/hooks/prepare-changeset/10-ok.sh":           {kind: KindRegular, data: []byte("#!/usr/bin/env sh\n")},
		"local/.engram/routines":                                   {kind: KindDirectory},
		"local/.engram/routines/weekly-review":                     {kind: KindDirectory},
		"local/.engram/routines/weekly-review/ROUTINE.md":          {kind: KindRegular, data: []byte("routine\n")},
		"local/.engram/routines/weekly-review/references":          {kind: KindDirectory},
		"local/.engram/routines/weekly-review/references/scope.md": {kind: KindRegular, data: []byte("scope\n")},
		"local/.engram/routines/weekly-review/scripts":             {kind: KindDirectory},
		"local/.engram/routines/weekly-review/scripts/collect.sh":  {kind: KindRegular, data: []byte("#!/bin/sh\n")},
		"record.md": {kind: KindRegular, data: []byte("record\n")},
	}
	tree, err := Load(source)
	if err != nil {
		t.Fatal(err)
	}
	wantIssues := []Issue{
		{Code: "E107", Path: "."},
		{Code: "E303", Path: ".engram/schemas"},
		{Code: "E103", Path: "nested/.engram/hooks"},
		{Code: "E110", Path: "nested/.git"},
	}
	if !reflect.DeepEqual(tree.Issues, wantIssues) {
		t.Fatalf("issues = %#v, want %#v", tree.Issues, wantIssues)
	}
	if _, exists := tree.Files["bad name"]; exists {
		t.Fatal("invalid-name boundary was not pruned")
	}
	if tree.Files["record.md"].Role != RoleRecord || tree.Files["README.md"].Role != RoleMap {
		t.Fatalf("unexpected file roles: %#v", tree.Files)
	}
	if tree.Files["local/.engram/hooks/prepare-changeset/10-ok.sh"].Role != RoleHook {
		t.Fatalf("local hook was not projected: %#v", tree.Files)
	}
	if tree.Files[".engram/routines/daily-journal/ROUTINE.md"].Role != RoleRoutine ||
		tree.Files["local/.engram/routines/weekly-review/ROUTINE.md"].Role != RoleRoutine {
		t.Fatalf("routine declarations were not projected: %#v", tree.Files)
	}
	if tree.Files["local/.engram/routines/weekly-review/references/scope.md"].Role != RoleRoutineMarkdown ||
		tree.Files["local/.engram/routines/weekly-review/scripts/collect.sh"].Role != RoleRoutineSupport {
		t.Fatalf("routine support files were not projected: %#v", tree.Files)
	}
	wantRoutines := []Routine{
		{Path: ".engram/routines/daily-journal", Declared: true, LayoutValid: true, Directories: []string{".engram/routines/daily-journal"}},
		{Path: "local/.engram/routines/weekly-review", Declared: true, LayoutValid: true, Directories: []string{
			"local/.engram/routines/weekly-review",
			"local/.engram/routines/weekly-review/references",
			"local/.engram/routines/weekly-review/scripts",
		}},
	}
	if !reflect.DeepEqual(tree.Routines, wantRoutines) {
		t.Fatalf("routines = %#v, want %#v", tree.Routines, wantRoutines)
	}
	for _, directory := range tree.Directories {
		if directory != "." && directory != "nested" && directory != "local" {
			t.Fatalf("configuration directory %q was projected as content", directory)
		}
	}
}

func TestRoutineTreeIsClosed(t *testing.T) {
	t.Parallel()
	source := memorySource{
		".":                                 {kind: KindDirectory},
		".engram":                           {kind: KindDirectory},
		".engram/routines":                  {kind: KindDirectory},
		".engram/routines/daily":            {kind: KindDirectory},
		".engram/routines/daily/ROUTINE.md": {kind: KindRegular, data: []byte("routine\n")},
		// A regular `<slug>.md` is a retired declaration: an ordinary file of
		// the tree that is not a routine, even beside a directory of the
		// same slug.
		".engram/routines/daily.md":  {kind: KindRegular, data: []byte("retired\n")},
		".engram/routines/legacy.md": {kind: KindRegular, data: []byte{0xff, '\r', '\n'}},
		// A name that is neither `<slug>` nor `<slug>.md`, whatever its kind,
		// and a validly named entry whose kind does not match its name are
		// reported once at the routines directory.
		".engram/routines/invalid.txt":     {kind: KindRegular},
		".engram/routines/Bad_Slug":        {kind: KindDirectory},
		".engram/routines/Bad_Slug.md":     {kind: KindRegular},
		".engram/routines/Linked.md":       {kind: KindSymlink},
		".engram/routines/two.dots.md":     {kind: KindRegular},
		".engram/routines/regular":         {kind: KindRegular, data: []byte("routine\n")},
		".engram/routines/special":         {kind: KindSpecial},
		".engram/routines/directory.md":    {kind: KindDirectory},
		".engram/routines/directory.md/x":  {kind: KindRegular},
		".engram/routines/special-file.md": {kind: KindSpecial},
		// A validly named symbolic link of either form is reported at its
		// own path, as in the schema and hook trees.
		".engram/routines/symlinked":    {kind: KindSymlink},
		".engram/routines/symlinked.md": {kind: KindSymlink},
	}
	tree, err := Load(source)
	if err != nil {
		t.Fatal(err)
	}
	wantIssues := []Issue{
		{Code: "E309", Path: ".engram/routines"},
		{Code: "E103", Path: ".engram/routines/symlinked"},
		{Code: "E103", Path: ".engram/routines/symlinked.md"},
	}
	if !reflect.DeepEqual(tree.Issues, wantIssues) {
		t.Fatalf("issues = %#v, want %#v", tree.Issues, wantIssues)
	}
	wantFiles := map[string]File{
		".engram/routines/daily/ROUTINE.md": {Path: ".engram/routines/daily/ROUTINE.md", Role: RoleRoutine, Data: []byte("routine\n")},
		// The bytes of a retired declaration belong to the tree unchanged.
		".engram/routines/daily.md":  {Path: ".engram/routines/daily.md", Role: RoleRetiredRoutine, Data: []byte("retired\n")},
		".engram/routines/legacy.md": {Path: ".engram/routines/legacy.md", Role: RoleRetiredRoutine, Data: []byte{0xff, '\r', '\n'}},
	}
	if !reflect.DeepEqual(tree.Files, wantFiles) {
		t.Fatalf("files = %#v, want %#v", tree.Files, wantFiles)
	}
	wantRoutines := []Routine{{Path: ".engram/routines/daily", Declared: true, LayoutValid: true, Directories: []string{".engram/routines/daily"}}}
	if !reflect.DeepEqual(tree.Routines, wantRoutines) {
		t.Fatalf("routines = %#v, want %#v", tree.Routines, wantRoutines)
	}
	for _, pruned := range []string{
		"invalid.txt", "Bad_Slug", "Bad_Slug.md", "Linked.md", "two.dots.md", "regular", "special",
		"directory.md", "special-file.md", "symlinked", "symlinked.md",
	} {
		if _, exists := tree.Boundaries[".engram/routines/"+pruned]; !exists {
			t.Fatalf("pruned entry %q has no recorded boundary", pruned)
		}
	}
	if _, exists := tree.Boundaries[".engram/routines/directory.md/x"]; exists {
		t.Fatal("a pruned directory was descended into")
	}
}

// TestRetiredRoutineDeclarationKinds covers each kind at a `<slug>.md` name:
// only a regular file is a retired declaration.
func TestRetiredRoutineDeclarationKinds(t *testing.T) {
	t.Parallel()
	const name = ".engram/routines/sweep.md"
	for _, test := range []struct {
		kind       Kind
		wantIssues []Issue
		wantRole   bool
	}{
		{kind: KindRegular, wantRole: true},
		{kind: KindDirectory, wantIssues: []Issue{{Code: "E309", Path: ".engram/routines"}}},
		{kind: KindSpecial, wantIssues: []Issue{{Code: "E309", Path: ".engram/routines"}}},
		{kind: KindSymlink, wantIssues: []Issue{{Code: "E103", Path: name}}},
	} {
		tree, err := Load(memorySource{
			".":                {kind: KindDirectory},
			".engram":          {kind: KindDirectory},
			".engram/routines": {kind: KindDirectory},
			name:               {kind: test.kind, data: []byte("---\nengram: routine/v1\n---\n")},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(tree.Issues) != len(test.wantIssues) || (len(test.wantIssues) > 0 && !reflect.DeepEqual(tree.Issues, test.wantIssues)) {
			t.Fatalf("kind %d issues = %#v, want %#v", test.kind, tree.Issues, test.wantIssues)
		}
		file, exists := tree.Files[name]
		if exists != test.wantRole || (exists && file.Role != RoleRetiredRoutine) {
			t.Fatalf("kind %d file = %#v, exists = %t", test.kind, file, exists)
		}
		if len(tree.Routines) != 0 {
			t.Fatalf("kind %d routines = %#v; a retired declaration is not a routine", test.kind, tree.Routines)
		}
	}
	for name, want := range map[string]bool{
		"sweep.md": true, "a.md": true, "a-b-2.md": true,
		"sweep": false, ".md": false, "Sweep.md": false, "sweep.MD": false, "sweep.md.md": false,
		"sweep-.md": false, "-sweep.md": false, "a--b.md": false, "sweep.txt": false, "ROUTINE.md": false,
	} {
		if got := RetiredRoutineName(name); got != want {
			t.Fatalf("RetiredRoutineName(%q) = %t, want %t", name, got, want)
		}
	}
}

func TestRoutineDirectoryLayout(t *testing.T) {
	t.Parallel()
	const routines = ".engram/routines"
	base := func(extra memorySource) memorySource {
		source := memorySource{
			".":       {kind: KindDirectory},
			".engram": {kind: KindDirectory},
			routines:  {kind: KindDirectory},
		}
		for name, node := range extra {
			source[name] = node
		}
		return source
	}
	regular := memoryNode{kind: KindRegular, data: []byte("data\n")}
	directory := memoryNode{kind: KindDirectory}
	tests := []struct {
		name        string
		source      memorySource
		wantIssues  []Issue
		wantFiles   map[string]FileRole
		wantRoutine Routine
	}{
		{
			name: "declaration only",
			source: base(memorySource{
				routines + "/sweep":            directory,
				routines + "/sweep/ROUTINE.md": regular,
			}),
			wantFiles:   map[string]FileRole{routines + "/sweep/ROUTINE.md": RoleRoutine},
			wantRoutine: Routine{Path: routines + "/sweep", Declared: true, LayoutValid: true, Directories: []string{routines + "/sweep"}},
		},
		{
			name: "support files at any depth and an empty support directory",
			source: base(memorySource{
				routines + "/sweep":                         directory,
				routines + "/sweep/ROUTINE.md":              regular,
				routines + "/sweep/notes.md":                regular,
				routines + "/sweep/assets":                  directory,
				routines + "/sweep/assets/logo.png":         {kind: KindRegular, data: []byte{0xff, 0x00, 0xfe}},
				routines + "/sweep/empty":                   directory,
				routines + "/sweep/scripts":                 directory,
				routines + "/sweep/scripts/lib":             directory,
				routines + "/sweep/scripts/lib/ROUTINE.md":  regular,
				routines + "/sweep/scripts/lib/collect.py":  regular,
				routines + "/sweep/scripts/Upper_Case.TXT":  regular,
				routines + "/sweep/scripts/no-extension":    regular,
				routines + "/sweep/scripts/lib/deep":        directory,
				routines + "/sweep/scripts/lib/deep/x.yaml": regular,
			}),
			wantFiles: map[string]FileRole{
				routines + "/sweep/ROUTINE.md":      RoleRoutine,
				routines + "/sweep/notes.md":        RoleRoutineMarkdown,
				routines + "/sweep/assets/logo.png": RoleRoutineSupport,
				// Only the direct ROUTINE.md is the declaration; a deeper file
				// of that name is ordinary routine Markdown.
				routines + "/sweep/scripts/lib/ROUTINE.md":  RoleRoutineMarkdown,
				routines + "/sweep/scripts/lib/collect.py":  RoleRoutineSupport,
				routines + "/sweep/scripts/Upper_Case.TXT":  RoleRoutineSupport,
				routines + "/sweep/scripts/no-extension":    RoleRoutineSupport,
				routines + "/sweep/scripts/lib/deep/x.yaml": RoleRoutineSupport,
			},
			wantRoutine: Routine{Path: routines + "/sweep", Declared: true, LayoutValid: true, Directories: []string{
				routines + "/sweep",
				routines + "/sweep/assets",
				routines + "/sweep/empty",
				routines + "/sweep/scripts",
				routines + "/sweep/scripts/lib",
				routines + "/sweep/scripts/lib/deep",
			}},
		},
		{
			name: "missing declaration",
			source: base(memorySource{
				routines + "/sweep":          directory,
				routines + "/sweep/notes.md": regular,
			}),
			wantIssues:  []Issue{{Code: "E309", Path: routines + "/sweep"}},
			wantFiles:   map[string]FileRole{routines + "/sweep/notes.md": RoleRoutineMarkdown},
			wantRoutine: Routine{Path: routines + "/sweep", Directories: []string{routines + "/sweep"}},
		},
		{
			name: "empty routine directory",
			source: base(memorySource{
				routines + "/sweep": directory,
			}),
			wantIssues:  []Issue{{Code: "E309", Path: routines + "/sweep"}},
			wantFiles:   map[string]FileRole{},
			wantRoutine: Routine{Path: routines + "/sweep", Directories: []string{routines + "/sweep"}},
		},
		{
			name: "declaration of the wrong kind",
			source: base(memorySource{
				routines + "/sweep":                 directory,
				routines + "/sweep/ROUTINE.md":      directory,
				routines + "/sweep/ROUTINE.md/x.md": regular,
			}),
			wantIssues: []Issue{{Code: "E309", Path: routines + "/sweep"}},
			wantFiles:  map[string]FileRole{routines + "/sweep/ROUTINE.md/x.md": RoleRoutineMarkdown},
			wantRoutine: Routine{Path: routines + "/sweep", Directories: []string{
				routines + "/sweep", routines + "/sweep/ROUTINE.md",
			}},
		},
		{
			name: "symbolic link declaration",
			source: base(memorySource{
				routines + "/sweep":            directory,
				routines + "/sweep/ROUTINE.md": {kind: KindSymlink},
			}),
			// The link is reported at its own path, and the routine directory
			// still lacks a regular declaration, as a directory whose
			// README.md is a link still lacks its map.
			wantIssues: []Issue{
				{Code: "E309", Path: routines + "/sweep"},
				{Code: "E103", Path: routines + "/sweep/ROUTINE.md"},
			},
			wantFiles:   map[string]FileRole{},
			wantRoutine: Routine{Path: routines + "/sweep", Directories: []string{routines + "/sweep"}},
		},
		{
			name: "symbolic link in place of a support directory",
			source: base(memorySource{
				routines + "/sweep":            directory,
				routines + "/sweep/ROUTINE.md": regular,
				routines + "/sweep/scripts":    {kind: KindSymlink},
			}),
			wantIssues:  []Issue{{Code: "E103", Path: routines + "/sweep/scripts"}},
			wantFiles:   map[string]FileRole{routines + "/sweep/ROUTINE.md": RoleRoutine},
			wantRoutine: Routine{Path: routines + "/sweep", Declared: true, Directories: []string{routines + "/sweep"}},
		},
		{
			// Name rules are decided before the kind is inspected, so a link
			// with an invalid name is one more invalid name.
			name: "symbolic links with invalid names",
			source: base(memorySource{
				routines + "/sweep":                  directory,
				routines + "/sweep/ROUTINE.md":       regular,
				routines + "/sweep/.hidden":          {kind: KindSymlink},
				routines + "/sweep/scripts":          directory,
				routines + "/sweep/scripts/bad name": {kind: KindSymlink},
			}),
			wantIssues: []Issue{
				{Code: "E309", Path: routines + "/sweep"},
				{Code: "E309", Path: routines + "/sweep/scripts"},
			},
			wantFiles: map[string]FileRole{routines + "/sweep/ROUTINE.md": RoleRoutine},
			wantRoutine: Routine{Path: routines + "/sweep", Declared: true, Directories: []string{
				routines + "/sweep", routines + "/sweep/scripts",
			}},
		},
		{
			// The case-fold rule is a name rule too: every member of a
			// collision is pruned at the containing directory before its kind
			// is inspected, so a link among them adds no E103.
			name: "symbolic link in a case-fold collision",
			source: base(memorySource{
				routines + "/sweep":               directory,
				routines + "/sweep/ROUTINE.md":    regular,
				routines + "/sweep/data":          directory,
				routines + "/sweep/data/Notes.md": {kind: KindSymlink},
				routines + "/sweep/data/notes.md": regular,
				routines + "/sweep/data/other":    {kind: KindSymlink},
			}),
			wantIssues: []Issue{
				{Code: "E309", Path: routines + "/sweep/data"},
				{Code: "E103", Path: routines + "/sweep/data/other"},
			},
			wantFiles: map[string]FileRole{routines + "/sweep/ROUTINE.md": RoleRoutine},
			wantRoutine: Routine{Path: routines + "/sweep", Declared: true, Directories: []string{
				routines + "/sweep", routines + "/sweep/data",
			}},
		},
		{
			name: "invalid entries",
			source: base(memorySource{
				routines + "/sweep":                    directory,
				routines + "/sweep/ROUTINE.md":         regular,
				routines + "/sweep/.hidden":            regular,
				routines + "/sweep/scripts":            directory,
				routines + "/sweep/scripts/link":       {kind: KindSymlink},
				routines + "/sweep/scripts/run.sh":     regular,
				routines + "/sweep/references":         directory,
				routines + "/sweep/references/fifo":    {kind: KindSpecial},
				routines + "/sweep/references/bad:.md": regular,
				routines + "/sweep/references/ok.md":   regular,
			}),
			// An invalid name or a special file is reported at its containing
			// directory; a validly named symbolic link at its own path.
			wantIssues: []Issue{
				{Code: "E309", Path: routines + "/sweep"},
				{Code: "E309", Path: routines + "/sweep/references"},
				{Code: "E103", Path: routines + "/sweep/scripts/link"},
			},
			wantFiles: map[string]FileRole{
				routines + "/sweep/ROUTINE.md":       RoleRoutine,
				routines + "/sweep/scripts/run.sh":   RoleRoutineSupport,
				routines + "/sweep/references/ok.md": RoleRoutineMarkdown,
			},
			wantRoutine: Routine{Path: routines + "/sweep", Declared: true, Directories: []string{
				routines + "/sweep", routines + "/sweep/references", routines + "/sweep/scripts",
			}},
		},
		{
			name: "case-fold collision prunes every member",
			source: base(memorySource{
				routines + "/sweep":                   directory,
				routines + "/sweep/ROUTINE.md":        regular,
				routines + "/sweep/data":              directory,
				routines + "/sweep/data/Notes.md":     regular,
				routines + "/sweep/data/notes.md":     regular,
				routines + "/sweep/data/unrelated.md": regular,
			}),
			wantIssues: []Issue{{Code: "E309", Path: routines + "/sweep/data"}},
			wantFiles: map[string]FileRole{
				routines + "/sweep/ROUTINE.md":        RoleRoutine,
				routines + "/sweep/data/unrelated.md": RoleRoutineMarkdown,
			},
			wantRoutine: Routine{Path: routines + "/sweep", Declared: true, Directories: []string{
				routines + "/sweep", routines + "/sweep/data",
			}},
		},
		{
			name: "declaration name is exact",
			source: base(memorySource{
				routines + "/sweep":            directory,
				routines + "/sweep/routine.md": regular,
			}),
			wantIssues:  []Issue{{Code: "E309", Path: routines + "/sweep"}},
			wantFiles:   map[string]FileRole{routines + "/sweep/routine.md": RoleRoutineMarkdown},
			wantRoutine: Routine{Path: routines + "/sweep", Directories: []string{routines + "/sweep"}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tree, err := Load(test.source)
			if err != nil {
				t.Fatal(err)
			}
			if len(tree.Issues) != len(test.wantIssues) || (len(test.wantIssues) > 0 && !reflect.DeepEqual(tree.Issues, test.wantIssues)) {
				t.Fatalf("issues = %#v, want %#v", tree.Issues, test.wantIssues)
			}
			gotFiles := make(map[string]FileRole, len(tree.Files))
			for name, file := range tree.Files {
				gotFiles[name] = file.Role
			}
			if !reflect.DeepEqual(gotFiles, test.wantFiles) {
				t.Fatalf("files = %#v, want %#v", gotFiles, test.wantFiles)
			}
			if len(tree.Routines) != 1 || !reflect.DeepEqual(tree.Routines[0], test.wantRoutine) {
				t.Fatalf("routines = %#v, want %#v", tree.Routines, test.wantRoutine)
			}
			if !reflect.DeepEqual(tree.Directories, []string{"."}) {
				t.Fatalf("content directories = %q; routine directories are configuration", tree.Directories)
			}
		})
	}
}

func TestRoutinesBoundaryKind(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		kind Kind
		want Issue
	}{
		{KindSymlink, Issue{Code: "E103", Path: ".engram/routines"}},
		{KindRegular, Issue{Code: "E309", Path: ".engram/routines"}},
		{KindSpecial, Issue{Code: "E309", Path: ".engram/routines"}},
	} {
		source := memorySource{
			".":                {kind: KindDirectory},
			".engram":          {kind: KindDirectory},
			".engram/routines": {kind: test.kind},
		}
		tree, err := Load(source)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(tree.Issues, []Issue{test.want}) || len(tree.Routines) != 0 {
			t.Fatalf("kind %v: issues = %#v, routines = %#v", test.kind, tree.Issues, tree.Routines)
		}
	}
}

func TestUnicodeCollisionAndAdvisoryHelpers(t *testing.T) {
	t.Parallel()
	source := memorySource{
		".":          {kind: KindDirectory},
		"STRASSE.md": {kind: KindRegular},
		"straße.md":  {kind: KindRegular},
	}
	tree, err := Load(source)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tree.Issues, []Issue{{Code: "E106", Path: "."}}) {
		t.Fatalf("issues = %#v", tree.Issues)
	}
	if ValidContentName("cafe\u0301.md") || !ValidContentName("café.md") {
		t.Fatal("NFC validation is incorrect")
	}
	if ValidTypeSlug("bad--type") || !ValidTypeSlug("good-type2") {
		t.Fatal("type slug validation is incorrect")
	}
}

func TestPubkeyFilesAtContentScopes(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 63) + ".pub"
	data := []byte{0xff, 0, '\r', '\n'} // Only the projection is under test.
	source := memorySource{
		".":                             {kind: KindDirectory},
		".engram":                       {kind: KindDirectory},
		".engram/pubkeys":               {kind: KindDirectory},
		".engram/pubkeys/0.pub":         {kind: KindRegular, data: data},
		".engram/pubkeys/" + long:       {kind: KindRegular, data: data},
		".engram/other":                 {kind: KindDirectory},
		".engram/other/a.pub":           {kind: KindRegular},
		"team":                          {kind: KindDirectory},
		"team/.engram":                  {kind: KindDirectory},
		"team/.engram/pubkeys":          {kind: KindDirectory},
		"team/.engram/pubkeys/a_-0.pub": {kind: KindRegular, data: data},
		"team/a.pub":                    {kind: KindRegular},
	}
	tree, err := Load(source)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree.Issues) != 0 || !reflect.DeepEqual(tree.Directories, []string{".", "team"}) || len(tree.Files) != 4 {
		t.Fatalf("unexpected projection: %#v", tree)
	}
	for _, name := range []string{".engram/pubkeys/0.pub", ".engram/pubkeys/" + long, "team/.engram/pubkeys/a_-0.pub"} {
		if got := tree.Files[name]; !reflect.DeepEqual(got, File{Path: name, Role: RolePubkey, Data: data}) {
			t.Errorf("declaration %q = %#v", name, got)
		}
	}
	if file, ok := tree.Files["team/a.pub"]; !ok || file.Role != RoleAsset {
		t.Fatal("ordinary .pub asset was misclassified")
	}
}

func TestPubkeyLayoutPrecedence(t *testing.T) {
	t.Parallel()
	const dir = "team/.engram/pubkeys"
	for _, tc := range []struct {
		name string
		kind Kind
		code string
	}{
		{"", KindRegular, "E111"},
		{"", KindSpecial, "E111"},
		{"", KindSymlink, "E103"},
		{"a.pub", KindSymlink, "E103"},
		{".git", KindDirectory, "E110"},
		{".git", KindSymlink, "E110"},
		{"a.pub", KindSpecial, "E111"},
		{"a.pub", KindDirectory, "E111"},
		{"subdir", KindDirectory, "E111"},
		{"UPPER.pub", KindSymlink, "E111"},
		{"_a.pub", KindRegular, "E111"},
		{"-a.pub", KindRegular, "E111"},
		{"a.PUB", KindRegular, "E111"},
		{"a.pub.pub", KindRegular, "E111"},
		{"a.pub\n", KindRegular, "E111"},
		{".pub", KindRegular, "E111"},
		{".hidden", KindRegular, "E111"},
		{"café.pub", KindRegular, "E111"},
		{"\xff.pub", KindRegular, "E111"},
		{strings.Repeat("a", 64) + ".pub", KindRegular, "E111"},
	} {
		source := memorySource{
			".":            {kind: KindDirectory},
			"team":         {kind: KindDirectory},
			"team/.engram": {kind: KindDirectory},
			dir:            {kind: KindDirectory},
		}
		entry := dir
		if tc.name != "" {
			entry += "/" + tc.name
		}
		source[entry] = memoryNode{kind: tc.kind}
		if tc.kind == KindDirectory {
			source[entry+"/hidden.pub"] = memoryNode{kind: KindSymlink}
		}
		tree, err := Load(source)
		if err != nil {
			t.Fatal(err)
		}
		want := Issue{Code: tc.code, Path: dir}
		if tc.code == "E103" || tc.code == "E110" {
			want.Path = entry
		}
		if len(tree.Files) != 0 || !reflect.DeepEqual(tree.Issues, []Issue{want}) || tree.Boundaries[entry+"/hidden.pub"] != 0 {
			t.Errorf("name=%q kind=%d: tree=%#v, want %v", tc.name, tc.kind, tree, want)
		}
	}
}
