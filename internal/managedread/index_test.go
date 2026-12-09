package managedread

import (
	"reflect"
	"testing"

	"github.com/ontopix/engram/internal/gitraw"
)

func TestPrunedIndexPathsRetainsRoutineDirectories(t *testing.T) {
	t.Parallel()
	entries := map[string]IndexEntry{
		".engram/routines/daily-journal/ROUTINE.md":                       {Mode: gitraw.ModeRegular},
		".engram/routines/daily-journal/assets/data.bin":                  {Mode: gitraw.ModeRegular},
		".engram/routines/daily-journal/scripts/collect.sh":               {Mode: gitraw.ModeExecutable},
		"journal/.engram/routines/weekly-review/ROUTINE.md":               {Mode: gitraw.ModeRegular},
		"journal/.engram/routines/weekly-review/references/deep/scope.md": {Mode: gitraw.ModeRegular},
		// A retired declaration is a projected file of the logical tree.
		"journal/.engram/routines/weekly-review.md": {Mode: gitraw.ModeRegular},
		// Entries that the routine layout rejects are not silently pruned:
		// each produces a core finding (E309, or E103 for a validly named
		// symbolic link), so none is reported here.
		"journal/.engram/routines/weekly-review.txt":            {Mode: gitraw.ModeRegular},
		"journal/.engram/routines/weekly-review/.hidden":        {Mode: gitraw.ModeRegular},
		"journal/.engram/routines/weekly-review/scripts/link":   {Mode: gitraw.ModeSymlink},
		"journal/.engram/routines/weekly-review/scripts/vendor": {Mode: gitraw.ModeGitlink},
		".engram/unknown/state":                                 {Mode: gitraw.ModeRegular},
	}
	if got, want := prunedIndexPaths(entries), []string{".engram/unknown/state"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("prunedIndexPaths = %v, want %v", got, want)
	}
}
