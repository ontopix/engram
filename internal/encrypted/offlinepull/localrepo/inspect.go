//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

// Package localrepo checks the shared local boundary before offline integration
// or explicit writer provisioning. The host retains exclusive custody.
package localrepo

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/ontopix/engram/internal/encrypted/checkout/host"
	"github.com/ontopix/engram/internal/syncstate"
)

const Git = host.Git

// PrivateDirectory requires a canonical host-owned local directory.
func PrivateDirectory(path string) bool {
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(path) || canonical != path || !local(path) {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode() == os.ModeDir|0700 && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

func regular(info os.FileInfo) bool {
	stat := info.Sys().(*syscall.Stat_t)
	return info.Mode().IsRegular() && stat.Nlink == 1 && stat.Uid == uint32(os.Geteuid())
}

// Inspect returns the exact local config or nil. No repository discovery
// before excluding includes, drivers, remotes, borrowed stores and overlays.
func Inspect(ctx context.Context, root string) []byte {
	return inspect(ctx, root, false)
}

// InspectScoped also accepts a restored local checkout with self-contained,
// verified packs. The older laboratory transport uses Inspect and
// keeps its original loose-object profile.
func InspectScoped(ctx context.Context, root string) []byte {
	return inspect(ctx, root, true)
}

func inspect(ctx context.Context, root string, scoped bool) []byte {
	if !host.TrustedGit() || !PrivateDirectory(root) {
		return nil
	}
	dir := filepath.Join(root, ".git")
	for _, sub := range []string{"", "objects", "objects/info", "objects/pack", "refs", "refs/heads"} {
		if info, err := os.Lstat(filepath.Join(dir, sub)); err != nil || !info.IsDir() {
			return nil
		}
	}
	for _, sub := range []string{"info", "engram", "engram/sync", "engram/replay", "engram/locks"} {
		info, err := os.Lstat(filepath.Join(dir, sub))
		if !os.IsNotExist(err) && (err != nil || !info.IsDir()) {
			return nil
		}
	}
	if info, err := os.Lstat(syncstate.OperationLockPath(dir)); !os.IsNotExist(err) && (err != nil || !regular(info)) {
		return nil
	}
	for _, name := range []string{"commondir", "gitdir", "config.lock", "config.worktree", "config.worktree.lock", "worktrees",
		"remotes", "refs/remotes", "shallow", "info/grafts", "objects/info/alternates", "objects/info/http-alternates", "refs/replace", "packed-refs",
		"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-apply", "rebase-merge", "sequencer"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			return nil
		}
	}
	// Some system Git templates create an empty legacy branches directory.
	legacy := filepath.Join(dir, "branches")
	if info, err := os.Lstat(legacy); !os.IsNotExist(err) {
		if err != nil || !info.IsDir() {
			return nil
		}
		if entries, err := os.ReadDir(legacy); err != nil || len(entries) != 0 {
			return nil
		}
	}
	packs, err := os.ReadDir(filepath.Join(dir, "objects/pack"))
	if err != nil || !scoped && len(packs) != 0 {
		return nil
	}
	fanout, err := os.ReadDir(filepath.Join(dir, "objects"))
	if err != nil {
		return nil
	}
	for _, entry := range fanout {
		if !entry.IsDir() {
			return nil
		}
	}
	for _, name := range []string{"HEAD", "index", "config"} {
		info, err := os.Lstat(filepath.Join(dir, name))
		// Git may replace the index between the lookup and the stat. Look
		// again at the file that is there now.
		for i := 0; i < 10 && err == nil && info.Sys().(*syscall.Stat_t).Nlink == 0; i++ {
			info, err = os.Lstat(filepath.Join(dir, name))
		}
		if err != nil || !regular(info) || name == "config" && info.Size() > 8192 {
			return nil
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config"))
	if err != nil {
		return nil
	}
	settings := Settings(ctx, raw)
	if settings == nil || len(packs) != 0 && !verifiedPacks(ctx, root, settings, packs) {
		return nil
	}
	return raw
}

// Settings parses bounded bytes outside the checkout with no include or
// environment expansion. A duplicate, unsupported or valueless key fails closed.
func Settings(ctx context.Context, raw []byte) map[string]string {
	if len(raw) == 0 || len(raw) > 8192 || bytes.IndexByte(raw, 0) >= 0 {
		return nil
	}
	cmd := exec.CommandContext(ctx, Git, "--no-pager", "config", "--file", "-", "--no-includes", "--null", "--list")
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1"}
	cmd.Stdin = bytes.NewReader(raw)
	cmd.WaitDelay = time.Second
	output, err := cmd.Output()
	if err != nil || ctx.Err() != nil {
		return nil
	}
	seen := make(map[string]string)
	for len(output) > 0 {
		pair, rest, ok := bytes.Cut(output, []byte{0})
		k, v, found := strings.Cut(string(pair), "\n")
		if _, duplicate := seen[k]; !ok || !found || duplicate {
			return nil
		}
		seen[k] = v
		switch k {
		case "core.repositoryformatversion":
			if v != "0" && v != "1" {
				return nil
			}
		case "extensions.objectformat":
			if v != "sha256" {
				return nil
			}
		case "core.filemode":
			if v != "true" {
				return nil
			}
		case "core.logallrefupdates", "core.ignorecase", "core.precomposeunicode":
			if v != "true" && v != "false" {
				return nil
			}
		case "core.hookspath", "core.attributesfile":
			if v != os.DevNull {
				return nil
			}
		case "core.bare", "core.autocrlf", "core.fsmonitor", "core.sparsecheckout", "core.sparsecheckoutcone", "index.sparse":
			if v != "false" {
				return nil
			}
		case "commit.gpgsign":
			// initialize sets this explicitly on a conventional managed store.
			if laboratory || v != "false" {
				return nil
			}
		case "user.name", "user.email":
			if !utf8.ValidString(v) || strings.ContainsAny(v, "\r\n<>") || strings.TrimSpace(v) == "" ||
				laboratory && k == "user.email" && !strings.HasSuffix(v, ".invalid") {
				return nil
			}
		default:
			return nil
		}
		output = rest
	}
	if seen["core.bare"] != "false" || seen["core.filemode"] != "true" {
		return nil
	}
	return seen
}
