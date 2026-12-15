//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package pullflow

import (
	"bytes"
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/offlinepull/localrepo"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/guard"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/managedwrite"
)

// PrepareEncryptedWriter is an explicit, one-time step immediately after
// successful E4 installation and receipt verification, before any use of
// the checkout. The caller must authorize the identity, pin the installation
// and keep exclusive custody throughout. A path alone cannot prove origin.
// This changes the installation receipt's preimage. Never retry a partial
// installation (ErrRecovery) or use this to repair an existing writer.
func PrepareEncryptedWriter(ctx context.Context, root, name, email string) error {
	return prepareEncryptedWriter(ctx, root, name, email, localrepo.Inspect)
}

// PrepareScopedWriter requires the same verified installation receipt. Only
// this profile admits locally reconstructed packs with validated indexes.
func PrepareScopedWriter(ctx context.Context, root, name, email string) error {
	return prepareEncryptedWriter(ctx, root, name, email, localrepo.InspectScoped)
}

type checkoutInspection func(context.Context, string) []byte

func prepareEncryptedWriter(ctx context.Context, root, name, email string, inspect checkoutInspection) error {
	if ctx == nil || ctx.Err() != nil || !localrepo.PrivateDirectory(filepath.Dir(root)) ||
		!localrepo.PrivateDirectory(root) || !encryptedIdentity(name) || !encryptedIdentity(email) {
		return managedwrite.ErrGuard
	}
	ctx, cancel := context.WithTimeout(ctx, bundle.ScopedLimits().Timeout)
	defer cancel()
	dir, err := os.Open(root)
	if err != nil {
		return managedwrite.ErrGuard
	}
	defer dir.Close()
	if syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return managedwrite.ErrGuard
	}
	before := inspect(ctx, root)
	after := encryptedWriterConfig(ctx, before, name, email)
	if after == nil {
		return managedwrite.ErrGuard
	}
	repo := freshEncryptedReader(ctx, root)
	if repo == nil || !bytes.Equal(inspect(ctx, root), before) {
		return managedwrite.ErrGuard
	}
	held, err := dir.Stat()
	current, statErr := os.Lstat(root)
	if err != nil || statErr != nil || !os.SameFile(held, current) || ctx.Err() != nil {
		return managedwrite.ErrGuard
	}
	return enableEncryptedWriter(ctx, repo, before, after, inspect)
}

func encryptedIdentity(s string) bool {
	return s != "" && utf8.ValidString(s) && strings.TrimSpace(s) == s &&
		!strings.ContainsAny(s, "<>") && strings.IndexFunc(s, unicode.IsControl) < 0
}

// Accept only checkout.Stage's reader configuration, including its optional
// filesystem probes. Preserve the exact bytes of all unaffected settings.
// The managed writer fingerprints attributes sources as regular files, so
// the device override must go together with the hooks override.
func encryptedWriterConfig(ctx context.Context, raw []byte, name, email string) []byte {
	settings := localrepo.Settings(ctx, raw)
	if settings == nil || settings["core.logallrefupdates"] != "false" ||
		settings["core.hookspath"] != os.DevNull || settings["core.attributesfile"] != os.DevNull {
		return nil
	}
	for _, key := range []string{"core.autocrlf", "core.fsmonitor", "core.sparsecheckout", "core.sparsecheckoutcone", "index.sparse"} {
		if settings[key] != "false" {
			return nil
		}
	}
	for _, key := range []string{"user.name", "user.email", "commit.gpgsign"} {
		if _, exists := settings[key]; exists {
			return nil
		}
	}
	if settings["core.repositoryformatversion"] == "1" {
		if settings["extensions.objectformat"] != "sha256" {
			return nil
		}
	} else if settings["core.repositoryformatversion"] != "0" || settings["extensions.objectformat"] != "" {
		return nil
	}
	var next strings.Builder
	for line := range strings.SplitAfterSeq(string(raw), "\n") {
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "hookspath = /dev/null", "attributesfile = /dev/null":
			continue
		}
		next.WriteString(line)
	}
	escape := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	next.WriteString("[user]\n\tname = \"" + escape.Replace(name) + "\"\n\temail = \"" + escape.Replace(email) + "\"\n")
	delete(settings, "core.hookspath")
	delete(settings, "core.attributesfile")
	settings["user.name"], settings["user.email"] = name, email
	data := []byte(next.String())
	if !maps.Equal(localrepo.Settings(ctx, data), settings) {
		return nil
	}
	return data
}

func encryptedDirectory(path string, names ...string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return false
	}
	entries, err := os.ReadDir(path)
	return err == nil && slices.EqualFunc(entries, names, func(e os.DirEntry, name string) bool { return e.Name() == name })
}

func freshEncryptedReader(ctx context.Context, root string) *gitraw.Repository {
	// In particular no hooks, reflogs, other branches, sync state, interrupted
	// operations or pre-existing writer metadata can be present.
	d := filepath.Join(root, ".git")
	if !encryptedDirectory(d, "HEAD", "config", "index", "info", "objects", "refs") ||
		!encryptedDirectory(filepath.Join(d, "info"), "exclude") || !encryptedDirectory(filepath.Join(d, "objects/info")) ||
		!encryptedDirectory(filepath.Join(d, "refs"), "heads", "tags") || !encryptedDirectory(filepath.Join(d, "refs/tags")) {
		return nil
	}
	exclude := filepath.Join(d, "info/exclude")
	if info, err := os.Lstat(exclude); err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(".engram/cache/\n")) {
		return nil
	}
	if data, err := os.ReadFile(exclude); err != nil || string(data) != ".engram/cache/\n" {
		return nil
	}
	store, err := managedread.Open(ctx, root)
	if err != nil {
		return nil
	}
	r := store.Repository()
	if r.Root != root || r.GitDir != d || r.CommonGitDir != d || r.Head == nil ||
		strings.HasPrefix(r.HeadRef, "refs/heads/engram-pull/") {
		return nil
	}
	path := filepath.Join(d, "refs/heads")
	for part := range strings.SplitSeq(strings.TrimPrefix(r.HeadRef, "refs/heads/"), "/") {
		if !encryptedDirectory(path, part) {
			return nil
		}
		path = filepath.Join(path, part)
	}
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return nil
	}
	err = r.WithBatch(ctx, func(reader gitraw.Reader) error {
		_, _, err := bundle.InspectLine(ctx, reader, *r.Head, bundle.ScopedLimits())
		return err
	})
	if err != nil {
		return nil
	}
	a, err := store.InspectAcceptedState(ctx)
	if err != nil || a.Tip != *r.Head || a.Validation.Status != checker.StatusComplete || a.Validation.HasErrors() || !labNoPrograms(a.Snapshot) {
		return nil
	}
	status, err := store.Status(ctx)
	if err != nil || len(status.Staged)+len(status.Unstaged) != 0 {
		return nil
	}
	out := runGitCommand(ctx, localrepo.Git, root, []string{"PATH=/usr/bin:/bin"}, nil,
		"status", "--porcelain=v1", "-z", "--ignored", "--untracked-files=all", "--ignore-submodules=all")
	if !out.started || out.status != 0 || out.err != nil || len(out.stdout) != 0 || verifyRepository(ctx, r, r.Head.String()) != nil {
		return nil
	}
	return r
}

// Write the real guard while it is still inert. guard.Install rejects
// hooksPath overrides, and removing the override first would expose a
// writable checkout without its guard. Activate both changes with one
// config rename, then verify the effective guard with the shared inspector.
func enableEncryptedWriter(ctx context.Context, r *gitraw.Repository, before, after []byte, inspect checkoutInspection) error {
	config := filepath.Join(r.GitDir, "config")
	lock := config + ".lock"
	if createControllerFile(lock, after) != nil {
		return ErrRecovery
	}
	hooks := filepath.Join(r.GitDir, "hooks")
	if os.Mkdir(hooks, 0700) != nil {
		return ErrRecovery
	}
	hook, err := os.OpenFile(filepath.Join(hooks, "pre-commit"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return ErrRecovery
	}
	_, err = hook.Write(guard.Program())
	syncErr := hook.Sync()
	if hook.Close() != nil || err != nil || syncErr != nil || syncDirectory(hooks) != nil || syncDirectory(r.GitDir) != nil {
		return ErrRecovery
	}
	current, err := os.ReadFile(config)
	if err != nil || !bytes.Equal(current, before) || ctx.Err() != nil ||
		os.Rename(lock, config) != nil || syncDirectory(r.GitDir) != nil {
		return ErrRecovery
	}
	state, err := guard.Inspect(ctx, r)
	if err != nil || state != guard.Unchanged || !bytes.Equal(inspect(ctx, r.Root), after) {
		return ErrRecovery
	}
	return nil
}
