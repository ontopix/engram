// Package plainblock prevents ordinary Engram transport of an encrypted
// checkout. A marker is a local veto, never authority to use encryption.
// The controller must keep custody of the checkout during enrollment and
// protect its binding independently of the files in the repository.
package plainblock

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/gitpath"
	"github.com/ontopix/engram/internal/gitraw"
)

const marker = "engram-encrypted-v1"

var (
	errSource = errors.New("encrypted checkout requires a dedicated local repository")
	errMarker = errors.New("encrypted checkout marker unavailable or inconsistent")
)

func validID(id string) bool {
	return len(id) == 64 && strings.Trim(id, "0123456789abcdef") == "" && strings.Trim(id, "0") != ""
}

// Mark exclusively creates the local veto after the controller has verified
// the source and before it releases the checkout. Never undo a partial write.
// A retry must reconcile the marker with Check under the same custody.
func Mark(ctx context.Context, root, id string) error {
	if !validID(id) {
		return errMarker
	}
	git, err := source(ctx, root)
	if err != nil {
		return err
	}
	defer git.Close()
	file, err := git.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errMarker
	}
	_, writeErr := file.WriteString(id + "\n")
	syncErr := file.Sync()
	closeErr := file.Close()
	dir, err := git.Open(".")
	if err != nil {
		return errMarker
	}
	dirErr := dir.Sync()
	if dir.Close() != nil || dirErr != nil || writeErr != nil || syncErr != nil || closeErr != nil {
		return errMarker
	}
	return Check(ctx, root, id)
}

// Check requires both an isolated checkout and the exact, private marker.
func Check(ctx context.Context, root, id string) error {
	if !validID(id) {
		return errMarker
	}
	git, err := source(ctx, root)
	if err != nil {
		return err
	}
	defer git.Close()
	data, mode, err := readRegular(git, marker, 65)
	if err != nil || mode != 0600 || string(data) != id+"\n" {
		return errMarker
	}
	return ctx.Err()
}

// IsMarked intentionally checks presence only. Any entry, including a
// dangling link, a directory or a torn marker, denies ordinary transport.
// Discover the common directory even from a linked worktree. Only false
// with a nil error permits a caller to treat a checkout as unmarked.
func IsMarked(ctx context.Context, root string) (bool, error) {
	if ctx == nil || root == "" {
		return false, errSource
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false, errMarker
	}
	// Local acquisitions can name the administration directory or a
	// gitfile directly instead of naming the checkout.
	info, err := os.Stat(root)
	if err != nil {
		return false, errMarker
	}
	git := root
	if info.IsDir() {
		child := filepath.Join(root, ".git")
		if control, err := os.Stat(child); err == nil {
			git, info = child, control
		} else if !os.IsNotExist(err) {
			return false, errMarker
		} else if _, err := os.Lstat(filepath.Join(root, "HEAD")); os.IsNotExist(err) {
			// A subdirectory or a worktree selected via core.worktree can
			// still be governed by an enclosing administration directory.
			topology, err := gitraw.DiscoverTopology(ctx, root)
			if err != nil {
				return false, errMarker
			}
			return present(topology.CommonGitDir)
		}
	}
	if info.IsDir() {
		if found, err := present(git); found || err != nil {
			return found, err
		}
		if _, err := os.Lstat(filepath.Join(git, "commondir")); os.IsNotExist(err) {
			return false, nil
		}
	} else if !info.Mode().IsRegular() {
		return false, errMarker
	}
	// Resolve gitfiles and commondir with Git's own rules. Never trust a
	// caller-supplied GIT_DIR, includes from global config, or replacement refs.
	cmd := exec.CommandContext(ctx, "git", "--no-pager", "--no-optional-locks", "--no-replace-objects",
		"--git-dir="+git, "rev-parse", "--path-format=absolute", "--git-common-dir")
	cmd.Env = []string{"LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_ALLOW_PROTOCOL=", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0"}
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	common, pathErr := gitpath.Absolute(strings.TrimSuffix(string(out), "\n"))
	if err != nil || pathErr != nil || ctx.Err() != nil {
		return false, errMarker
	}
	return present(common)
}

func present(dir string) (bool, error) {
	_, err := os.Lstat(filepath.Join(dir, marker))
	switch {
	case err == nil:
		return true, nil
	case os.IsNotExist(err):
		return false, nil
	default:
		return false, errMarker
	}
}

// ValidSource checks local topology and configuration only. The caller
// separately verifies accepted history, identity, authorization and freshness.
func ValidSource(ctx context.Context, root string) error {
	git, err := source(ctx, root)
	if err != nil {
		return err
	}
	return git.Close()
}
