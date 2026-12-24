package bundle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
)

// Proof must be authenticated as part of the controller's private state.
// It is neither a transferable certificate nor a substitute for the live
// policy, access keys or the signed external chain.
type Proof struct {
	Rules             string
	Source            Binding
	ObjectFormat      gitraw.ObjectFormat
	Base, Tip, Digest string
	Length            int64
	Operation         string
	Operations        []string
	Inventory         string
}

func (Proof) Format(w fmt.State, _ rune) { io.WriteString(w, "bundle.Proof") }

const proofRules = "scoped-audit/1/" + managedread.AuditRules

func (all objects) fingerprint() string {
	h := sha256.New()
	io.WriteString(h, "engram-scoped/verified-objects/v1\x00")
	ids := slices.SortedFunc(maps.Keys(all), func(a, b gitraw.OID) int { return strings.Compare(a.String(), b.String()) })
	for _, id := range ids {
		o := all[id]
		fmt.Fprintf(h, "%s %s %d\x00", id, o.Type, len(o.Data))
		h.Write(o.Data)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Receipt describes a verified incoming record.
func (v *Verified) Receipt() Proof {
	return Proof{proofRules, v.source, v.span.Format(), v.span.Base.String(), v.span.Tip.String(), v.span.Digest, v.span.Length,
		v.operation, slices.Sorted(maps.Keys(v.operations)), v.objects.fingerprint()}
}

// OutgoingReceipt is provisional until the exact signed candidate has
// been independently read back. Preserve all prior operation IDs.
func (v *Verified) OutgoingReceipt(source Binding, operation string, prev *Verified) (Proof, error) {
	if v == nil || v.operation != "" || !lowerHex(operation, 32) || !source.valid() || (prev == nil) == v.span.Base.Valid() {
		return Proof{}, ErrInvalid
	}
	p := v.Receipt()
	p.Source = source
	p.Operation = operation
	if prev != nil {
		if prev.span.Tip != v.span.Base || prev.source.Channel != source.Channel || prev.operations[operation] {
			return Proof{}, ErrHistory
		}
		p.Operations = slices.Collect(maps.Keys(prev.operations))
	}
	p.Operations = append(p.Operations, operation)
	slices.Sort(p.Operations)
	return p, nil
}

// Outdated reports a proof sealed under other validation rules. Resume always
// refuses it; a cold verification replaces it.
func (p Proof) Outdated() bool { return p.Rules != "" && p.Rules != proofRules }

// Resume uses only a sealed, controller-authenticated proof for this
// channel. Independently re-read and hash every reachable local object.
// Missing or altered data never qualifies for a prefix shortcut.
func (c Codec) Resume(ctx context.Context, root string, p Proof, source Binding) (*Verified, error) {
	l := c.Limits
	if !l.valid() || l.SnapshotBytes == 0 || p.Rules != proofRules || !source.valid() || p.Source != source ||
		!lowerHex(p.Digest, 64) || p.Length <= 0 || p.Length > l.PackageBytes || len(p.Operations) == 0 || (l.Records > 0 && len(p.Operations) > l.Records) {
		return nil, ErrInvalid
	}
	span := Range{Length: p.Length, Digest: p.Digest}
	var err error
	if span.Tip, err = gitraw.ParseOID(p.ObjectFormat, p.Tip); err != nil {
		return nil, ErrInvalid
	}
	if p.Base != "" {
		if span.Base, err = gitraw.ParseOID(p.ObjectFormat, p.Base); err != nil {
			return nil, ErrInvalid
		}
	}
	if !span.validIDs() {
		return nil, ErrInvalid
	}
	ops := map[string]bool{}
	for i, op := range p.Operations {
		if !lowerHex(op, 32) || i > 0 && op <= p.Operations[i-1] {
			return nil, ErrInvalid
		}
		ops[op] = true
	}
	if !ops[p.Operation] {
		return nil, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, l.Timeout)
	defer cancel()
	s := storage(ctx, l)
	var stamp [32]byte
	if s != nil {
		stamp = localDigest(ctx, root, p.ObjectFormat)
		if prior := s.local; prior != nil && prior.root == root && prior.tip == span.Tip && prior.inventory == p.Inventory &&
			stamp != ([32]byte{}) && prior.sum == stamp && ctx.Err() == nil {
			return &Verified{span: span, source: source, operation: p.Operation, operations: ops, objects: prior.all}, nil
		}
	}
	all, err := databaseGraph(ctx, database(root), span.Tip, nil, l, false)
	if err != nil {
		return nil, err
	}
	if all.fingerprint() != p.Inventory {
		return nil, ErrHistory
	}
	if s != nil && stamp != ([32]byte{}) && stamp == localDigest(ctx, root, p.ObjectFormat) {
		s.local = &localImage{root: root, sum: stamp, tip: span.Tip, inventory: p.Inventory, all: all}
	}
	if ctx.Err() != nil {
		return nil, failure(ctx, ErrCanceled)
	}
	return &Verified{span: span, source: source, operation: p.Operation, operations: ops, objects: all}, nil
}
