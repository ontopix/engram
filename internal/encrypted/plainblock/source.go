//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package plainblock

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/guard"
)

// errMoved reports that Git was replacing the index during the walk. It says
// nothing about the checkout: only one complete later walk can admit it.
var errMoved = errors.New("encrypted checkout changed during inspection")

const (
	movedWait  = 2 * time.Second
	movedPause = 5 * time.Millisecond
)

// settled repeats an inspection that a concurrent index refresh disturbed.
// Every other refusal is final, and the wait is bounded, so an abandoned
// index.lock is still refused.
func settled(ctx context.Context, git *os.Root, root, admin string) error {
	deadline := time.Now().Add(movedWait)
	for {
		err := inspect(ctx, git, root, admin)
		if err != errMoved || !time.Now().Before(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(movedPause):
		}
	}
}

func source(ctx context.Context, root string) (*os.Root, error) {
	if ctx == nil || !filepath.IsAbs(root) || filepath.Clean(root) != root ||
		!utf8.ValidString(root) || strings.ContainsAny(root, "\r\n") {
		return nil, errSource
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, key := range []string{"GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_INDEX_FILE"} {
		if os.Getenv(key) != "" {
			return nil, errSource
		}
	}
	admin := filepath.Join(root, ".git")
	canonical, err := filepath.EvalSymlinks(admin)
	if err != nil || canonical != admin {
		return nil, errSource
	}
	dir, err := os.Lstat(root)
	if err != nil || !dir.IsDir() || !owned(dir) {
		return nil, errSource
	}
	before, err := os.Lstat(admin)
	if err != nil || !before.IsDir() || !owned(before) {
		return nil, errSource
	}
	git, err := os.OpenRoot(admin)
	if err != nil {
		return nil, errSource
	}
	opened, err := git.Stat(".")
	if err != nil || !os.SameFile(before, opened) || settled(ctx, git, root, admin) != nil {
		git.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errSource
	}
	after, err := os.Lstat(admin)
	if err != nil || !os.SameFile(opened, after) || ctx.Err() != nil {
		git.Close()
		return nil, errSource
	}
	return git, nil
}

func owned(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Uid == uint32(os.Geteuid()) && (info.IsDir() || st.Nlink == 1) &&
		info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0022) == 0
}

// vanished reports an entry that was unlinked or replaced after the walk
// listed it. Its last link is already gone, so no path can reach it.
func vanished(info os.FileInfo, err error) bool {
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	if info == nil || !info.Mode().IsRegular() {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Nlink == 0
}

func readRegular(dir *os.Root, name string, limit int64) ([]byte, os.FileMode, error) {
	info, err := dir.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || !owned(info) || info.Size() > limit {
		return nil, 0, errSource
	}
	file, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, errSource
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || !owned(opened) {
		return nil, 0, errSource
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, 0, errSource
	}
	return data, opened.Mode(), nil
}

// Inspect the administration tree before letting Git discover a repository.
// In particular, never follow gitfiles, include paths or borrowed objects.
func inspect(ctx context.Context, git *os.Root, root, admin string) error {
	err := fs.WalkDir(git.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return errSource
		}
		if vanished(nil, err) {
			return errMoved
		}
		if err != nil {
			return errSource
		}
		info, err := entry.Info()
		if vanished(info, err) {
			return errMoved
		}
		if err != nil || !owned(info) || (!info.IsDir() && !info.Mode().IsRegular()) {
			return errSource
		}
		// Compare administration paths case-insensitively as well on
		// volumes where another spelling can select the same file.
		lower := strings.ToLower(name)
		switch lower {
		case "commondir", "gitdir", "worktrees", "config.worktree", "config.worktree.lock", "config.lock",
			"shallow", "info/grafts", "info/attributes", "objects/info/alternates", "objects/info/http-alternates",
			"refs/replace", "packed-refs", "remotes", "head.lock",
			"merge_head", "cherry_pick_head", "revert_head", "rebase-apply", "rebase-merge", "sequencer":
			return errSource
		case "index.lock":
			return errMoved
		case "branches", "refs/remotes":
			// Some system templates create an empty branches directory.
			if !info.IsDir() {
				return errSource
			}
		case "hooks/pre-commit":
			want := guard.Program()
			got, _, err := readRegular(git, name, int64(len(want)))
			if err != nil || !bytes.Equal(got, want) {
				return errSource
			}
			return nil
		}
		if strings.HasPrefix(lower, "branches/") || strings.HasPrefix(lower, "refs/remotes/") ||
			strings.HasPrefix(lower, "objects/pack/") && strings.HasSuffix(lower, ".promisor") ||
			strings.HasPrefix(lower, "refs/") && strings.HasSuffix(lower, ".lock") ||
			strings.HasPrefix(lower, "hooks/") && !strings.HasSuffix(lower, ".sample") {
			return errSource
		}
		return nil
	})
	if err == errMoved {
		return err
	}
	if err != nil {
		return errSource
	}
	raw, _, err := readRegular(git, "config", 16<<10)
	if err != nil || !validConfig(ctx, raw) {
		return errSource
	}
	repo, err := gitraw.Discover(ctx, root)
	if err != nil || repo.Root != root || repo.GitDir != admin || repo.CommonGitDir != admin {
		return errSource
	}
	return nil
}

// Parse only bounded local bytes outside the checkout. The closed list
// admits Engram initialization and the materialized reader/writer profiles.
// Empty sections are invisible to Git's key listing, so check those too.
func validConfig(ctx context.Context, raw []byte) bool {
	if !utf8.Valid(raw) || bytes.ContainsAny(raw, "\x00\r\\") || bytes.HasPrefix(raw, []byte("\xef\xbb\xbf")) {
		return false
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.ToLower(strings.TrimSpace(line))
		if strings.HasPrefix(line, "[") {
			switch line {
			case "[core]", "[extensions]", "[index]", "[user]", "[commit]":
			default:
				return false
			}
		}
	}
	cmd := exec.CommandContext(ctx, "git", "--no-pager", "config", "--file", "-", "--no-includes", "--null", "--list")
	cmd.Dir = "/"
	cmd.Env = []string{"LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_ALLOW_PROTOCOL=", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0"}
	cmd.WaitDelay = time.Second
	cmd.Stdin = bytes.NewReader(raw)
	out, err := cmd.Output()
	if err != nil || ctx.Err() != nil {
		return false
	}
	seen := make(map[string]string)
	for len(out) > 0 {
		pair, rest, ok := bytes.Cut(out, []byte{0})
		key, value, found := strings.Cut(string(pair), "\n")
		if _, duplicate := seen[key]; !ok || !found || duplicate {
			return false
		}
		seen[key] = value
		switch key {
		case "core.repositoryformatversion", "extensions.objectformat", "core.bare", "core.filemode":
			// Checked together below.
		case "core.ignorecase", "core.precomposeunicode", "core.logallrefupdates":
			if value != "true" && value != "false" {
				return false
			}
		case "core.hookspath", "core.attributesfile":
			if value != os.DevNull {
				return false
			}
		case "core.autocrlf", "core.fsmonitor", "core.sparsecheckout", "core.sparsecheckoutcone", "index.sparse", "commit.gpgsign":
			if value != "false" {
				return false
			}
		case "user.name", "user.email":
			if strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\r\n<>") {
				return false
			}
		default:
			return false
		}
		out = rest
	}
	format, explicit := seen["extensions.objectformat"]
	version := seen["core.repositoryformatversion"]
	return seen["core.bare"] == "false" && seen["core.filemode"] == "true" &&
		(version == "0" && !explicit || version == "1" && format == "sha256")
}
