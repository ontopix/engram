//go:build darwin && arm64 && !ios && ed25519lab

package offlinepull

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/syncstate"
)

// Collect only objects requested by the complete raw auditor. The reader
// cannot fall back to the local repository or enumerate unrelated objects.
type inventory struct {
	source  *bundle.Verified
	left    bundle.Limits
	objects map[gitraw.OID]gitraw.Object
}

func (c *inventory) ReadObject(ctx context.Context, id gitraw.OID) (gitraw.Object, error) {
	if c.left.Reads == 0 || ctx.Err() != nil {
		return gitraw.Object{}, ErrAudit
	}
	c.left.Reads--
	obj, ok := c.objects[id]
	if !ok {
		if len(c.objects) >= c.left.Objects {
			return gitraw.Object{}, ErrAudit
		}
		var err error
		obj, err = c.source.ReadObject(ctx, id)
		if err != nil || obj.OID != id || int64(len(obj.Data)) > c.left.ObjectBytes {
			return gitraw.Object{}, ErrAudit
		}
		switch obj.Type {
		case gitraw.TypeCommit:
			c.left.Commits--
		case gitraw.TypeTree, gitraw.TypeBlob:
		default:
			return gitraw.Object{}, ErrAudit
		}
		c.objects[id] = obj
	}
	c.left.ExpandedBytes -= int64(len(obj.Data))
	if c.left.ExpandedBytes < 0 || c.left.Commits < 0 {
		return gitraw.Object{}, ErrAudit
	}
	return obj, nil
}

func same(a, b gitraw.Object) bool {
	return a.OID == b.OID && a.Type == b.Type && bytes.Equal(a.Data, b.Data)
}

// Check all collisions before the first write. Resume must find the entire
// closure already present. A failed import can leave unreachable objects,
// never a ref, a checkout or authority to retry.
func (c *inventory) compare(ctx context.Context, repo *gitraw.Repository, importMissing bool, check func() error) error {
	var missing []gitraw.Object
	for id, want := range c.objects {
		got, err := repo.ReadObject(ctx, id)
		if importMissing && errors.Is(err, gitraw.ErrMissingObject) {
			missing = append(missing, want)
			continue
		}
		if err != nil || !same(got, want) {
			return ErrAudit
		}
	}
	if len(missing) == 0 {
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	for _, obj := range missing {
		name, err := git(ctx, repo.Root, obj.Data, "hash-object", "--no-filters", "-w", "-t", string(obj.Type), "--stdin")
		if err != nil || string(name) != obj.OID.String()+"\n" {
			return ErrUncertain
		}
		got, err := repo.ReadObject(ctx, obj.OID)
		if err != nil || !same(got, obj) {
			return ErrUncertain
		}
	}
	return nil
}

const systemGit = "/usr/bin/git"

func cleanPresentation(ctx context.Context, root string, action Action) bool {
	status, err := git(ctx, root, nil, "status", "--porcelain=v1", "-z", "--no-renames", "--ignore-submodules=all", "--untracked-files=all")
	if err != nil || action == Integrate {
		return err == nil && len(status) == 0
	}
	// Only the explicitly reviewed index may differ during resolution.
	for len(status) != 0 {
		record, rest, ok := bytes.Cut(status, []byte{0})
		if !ok || len(record) < 4 || record[1] != ' ' || !bytes.ContainsAny(record[:1], "AMD") {
			return false
		}
		status = rest
	}
	return true
}

func git(ctx context.Context, root string, data []byte, args ...string) ([]byte, error) {
	global := []string{"--no-pager", "--no-optional-locks", "--no-lazy-fetch", "--no-replace-objects",
		"-c", "core.hooksPath=/dev/null", "-c", "core.attributesFile=/dev/null", "-c", "core.fsmonitor=false",
		"-c", "protocol.allow=never", "-c", "gc.auto=0", "-c", "maintenance.auto=false"}
	cmd := exec.CommandContext(ctx, systemGit, append(global, args...)...)
	cmd.Dir = root
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ATTR_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1"}
	cmd.Stdin = bytes.NewReader(data)
	cmd.WaitDelay = time.Second
	return cmd.Output()
}

// Accept only an isolated E4-style checkout or its separately provisioned
// laboratory writer equivalent. No linked worktrees, remote configuration,
// includes, partial clones, history overlays, borrowed stores or drivers.
func isolated(ctx context.Context, root string) bool {
	if path, err := exec.LookPath("git"); err != nil || path != systemGit {
		return false
	}
	if path, err := filepath.EvalSymlinks(root); err != nil || path != root {
		return false
	}
	const mntLocal = 0x1000 // Darwin MNT_LOCAL
	var fs syscall.Statfs_t
	if syscall.Statfs(root, &fs) != nil || fs.Flags&mntLocal == 0 {
		return false
	}
	if info, err := os.Lstat(root); err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return false
	}
	dir := filepath.Join(root, ".git")
	for _, sub := range []string{"", "objects", "objects/info", "objects/pack", "refs", "refs/heads"} {
		if info, err := os.Lstat(filepath.Join(dir, sub)); err != nil || !info.IsDir() {
			return false
		}
	}
	for _, sub := range []string{"engram", "engram/sync", "engram/replay", "engram/locks"} {
		info, err := os.Lstat(filepath.Join(dir, sub))
		if !os.IsNotExist(err) && (err != nil || !info.IsDir()) {
			return false
		}
	}
	if info, err := os.Lstat(syncstate.OperationLockPath(dir)); !os.IsNotExist(err) {
		if err != nil || !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
			return false
		}
	}
	for _, name := range []string{"commondir", "config.worktree", "worktrees", "shallow", "info/grafts", "objects/info/alternates", "objects/info/http-alternates", "refs/replace", "packed-refs",
		"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-apply", "rebase-merge", "sequencer"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			return false
		}
	}
	// Both synthetic checkout producers use loose objects exclusively.
	if packs, err := os.ReadDir(filepath.Join(dir, "objects/pack")); err != nil || len(packs) != 0 {
		return false
	}
	fanout, err := os.ReadDir(filepath.Join(dir, "objects"))
	if err != nil {
		return false
	}
	for _, entry := range fanout {
		if !entry.IsDir() {
			return false
		}
	}
	config := filepath.Join(dir, "config")
	if info, err := os.Lstat(config); err != nil || !info.Mode().IsRegular() || info.Size() > 8192 {
		return false
	}
	output, err := git(ctx, root, nil, "config", "--file", config, "--no-includes", "--null", "--list")
	if err != nil {
		return false
	}
	seen := make(map[string]bool)
	for len(output) > 0 {
		pair, rest, ok := bytes.Cut(output, []byte{0})
		k, v, found := strings.Cut(string(pair), "\n")
		if !ok || !found || seen[k] {
			return false
		}
		seen[k] = true
		switch k {
		case "core.repositoryformatversion":
			if v != "0" && v != "1" {
				return false
			}
		case "extensions.objectformat":
			if v != "sha256" {
				return false
			}
		case "core.filemode":
			if v != "true" {
				return false
			}
		case "core.logallrefupdates", "core.ignorecase", "core.precomposeunicode":
			if v != "true" && v != "false" {
				return false
			}
		case "core.hookspath", "core.attributesfile":
			if v != os.DevNull {
				return false
			}
		case "core.bare", "core.autocrlf", "core.fsmonitor", "core.sparsecheckout", "core.sparsecheckoutcone", "index.sparse":
			if v != "false" {
				return false
			}
		case "user.name", "user.email":
			if !utf8.ValidString(v) || strings.ContainsAny(v, "\r\n<>") || strings.TrimSpace(v) == "" ||
				k == "user.email" && !strings.HasSuffix(v, ".invalid") {
				return false
			}
		default:
			return false
		}
		output = rest
	}
	return seen["core.bare"] && seen["core.filemode"]
}
