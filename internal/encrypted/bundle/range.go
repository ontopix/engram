package bundle

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
)

const syntheticRef = "refs/heads/engram"

func (r Range) validIDs() bool {
	return r.Tip.Valid() && (r.Base == (gitraw.OID{}) ||
		r.Base.Valid() && r.Base.Format() == r.Tip.Format() && r.Base != r.Tip)
}

func (r Range) preamble() string {
	return "# v3 git bundle\n@object-format=" + string(r.Tip.Format()) + "\n"
}

func (r Range) advertisement() string {
	return r.Tip.String() + " " + syntheticRef + "\n\n"
}

// The prerequisite comment is opaque Git data. Keep it byte-for-byte,
// including non-ASCII bytes, without interpreting it as profile text.
func (r Range) pack(raw []byte) ([]byte, error) {
	if !r.validIDs() || r.Length != int64(len(raw)) || r.Digest != digest(raw) {
		return nil, ErrInvalid
	}
	tail, ok := bytes.CutPrefix(raw, []byte(r.preamble()))
	if !ok {
		return nil, ErrInvalid
	}
	if r.Base.Valid() {
		line, rest, found := bytes.Cut(tail, []byte{'\n'})
		if !found || !bytes.HasPrefix(line, []byte("-"+r.Base.String()+" ")) || bytes.IndexByte(line, 0) >= 0 {
			return nil, ErrInvalid
		}
		tail = rest
	}
	pack, ok := bytes.CutPrefix(tail, []byte(r.advertisement()))
	if !ok || !bytes.HasPrefix(pack, []byte("PACK")) {
		return nil, ErrInvalid
	}
	return pack, nil
}

// Export pins the accepted tip, audits the entire history and presentation,
// then round-trips the exact bundle bytes before returning anything sealable.
// An empty base is permitted only for an initial full package.
func (c Codec) Export(ctx context.Context, root string, base, tip gitraw.OID) (*Verified, error) {
	return c.export(ctx, root, base, tip, nil)
}

// ExportAfter validates every new transition against an independently
// verified base. Check its local bytes again before using that evidence.
func (c Codec) ExportAfter(ctx context.Context, root string, previous *Verified, tip gitraw.OID) (*Verified, error) {
	if previous == nil || previous.operation == "" || len(previous.objects) == 0 || c.Limits.SnapshotBytes == 0 {
		return nil, ErrInvalid
	}
	return c.export(ctx, root, previous.span.Tip, tip, previous.objects)
}

func (c Codec) export(ctx context.Context, root string, base, tip gitraw.OID, verified objects) (*Verified, error) {
	if !c.Limits.valid() {
		return nil, ErrCapability
	}
	ctx, cancel := context.WithTimeout(ctx, c.Limits.Timeout)
	defer cancel()
	span := Range{Base: base, Tip: tip}
	if !span.validIDs() {
		return nil, ErrHistory
	}
	store, err := accepted(ctx, root, tip)
	if err != nil {
		return nil, err
	}
	repo := store.Repository()
	var all, prefix objects
	if verified != nil {
		all, prefix, err = streamAudit(ctx, database(repo.Root), span, c.Limits, verified, true)
	} else {
		all, prefix, err = audit(ctx, database(repo.Root), span, c.Limits)
	}
	if err != nil {
		return nil, err
	}
	return c.assemble(ctx, store, tip, span, all, prefix)
}

// The accepted checkout must stay at head even when a data worker is
// sealing a shorter, independently audited prefix of its accepted queue.
func (c Codec) assemble(ctx context.Context, store *managedread.Store, head gitraw.OID, span Range, all, prefix objects) (*Verified, error) {
	repo := store.Repository()
	// The range audit above covered all transitions. Check the actual
	// local presentation with its own start/end observations.
	evidence, err := store.InspectAcceptedState(ctx)
	if err != nil || evidence.Tip != head || evidence.Validation.Status != checker.StatusComplete || evidence.Validation.HasErrors() {
		return nil, failure(ctx, ErrHistory)
	}
	if len(all)-len(prefix) > c.Limits.Objects {
		return nil, ErrLimit
	}
	left := c.Limits.ExpandedBytes
	delta := make(objects)
	for id, obj := range all {
		if _, old := prefix[id]; !old {
			left -= int64(len(obj.Data))
			if left < 0 {
				return nil, ErrLimit
			}
			delta[id] = obj
		}
	}
	var raw []byte
	err = c.quarantine(ctx, span.Format(), delta, 0, func(db database) error {
		var err error
		raw, err = c.encode(ctx, db, span, delta)
		return err
	})
	if err != nil {
		return nil, err
	}
	span.Length = int64(len(raw))
	span.Digest = digest(raw)
	recovered, err := c.reconstruct(ctx, span, raw, prefix)
	if err != nil {
		return nil, err
	}
	if len(all) != len(recovered) {
		return nil, ErrHistory
	}
	for id, obj := range all {
		if !same(obj, recovered[id]) {
			return nil, ErrHistory
		}
	}
	final, err := accepted(ctx, repo.Root, head)
	if err != nil || final.Repository().HeadRef != repo.HeadRef || final.Repository().CommonGitDir != repo.CommonGitDir {
		return nil, failure(ctx, ErrHistory)
	}
	return &Verified{span: span, raw: raw, objects: recovered}, nil
}

// Explicit object input avoids revision-walk heuristics, in particular
// when a blob from an older ancestor is reintroduced after deletion. The
// synthetic ref exists only in the advertisement, never in either refdb.
func (c Codec) encode(ctx context.Context, db database, span Range, delta objects) ([]byte, error) {
	ids := make([]string, 0, len(delta))
	for id := range delta {
		ids = append(ids, id.String())
	}
	slices.Sort(ids)
	header := span.preamble()
	if span.Base.Valid() {
		header += "-" + span.Base.String() + " engram\n"
	}
	header += span.advertisement()
	limit := c.Limits.PackageBytes - int64(len(header))
	if limit <= 0 {
		return nil, ErrLimit
	}
	in := strings.NewReader(strings.Join(ids, "\n") + "\n")
	pack, err := db.run(ctx, in, limit, "pack-objects", "--stdout", "--threads=1", "--delta-base-offset", "--no-reuse-delta", "--no-reuse-object")
	if err != nil {
		return nil, err
	}
	return append([]byte(header), pack...), nil
}

// Verify imports one authenticated data record in isolation. Previous is
// the last verified data record of this channel, nil at genesis. A nil
// local reader means there is no local destination (fresh acquisition).
// Verification grants no authority to install or publish a prefix.
func (c Codec) Verify(ctx context.Context, p *Opened, previous *Verified, local gitraw.Reader) (*Verified, error) {
	if !c.Limits.valid() {
		return nil, ErrCapability
	}
	ctx, cancel := context.WithTimeout(ctx, c.Limits.Timeout)
	defer cancel()
	if p == nil || p.cipherBytes <= 0 || !p.binding.valid() || !lowerHex(p.operation, 32) {
		return nil, ErrInvalid
	}
	if p.cipherBytes > c.Limits.PackageBytes {
		return nil, ErrLimit
	}
	var prefix objects
	ops := make(map[string]bool)
	if previous == nil {
		if p.span.Base.Valid() {
			return nil, ErrHistory
		}
	} else {
		if previous.source.Channel != p.binding.Channel || previous.span.Tip != p.span.Base ||
			previous.operations[p.operation] || len(previous.objects) == 0 {
			return nil, ErrHistory
		}
		if c.Limits.Records > 0 && len(previous.operations) >= c.Limits.Records {
			return nil, ErrLimit
		}
		prefix = previous.objects
		maps.Copy(ops, previous.operations)
	}
	ops[p.operation] = true
	all, err := c.reconstruct(ctx, p.span, p.raw, prefix)
	if err != nil {
		return nil, err
	}
	if err := all.compare(ctx, local); err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, failure(ctx, ErrCanceled)
	}
	return &Verified{
		span: p.span, raw: p.raw, objects: all, source: p.binding,
		operation: p.operation, operations: ops, cipherBytes: p.cipherBytes,
	}, nil
}

func (c Codec) reconstruct(ctx context.Context, span Range, raw []byte, prefix objects) (objects, error) {
	l := c.Limits
	if int64(len(raw)) > l.PackageBytes || len(prefix) >= HistoryCapacity(ctx, l).Objects {
		return nil, ErrLimit
	}
	pack, err := span.pack(raw)
	if err != nil {
		return nil, err
	}
	format := span.Tip.Format()
	// Inspect each packet against its own budget. A verified prefix is
	// already charged to this invocation's private history storage.
	if storage(ctx, l) == nil {
		l.Objects -= len(prefix)
		for _, obj := range prefix {
			if int64(len(obj.Data)) > l.ObjectBytes {
				return nil, ErrLimit
			}
			l.ExpandedBytes -= int64(len(obj.Data))
		}
		if l.ExpandedBytes <= 0 {
			return nil, ErrLimit
		}
	}
	inv, err := inspect(ctx, pack, format, l)
	if err != nil {
		return nil, err
	}
	var all objects
	seed := prefix
	if c.Limits.SnapshotBytes > 0 {
		// Supply exactly the named, independently verified external bases.
		// Never hydrate an entire large prefix to repair one thin delta.
		seed = make(objects)
		for id := range inv.refs {
			if obj, ok := prefix[id]; ok {
				seed[id] = obj
			}
		}
	}
	err = c.quarantine(ctx, format, seed, int64(len(pack)), func(db database) error {
		sent, err := inv.index(ctx, db, pack, format, prefix)
		if err != nil {
			return err
		}
		var got, base objects
		if c.Limits.SnapshotBytes > 0 {
			got, base, err = streamAudit(ctx, db, span, c.Limits, prefix, false)
		} else {
			got, base, err = audit(ctx, db, span, c.Limits)
		}
		if err != nil {
			return err
		}
		if len(base) != len(prefix) || len(got) != len(prefix)+len(sent) {
			return ErrHistory
		}
		for id, obj := range prefix {
			if !same(obj, base[id]) {
				return ErrHistory
			}
		}
		for id := range sent {
			if _, ok := got[id]; !ok {
				return ErrHistory
			}
		}
		all = got
		return nil
	})
	if err != nil {
		return nil, err
	}
	return all, nil
}
