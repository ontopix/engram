//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package datajournal

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

// Span owns the complete bundle.Range projection. gitraw.OID has private
// fields, so persisting a Range directly would discard both Git identities.
type Span struct {
	Format, Base, Tip string
	Length            int64
	Digest            string
}

func RangeOf(r bundle.Range) (Span, error) {
	s := Span{string(r.Format()), r.Base.String(), r.Tip.String(), r.Length, r.Digest}
	if r.Base.Format() != r.Format() || !s.valid() {
		return Span{}, ErrInvalid
	}
	return s, nil
}

func (s Span) valid() bool {
	return oid(s.Format, s.Base) && oid(s.Format, s.Tip) && s.Tip != s.Base &&
		s.Length > 0 && s.Length <= wire.MaxParts*wire.PartBytes && hashes(s.Digest)
}

// Child binds both predecessor links and the complete signed child to its
// authenticated private D header and range. Only a read-back can report a
// competing administrative freeze, with no data fields.
type Child struct {
	Parent, Previous  string
	Head              evidence.Checkpoint
	Operation, Writer string
	Range             Span
}

// DataChild projects one locally verified envelope. The host must already
// have authenticated the signer and opened and audited THIS encrypted record
// via bundle.Verify. Neither parsing nor a digest establishes those facts.
func DataChild(parent evidence.Checkpoint, envelope outergit.Envelope, writer string, data *bundle.Verified) (Child, error) {
	if !live(parent.Binding, parent) || data == nil || envelope.Kind != outergit.Data {
		return Child{}, ErrInvalid
	}
	span, err := RangeOf(data.Range())
	if err != nil {
		return Child{}, err
	}
	r, err := wire.ParseRecord(envelope.Record)
	if err != nil || r.Kind != wire.Data || r.Channel != parent.Channel || r.Outer != parent.Outer ||
		r.Ref != parent.Ref || len(r.Files) != len(envelope.Payloads) {
		return Child{}, ErrInvalid
	}
	for _, f := range r.Files {
		raw := envelope.Payloads[f.Path]
		if int64(len(raw)) != f.Size {
			return Child{}, ErrInvalid
		}
		digest := sha256.Sum256(raw)
		if hex.EncodeToString(digest[:]) != f.SHA256 {
			return Child{}, ErrInvalid
		}
	}
	record, err := wire.RecordID(envelope.Record, envelope.Signature)
	if err != nil {
		return Child{}, ErrInvalid
	}
	commit, err := outergit.CommitID(gitraw.ObjectFormat(parent.Outer), parent.Commit, envelope)
	if err != nil {
		return Child{}, ErrInvalid
	}
	h := evidence.Checkpoint{Binding: parent.Binding, Sequence: r.Sequence, Revision: r.Revision, Epoch: r.Epoch,
		Policy: r.Policy, Record: record, Commit: commit, Tip: span.Tip}
	c := Child{Parent: r.Parent, Previous: r.Previous, Head: h, Operation: data.OperationID(), Writer: writer, Range: span}
	if !c.dataAfter(parent) {
		return Child{}, ErrInvalid
	}
	return c, nil
}

func (c Child) follows(p evidence.Checkpoint) bool {
	h := c.Head
	return c.Parent == p.Commit && c.Previous == p.Record && h.Binding == p.Binding &&
		h.Sequence > p.Sequence && h.Sequence-1 == p.Sequence &&
		h.Policy == p.Policy && h.Epoch == p.Epoch && h.Revision == p.Revision &&
		oid(p.Outer, h.Commit) && h.Commit != p.Commit && hashes(h.Record) &&
		h.Record != p.Record && h.Record != p.Policy
}

func (c Child) dataAfter(p evidence.Checkpoint) bool {
	return c.follows(p) && live(p.Binding, c.Head) && id(c.Operation, 32) &&
		hashes(c.Writer) && c.Writer != p.Root && c.Range.valid() && c.Range.Format == p.Inner &&
		c.Range.Base == p.Tip && c.Range.Tip == c.Head.Tip
}

func live(b evidence.Binding, h evidence.Checkpoint) bool {
	return h.Binding == b && h.Target == "" && h.Deadline == 0 &&
		h.Sequence >= 3 && h.Revision <= (h.Sequence-1)/2 && h.Revision >= h.Epoch &&
		h.Epoch >= 1 && h.Epoch <= wire.MaxEpoch && (h.Record != h.Policy || h.Revision > 1) &&
		oid(b.Outer, h.Commit) && oid(b.Inner, h.Tip) && hashes(h.Record, h.Policy)
}

// compatible rejects contradictions visible in two live checkpoints. Each
// policy revision needs at least two positions. Only D can advance the tip.
// The caller still has to verify ancestry through every intermediate record.
func compatible(from, to evidence.Checkpoint) bool {
	if to == from {
		return true
	}
	if to.Binding != from.Binding || to.Sequence <= from.Sequence ||
		to.Commit == from.Commit || to.Record == from.Record || to.Record == from.Policy ||
		to.Revision < from.Revision || to.Epoch < from.Epoch {
		return false
	}
	revisions := to.Revision - from.Revision
	if revisions == 0 {
		return to.Policy == from.Policy && to.Epoch == from.Epoch && to.Tip != from.Tip
	}
	if to.Policy == from.Policy || to.Epoch-from.Epoch > revisions || revisions > (to.Sequence-from.Sequence)/2 {
		return false
	}
	if to.Sequence-from.Sequence == 2*revisions {
		return to.Record == to.Policy && to.Tip == from.Tip
	}
	return to.Record == to.Policy || to.Tip != from.Tip
}

func (p Pin) valid() bool {
	return id(p.Channel, 32) && hashes(p.Root, p.Destination, p.Checkout) &&
		ref(p.Ref) && ref(p.Branch) && (p.Outer == "sha1" || p.Outer == "sha256") &&
		(p.Inner == "sha1" || p.Inner == "sha256")
}

func id(s string, n int) bool {
	if n == 0 || len(s) != n {
		return false
	}
	nonzero := false
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
		nonzero = nonzero || c != '0'
	}
	return nonzero
}

func hashes(fields ...string) bool {
	for _, s := range fields {
		if !id(s, 64) {
			return false
		}
	}
	return true
}

func oid(format, s string) bool { return id(s, gitraw.ObjectFormat(format).HexWidth()) }

// The conservative ASCII branch subset used by the private evidence adapter.
func ref(s string) bool {
	if len(s) > wire.MaxRefBytes || !strings.HasPrefix(s, "refs/heads/") {
		return false
	}
	for part := range strings.SplitSeq(s, "/") {
		if part == "" || part[0] == '.' || strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") || strings.Contains(part, "..") {
			return false
		}
		for _, c := range part {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
				return false
			}
		}
	}
	return true
}
