//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package offlinepull

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	line    *bundle.Line
}

func (c *inventory) ids() []gitraw.OID {
	if c.line != nil {
		return c.line.ObjectIDs()
	}
	return slices.Collect(maps.Keys(c.objects))
}
func (c *inventory) item(id gitraw.OID) gitraw.Object {
	if c.line != nil {
		return c.line.Object(id)
	}
	return c.objects[id]
}

// Bind every audited object to the verified target, including raw history
// and modes. In particular a SHA-1 object name alone cannot authorize reuse.
func (c *inventory) digest(t Target) [32]byte {
	h := sha256.New()
	fmt.Fprintf(h, "offlinepull/scoped-inventory/v1\x00%x\x00", t.binding())
	ids := c.ids()
	slices.SortFunc(ids, func(a, b gitraw.OID) int {
		return strings.Compare(a.String(), b.String())
	})
	for _, id := range ids {
		obj := c.item(id)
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
	if c.line != nil && c.line.ConfirmedLocal(ctx, repo) {
		return nil
	}
	compare := func(ids []gitraw.OID, missing *[]gitraw.OID) error {
		return repo.WithBatch(ctx, func(reader gitraw.Reader) error {
			b, ok := reader.(*gitraw.BatchReader)
			if !ok {
				return ErrAudit
			}
			var want gitraw.Object
			return b.ReadGroup(ctx, ids, func(id gitraw.OID) int64 {
				want = c.item(id)
				return int64(len(want.Data))
			}, func(id gitraw.OID, got gitraw.Object, absent bool) error {
				if absent && missing != nil {
					*missing = append(*missing, id)
					return nil
				}
				if absent || !same(got, want) {
					return ErrAudit
				}
				return nil
			})
		})
	}
	var missing []gitraw.OID
	var collect *[]gitraw.OID
	if importMissing {
		collect = &missing
	}
	if err := compare(c.ids(), collect); err != nil {
		return ErrAudit
	}
	if len(missing) == 0 {
		return nil
	}
	// All collisions were checked before the first write. Import only
	// missing frames in bounded groups, keeping references unchanged
	// until the entire installed graph has been independently re-read.
	batch := make(map[gitraw.OID]gitraw.Object)
	var size int64
	flush := func() error {
		if err := check(); err != nil {
			return err
		}
		pack, err := bundle.ObjectPack(ctx, repo.Format, batch)
		if err != nil {
			return ErrAudit
		}
		defer clear(pack)
		// Avoid a loose file per historical version after a long gap.
		// Keep ordinary tiny increments loose to avoid one pack per write.
		if c.line != nil && (len(missing) >= 256 || len(pack) > 8<<20) {
			id := hex.EncodeToString(pack[len(pack)-repo.Format.RawWidth():])
			out, err := git(ctx, repo.Root, pack, "index-pack", "--stdin", "--threads=1", "--no-rev-index")
			if err != nil || string(out) != "pack\t"+id+"\n" {
				return ErrUncertain
			}
			path := ".git/objects/pack/pack-" + id + ".pack"
			if out, err := git(ctx, repo.Root, nil, "index-pack", "--verify", "--threads=1", "--no-rev-index", path); err != nil || len(out) != 0 {
				return ErrUncertain
			}
		} else if out, err := git(ctx, repo.Root, pack, "unpack-objects", "-q"); err != nil || len(out) != 0 {
			return ErrUncertain
		}
		clear(batch)
		size = 0
		return nil
	}
	for _, id := range missing {
		obj := c.item(id)
		cost := int64(len(obj.Data)) + 256
		if len(batch) > 0 && (size+cost > 24<<20 || len(batch) >= c.left.Objects) {
			if err := flush(); err != nil {
				return ErrUncertain
			}
		}
		batch[id] = obj
		size += cost
	}
	if err := flush(); err != nil {
		return err
	}
	if err := compare(missing, nil); err != nil {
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
