//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package offlinepull

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/offlinepull/localrepo"
	"github.com/ontopix/engram/internal/gitraw"
)

// Collect only objects requested by the complete raw auditor. Each walk
// has exactly one source, with no fallback or unrelated enumeration.
type inventory struct {
	source  gitraw.Reader
	left    bundle.Limits
	objects map[gitraw.OID]gitraw.Object
}

// Bind every audited object to the verified target, including raw history
// and modes. In particular a SHA-1 object name alone cannot authorize reuse.
func (c *inventory) digest(t Target) [32]byte {
	h := sha256.New()
	fmt.Fprintf(h, "offlinepull/scoped-inventory/v1\x00%x\x00", t.binding())
	ids := slices.SortedFunc(maps.Keys(c.objects), func(a, b gitraw.OID) int {
		return strings.Compare(a.String(), b.String())
	})
	for _, id := range ids {
		obj := c.objects[id]
		fmt.Fprintf(h, "%s %s %d\x00", id, obj.Type, len(obj.Data))
		h.Write(obj.Data)
	}
	return [32]byte(h.Sum(nil))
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
	err := repo.WithBatch(ctx, func(reader gitraw.Reader) error {
		for id, want := range c.objects {
			got, err := reader.ReadObject(ctx, id)
			if importMissing && errors.Is(err, gitraw.ErrMissingObject) {
				missing = append(missing, want)
				continue
			}
			if err != nil || !same(got, want) {
				return ErrAudit
			}
		}
		return nil
	})
	if err != nil {
		return ErrAudit
	}
	if len(missing) == 0 {
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	batch := make(map[gitraw.OID]gitraw.Object, len(missing))
	for _, obj := range missing {
		batch[obj.OID] = obj
	}
	pack, err := bundle.ObjectPack(ctx, repo.Format, batch)
	if err != nil {
		return ErrAudit
	}
	if out, err := git(ctx, repo.Root, pack, "unpack-objects", "-q"); err != nil || len(out) != 0 {
		return ErrUncertain
	}
	if err = repo.WithBatch(ctx, func(reader gitraw.Reader) error {
		for _, obj := range missing {
			got, err := reader.ReadObject(ctx, obj.OID)
			if err != nil || !same(got, obj) {
				return ErrUncertain
			}
		}
		return nil
	}); err != nil {
		return ErrUncertain
	}
	return nil
}

const systemGit = localrepo.Git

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
