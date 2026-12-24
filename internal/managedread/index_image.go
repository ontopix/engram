package managedread

import (
	"context"
	"os"
	"path/filepath"

	"github.com/ontopix/engram/internal/gitraw"
)

const indexFlagAssumeUnchanged = uint32(0x8000)

// indexValue is what one index entry means to Git. Stat data and in-memory
// bookkeeping flags are excluded: any git status may rewrite them.
type indexValue struct {
	path          string
	mode          gitraw.TreeMode
	object        string
	stage         uint8
	assume        bool
	skip, intents bool
}

func valueOf(entry IndexEntry) indexValue {
	return indexValue{
		path: entry.Path, mode: entry.Mode, object: entry.Object, stage: entry.Stage,
		assume: entry.flags&indexFlagAssumeUnchanged != 0,
		skip:   entry.SkipWorktree, intents: entry.IntentToAdd,
	}
}

// SameIndex reports whether two complete raw index images declare the same
// entries: paths, modes, object IDs, stages, the assume-unchanged,
// skip-worktree and intent-to-add marks, and the recorded conflict
// resolutions. Only stat data and cache extensions may differ. Git itself
// reads both images; an image it cannot read is an error, never a match.
func SameIndex(ctx context.Context, repository *gitraw.Repository, left, right []byte) (bool, error) {
	store, err := newStore(repository)
	if err != nil {
		return false, err
	}
	// Index images name logical paths. Keep them inside the private Git
	// administration area rather than a shared temporary directory.
	directory, err := os.MkdirTemp(repository.GitDir, "engram-index-image-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(directory)
	var entries [2][]IndexEntry
	var resolutions [2]string
	for i, image := range [][]byte{left, right} {
		name := filepath.Join(directory, "index")
		if err := os.WriteFile(name, image, 0o600); err != nil {
			return false, err
		}
		if entries[i], err = store.readIndex(ctx, name); err != nil {
			return false, err
		}
		output, err := store.listIndex(ctx, name, "--resolve-undo", "-z")
		if err != nil {
			return false, err
		}
		resolutions[i] = string(output)
	}
	if len(entries[0]) != len(entries[1]) || resolutions[0] != resolutions[1] {
		return false, nil
	}
	for i := range entries[0] {
		if valueOf(entries[0][i]) != valueOf(entries[1][i]) {
			return false, nil
		}
	}
	return true, nil
}
