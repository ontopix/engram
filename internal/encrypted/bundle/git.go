package bundle

import (
	"bytes"
	"context"
	"crypto/sha1" // Git object identity only.
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
)

type database string

func (db database) command(ctx context.Context, args ...string) *exec.Cmd {
	global := []string{"--no-pager", "--no-optional-locks", "--no-replace-objects", "--no-lazy-fetch",
		"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "protocol.allow=never",
		"-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "pack.threads=1"}
	cmd := exec.CommandContext(ctx, "git", append(global, args...)...)
	cmd.Dir = string(db)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_ALLOW_PROTOCOL=", "GIT_NO_LAZY_FETCH=1"}
	if runtime.GOOS == "windows" {
		cmd.Env = append(cmd.Env, "SystemRoot="+os.Getenv("SystemRoot"))
	}
	return cmd
}

func (db database) run(ctx context.Context, in io.Reader, limit int64, args ...string) ([]byte, error) {
	cmd := db.command(ctx, args...)
	out := limitedBuffer{ctx: ctx, limit: limit}
	cmd.Stdin = in
	cmd.Stdout = &out
	return out.result(cmd.Run(), ErrCapability)
}

// A bounded batch frame for one canonical name. Recompute the Git identity
// over type, length and bytes, even if the object came from local storage.
func readVerified(ctx context.Context, batch *gitraw.BatchReader, id gitraw.OID, limit int64) (gitraw.Object, error) {
	obj, err := batch.ReadObjectLimit(ctx, id, limit)
	if errors.Is(err, gitraw.ErrObjectLimit) {
		return gitraw.Object{}, ErrLimit
	}
	if err != nil {
		return gitraw.Object{}, failure(ctx, ErrHistory)
	}
	if !matchesID(id, obj) {
		return gitraw.Object{}, ErrHistory
	}
	return obj, nil
}

func matchesID(id gitraw.OID, obj gitraw.Object) bool {
	h := sha256.New()
	if id.Format() == gitraw.SHA1 {
		h = sha1.New()
	}
	fmt.Fprintf(h, "%s %d\x00", obj.Type, len(obj.Data))
	h.Write(obj.Data)
	return hex.EncodeToString(h.Sum(nil)) == id.String()
}

// Refuse ambient history overlays and borrowed object stores. The inner
// worktree is read only and only the pinned accepted commit can be exported.
func accepted(ctx context.Context, root string, tip gitraw.OID) (*managedread.Store, error) {
	store, err := managedread.Open(ctx, root)
	if err != nil {
		return nil, failure(ctx, ErrCapability)
	}
	r := store.Repository()
	if r.Head == nil || *r.Head != tip || r.Format != tip.Format() {
		return nil, ErrHistory
	}
	for _, name := range []string{"shallow", "info/grafts", "objects/info/alternates", "objects/info/http-alternates"} {
		if _, err := os.Lstat(filepath.Join(r.CommonGitDir, name)); !os.IsNotExist(err) {
			return nil, ErrHistory
		}
	}
	packs, err := os.ReadDir(filepath.Join(r.CommonGitDir, "objects", "pack"))
	if err != nil {
		return nil, ErrCapability
	}
	for _, pack := range packs {
		if strings.HasSuffix(pack.Name(), ".promisor") {
			return nil, ErrHistory
		}
	}
	refs, err := database(r.Root).run(ctx, nil, 128, "for-each-ref", "--count=1", "--format=%(objectname)", "refs/replace/")
	if err != nil || len(refs) != 0 {
		return nil, failure(ctx, ErrHistory)
	}
	return store, nil
}

const stageName = "engram-bundle-quarantine"

// The directory is dedicated to a single controller and must not be a
// checkout, an object database, a shared temp root or a symlink.
func (c Codec) stage() (string, error) {
	info, err := os.Lstat(c.Scratch)
	if err != nil || !filepath.IsAbs(c.Scratch) || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return "", ErrCapability
	}
	dir, err := filepath.EvalSymlinks(c.Scratch)
	if err != nil {
		return "", ErrCapability
	}
	for parent := dir; ; parent = filepath.Dir(parent) {
		for _, name := range []string{".git", "HEAD"} {
			if _, err := os.Lstat(filepath.Join(parent, name)); !os.IsNotExist(err) {
				return "", ErrCapability
			}
		}
		if filepath.Dir(parent) == parent {
			break
		}
	}
	return filepath.Join(dir, stageName), nil
}

// Reconcile discards abandoned private staging after a crash. Only call
// under the controller's exclusive lock, before restarting the experiment.
// No state in the directory can ever be resumed as verified evidence.
func (c Codec) Reconcile(ctx context.Context) error {
	path, err := c.stage()
	if err != nil || ctx.Err() != nil {
		return failure(ctx, ErrCapability)
	}
	if err := os.RemoveAll(path); err != nil {
		return ErrCapability
	}
	if ctx.Err() != nil {
		return failure(ctx, ErrCanceled)
	}
	return nil
}

// Start with an empty bare database. Copy only the exact authorized objects,
// never refs, a worktree, an alternate or a pack from either repository.
func (c Codec) quarantine(ctx context.Context, format gitraw.ObjectFormat, seed objects, inputBytes int64, use func(database) error) (err error) {
	// Conservative logical reservation for loose objects, duplicated thin
	// bases, pack, index and per-file overhead before creating any files.
	reserve := inputBytes + int64(c.Limits.Objects)*256 + (1 << 20)
	for _, obj := range seed {
		reserve += 4*int64(len(obj.Data)) + 8192
	}
	if reserve > c.Limits.DiskBytes {
		return ErrLimit
	}
	path, err := c.stage()
	if err != nil || ctx.Err() != nil || os.Mkdir(path, 0700) != nil {
		return failure(ctx, ErrCapability)
	}
	defer func() {
		if os.RemoveAll(path) != nil {
			err = ErrCapability
		}
	}()
	db := database(path)
	if _, err = db.run(ctx, nil, 1024, "init", "--quiet", "--bare", "--template=", "--object-format="+string(format)); err != nil {
		return err
	}
	if len(seed) > 0 && c.Limits.SnapshotBytes > 0 {
		pack, err := ObjectPack(ctx, format, seed)
		if err != nil {
			return err
		}
		if _, err = db.run(ctx, bytes.NewReader(pack), 128, "index-pack", "--stdin", "--threads=1"); err != nil {
			return failure(ctx, ErrHistory)
		}
		return use(db)
	}
	for id, obj := range seed {
		out, err := db.run(ctx, bytes.NewReader(obj.Data), 128, "hash-object", "--no-filters", "-w", "-t", string(obj.Type), "--stdin")
		if err != nil || string(out) != id.String()+"\n" {
			return failure(ctx, ErrHistory)
		}
	}
	return use(db)
}
