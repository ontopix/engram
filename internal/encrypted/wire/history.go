package wire

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"math"
)

// Commit is the result of the outer Git adapter's raw commit and tree checks.
// The adapter must supply the entire ancestry of the exact pinned ref, oldest
// first, preserving the actual parent (empty only at genesis), and all payloads
// in bytewise path order. Record and Signature are separate, mandatory blobs.
type Commit struct {
	OID, Parent       string
	Record, Signature []byte
	Payloads          []Blob
}

// Blob is read once to EOF. Adapters should provide bounded, context-aware
// readers over quarantined objects. In-memory fixtures can use bytes.NewReader.
type Blob struct {
	Path string
	Body io.Reader
}

// Limits are mandatory local budgets, in addition to the profile limits.
// Bytes counts the uncompressed record, signature and payload bytes in total.
type Limits struct {
	Records, Bytes int64
}

// Head is a public structural observation. PolicyID and DataID name the last
// policy and data records even when the head is a pending authorization. A
// non-frozen structural observation alone never establishes a live base.
type Head struct {
	OID, ID, PolicyID, DataID string
	Sequence, Revision, Epoch int64
	Frozen, RotationRequired  bool
	Target                    string
	Deadline                  int64
}

// History holds a structurally valid chain with untrusted signatures.
// No payload or caller-owned byte slice is retained.
type History struct {
	head    Head
	entries []entry
}

func (h *History) Head() Head { return h.head }

type entry struct {
	oid, id        string
	record         Record
	raw, signature []byte
}

// Inspect checks the entire public chain, including exact payload lengths and
// digests. It never consults a clock or authenticates a key. On any failure
// it returns no prefix. P1 is never a valid tip, even if signed.
func Inspect(ctx context.Context, pin Binding, limits Limits, commits []Commit) (*History, error) {
	scan, err := newChainScan(pin, limits)
	if err != nil {
		return nil, err
	}
	if int64(len(commits)) > limits.Records {
		return nil, ErrLimit
	}
	h := new(History)
	for _, c := range commits {
		e, err := scan.step(ctx, c)
		if err != nil {
			return nil, err
		}
		h.entries = append(h.entries, e)
	}
	if err := scan.finish(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h.head = scan.head
	return h, nil
}

// chainScan is the shared public state machine. Only Inspect retains entries.
// The caller must discard the scan on its first error.
type chainScan struct {
	pin       Binding
	remaining Limits
	head      Head
	retired   map[string]bool
	seen      map[string]bool
}

func newChainScan(pin Binding, limits Limits) (*chainScan, error) {
	if !pin.valid() {
		return nil, ErrBinding
	}
	if limits.Records < 1 || limits.Bytes < 1 {
		return nil, ErrLimit
	}
	return &chainScan{
		pin: pin, remaining: limits,
		retired: make(map[string]bool), seen: make(map[string]bool),
	}, nil
}

func (s *chainScan) step(ctx context.Context, c Commit) (entry, error) {
	if err := ctx.Err(); err != nil {
		return entry{}, err
	}
	if s.remaining.Records == 0 {
		return entry{}, ErrLimit
	}
	s.remaining.Records--
	if len(c.Signature) != ed25519.SignatureSize {
		return entry{}, ErrSignature
	}
	if len(c.Record) > MaxRecordBytes || int64(len(c.Record)+len(c.Signature)) > s.remaining.Bytes {
		return entry{}, ErrLimit
	}
	s.remaining.Bytes -= int64(len(c.Record) + len(c.Signature))
	e := entry{oid: c.OID, raw: bytes.Clone(c.Record), signature: bytes.Clone(c.Signature)}
	r, err := ParseRecord(e.raw)
	if err != nil {
		return entry{}, err
	}
	if r.Binding != s.pin {
		return entry{}, ErrBinding
	}
	if !oid(s.pin.Outer, c.OID) || s.seen[c.OID] || c.Parent != r.Parent ||
		r.Parent != s.head.OID || r.Previous != s.head.ID || r.Sequence != s.head.Sequence+1 {
		return entry{}, ErrLink
	}
	e.record = r
	e.id = recordID(e.raw, e.signature)
	if err := s.head.advance(e, s.retired); err != nil {
		return entry{}, err
	}
	if len(c.Payloads) != len(r.Files) {
		return entry{}, ErrFiles
	}
	for i, f := range r.Files {
		if f.Size > s.remaining.Bytes {
			return entry{}, ErrLimit
		}
		s.remaining.Bytes -= f.Size
		if err := checkBlob(ctx, c.Payloads[i], f); err != nil {
			return entry{}, err
		}
	}
	s.seen[c.OID] = true
	return e, nil
}

func (s *chainScan) finish() error {
	if s.head.Sequence == 0 || s.head.Sequence == 2 {
		return ErrTransition
	}
	return nil
}

// advance operates on private scratch state only. The first three positions
// are fixed. In particular A1 cannot be replaced and P1 cannot be followed
// by another administrative record.
func (h *Head) advance(e entry, retired map[string]bool) error {
	r := e.record
	if r.Policy != h.PolicyID {
		return ErrLink
	}
	if (r.Sequence == 1 && r.Kind != Authorize) ||
		(r.Sequence == 2 && r.Kind != Policy) || (r.Sequence == 3 && r.Kind != Data) {
		return ErrTransition
	}
	if r.Kind != Policy && (r.Revision != h.Revision || r.Epoch != h.Epoch) {
		return ErrTransition
	}
	switch r.Kind {
	case Authorize:
		if retired[r.Target] || r.Target == h.Target {
			return ErrTarget
		}
		if h.Frozen {
			retired[h.Target] = true
			h.RotationRequired = true
		}
		h.Frozen, h.Target, h.Deadline = true, r.Target, r.Deadline
	case Policy:
		if !h.Frozen || h.Revision == math.MaxInt64 || r.Revision != h.Revision+1 ||
			(r.Epoch != h.Epoch && r.Epoch != h.Epoch+1) ||
			(h.RotationRequired && r.Epoch != h.Epoch+1) {
			return ErrTransition
		}
		if target(r.Files) != h.Target {
			return ErrTarget
		}
		h.PolicyID, h.Revision, h.Epoch = e.id, r.Revision, r.Epoch
		h.Frozen, h.RotationRequired, h.Target, h.Deadline = false, false, "", 0
	case Data:
		if h.Frozen || h.PolicyID == "" {
			return ErrTransition
		}
		h.DataID = e.id
	default:
		return ErrTransition
	}
	h.OID, h.ID, h.Sequence = e.oid, e.id, r.Sequence
	return nil
}

// checkBlob bounds even an unending reader by the validated length plus
// one byte. Reject short files, trailing bytes, stalled readers and any
// failure other than EOF, including an error accompanying the final bytes.
func checkBlob(ctx context.Context, b Blob, f File) error {
	if b.Path != f.Path || b.Body == nil {
		return ErrFiles
	}
	h := sha256.New()
	buf := make([]byte, min(f.Size+1, 32<<10))
	remaining := f.Size
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := b.Body.Read(buf[:min(int64(len(buf)), remaining+1)])
		if n < 0 || n > len(buf) || int64(n) > remaining || (n == 0 && err == nil) {
			return ErrFiles
		}
		h.Write(buf[:n])
		remaining -= int64(n)
		if err == io.EOF {
			if remaining != 0 || hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
				return ErrFiles
			}
			return nil
		}
		if err != nil {
			return ErrFiles
		}
	}
}
