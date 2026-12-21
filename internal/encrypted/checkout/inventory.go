package checkout

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/gitraw"
)

// The sole production reader is a received *bundle.Verified. Account for
// repeated projections as well as unique objects, including ancestors.
type capture struct {
	reader    gitraw.Reader
	remaining bundle.Limits
	objects   map[gitraw.OID]gitraw.Object
}

func (c *capture) ReadObject(ctx context.Context, id gitraw.OID) (gitraw.Object, error) {
	if ctx.Err() != nil {
		return gitraw.Object{}, failure(ctx, ErrCanceled)
	}
	l := &c.remaining
	if l.Reads <= 0 {
		return gitraw.Object{}, ErrLimit
	}
	l.Reads--
	obj, ok := c.objects[id]
	if !ok {
		if len(c.objects) >= l.Objects {
			return gitraw.Object{}, ErrLimit
		}
		var err error
		obj, err = c.reader.ReadObject(ctx, id)
		if err != nil || obj.OID != id {
			return gitraw.Object{}, failure(ctx, ErrInvalid)
		}
		c.objects[id] = obj
	}
	n := int64(len(obj.Data))
	if n > l.ObjectBytes || n > l.ExpandedBytes {
		return gitraw.Object{}, ErrLimit
	}
	l.ExpandedBytes -= n
	if obj.Type == gitraw.TypeCommit {
		if l.Commits <= 0 {
			return gitraw.Object{}, ErrLimit
		}
		l.Commits--
	}
	return obj, nil
}

type entry struct {
	dir, exact bool
	mode       os.FileMode
	data       []byte
	content    [32]byte
	id         gitraw.OID
}

type inventoryPlan struct {
	objects     map[gitraw.OID]gitraw.Object
	entries     map[string]entry // closed allowlist, including .git
	line        []gitraw.OID
	tip         gitraw.OID
	reserve     int64
	packReserve int64
	packed      bool
}

func inventory(ctx context.Context, reader gitraw.Reader, span bundle.Range, limits bundle.Limits) (*inventoryPlan, error) {
	return inventoryLayout(ctx, reader, span, limits, false)
}

func inventoryLayout(ctx context.Context, reader gitraw.Reader, span bundle.Range, limits bundle.Limits, packed bool) (*inventoryPlan, error) {
	if limits.SnapshotBytes > 0 {
		objects, line, err := bundle.InspectLine(ctx, reader, span.Tip, limits)
		if errors.Is(err, bundle.ErrLimit) {
			return nil, ErrLimit
		}
		if err != nil || len(line) == 0 {
			return nil, failure(ctx, ErrInvalid)
		}
		if span.Base.Valid() && !slices.Contains(line[:len(line)-1], span.Base) {
			return nil, ErrInvalid
		}
		p := &inventoryPlan{packed: packed, objects: objects, entries: make(map[string]entry), line: line, tip: span.Tip}
		return p.plan(ctx, limits)
	}
	c := &capture{reader: reader, remaining: limits, objects: make(map[gitraw.OID]gitraw.Object)}
	raw, err := gitraw.AuditLineage(ctx, c, span.Tip)
	if errors.Is(err, ErrLimit) {
		return nil, ErrLimit
	}
	if err != nil || !raw.Complete || len(raw.Findings) != 0 || len(raw.Commits) == 0 {
		return nil, failure(ctx, ErrInvalid)
	}
	p := &inventoryPlan{objects: c.objects, entries: make(map[string]entry), tip: span.Tip}
	base := span.Base == (gitraw.OID{})
	for i, commit := range raw.Commits {
		if commit.ID == span.Base && i < len(raw.Commits)-1 {
			base = true
		}
		p.line = append(p.line, commit.ID)
	}
	if !base {
		return nil, ErrInvalid
	}
	return p.plan(ctx, limits)
}
func (p *inventoryPlan) plan(ctx context.Context, limits bundle.Limits) (*inventoryPlan, error) {
	// Reserve object expansion, indexes, fanout and file overhead
	// before any plaintext is written. The host enforces physical quotas.
	p.reserve = 4 << 20
	for id, obj := range p.objects {
		if p.packed {
			// A full object, its pack frame and index entry. Directory and
			// per-pack overhead fit in the fixed reserve above.
			cost := 2*int64(len(obj.Data)) + 256
			p.reserve += cost
			p.packReserve += cost
			continue
		}
		p.reserve += int64(len(obj.Data))*2 + 16384
		dir := ".git/objects/" + id.String()[:2]
		p.entries[dir] = entry{dir: true}
		p.entries[dir+"/"+id.String()[2:]] = entry{}
	}
	tip, err := gitraw.ParseCommit(p.tip.Format(), p.objects[p.tip].Data)
	if err != nil {
		return nil, ErrInvalid
	}
	if err := p.tree(ctx, ".", tip.Tree, 0); err != nil {
		return nil, err
	}
	left := p.reserve
	if p.packed && bundle.HistoryCapacity(ctx, limits).Bytes > limits.ExpandedBytes {
		left -= p.packReserve
	}
	if left > min(limits.DiskBytes, maxDisk) {
		return nil, ErrLimit
	}
	return p, nil
}

func (p *inventoryPlan) tree(ctx context.Context, dir string, id gitraw.OID, depth int) error {
	if depth > maxDepth || len(p.entries) >= maxEntries {
		return ErrLimit
	}
	obj := p.objects[id]
	entries, err := gitraw.ParseTree(id.Format(), obj.Data)
	if err != nil || obj.Type != gitraw.TypeTree || len(entries) == 0 {
		// An empty subtree cannot round-trip through a file index.
		return ErrInvalid
	}
	p.entries[dir] = entry{dir: true}
	p.reserve += 8192
	for _, e := range entries {
		if ctx.Err() != nil {
			return failure(ctx, ErrCanceled)
		}
		component := string(e.Name)
		if component == "." || component == ".." || strings.EqualFold(component, ".git") || !utf8.ValidString(component) {
			return ErrInvalid
		}
		name := filepath.Join(dir, component)
		if len(name) > 1024 || len(p.entries) >= maxEntries {
			return ErrLimit
		}
		if e.Mode.IsDirectory() {
			if err := p.tree(ctx, name, e.OID, depth+1); err != nil {
				return err
			}
			continue
		}
		blob := p.objects[e.OID]
		if !e.Mode.IsRegular() || blob.Type != gitraw.TypeBlob {
			return ErrInvalid
		}
		mode := os.FileMode(0644)
		if e.Mode == gitraw.ModeExecutable {
			mode = 0755
		}
		p.entries[name] = entry{mode: mode, id: e.OID, data: blob.Data, exact: true}
		p.reserve += int64(len(blob.Data)) + 8192
	}
	return nil
}
