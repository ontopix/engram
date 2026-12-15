package plainblock

import (
	"context"
	"errors"
	"strings"

	"github.com/ontopix/engram/internal/gitraw"
)

var errPublication = errors.New("cannot authorize plaintext publication of this history")

// CheckPublication vetoes an ordinary push of this exact audited tip, even
// after integration has replaced the history checked at command entry.
// The raw walk records directory boundaries before any configuration is
// pruned by the projection. Every accepted ancestor and every scope counts.
func CheckPublication(ctx context.Context, repo *gitraw.Repository, audit *gitraw.Audit) error {
	if ctx == nil || repo == nil || repo.Head == nil || repo.CommonGitDir == "" || repo.GitDir == "" ||
		audit == nil || !audit.Complete || len(audit.Commits) == 0 || !audit.Tip.Equal(*repo.Head) {
		return errPublication
	}
	for _, dir := range []string{repo.GitDir, repo.CommonGitDir} {
		if marked, err := present(dir); marked || err != nil {
			return errPublication
		}
	}
	want := audit.Tip
	for i := len(audit.Commits) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return err
		}
		entry := audit.Commits[i]
		if !entry.ID.Equal(want) || entry.Snapshot == nil || entry.Snapshot.Boundaries == nil || entry.Commit == nil {
			return errPublication
		}
		for path := range entry.Snapshot.Boundaries {
			if path == ".engram/pubkeys" || strings.HasSuffix(path, "/.engram/pubkeys") {
				return errPublication
			}
		}
		// A merge or a malformed parent can stop a raw walk without
		// producing an I/O error. Require one chain all the way to its root.
		parents := entry.Commit.Parents
		if i == 0 {
			if len(parents) != 0 {
				return errPublication
			}
		} else if len(parents) == 1 {
			want = parents[0]
		} else {
			return errPublication
		}
	}
	return ctx.Err()
}
