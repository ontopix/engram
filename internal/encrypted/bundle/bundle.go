// Package bundle experiments with the private data boundary of
// engram-encrypted-git/v1-draft.2. It operates on synthetic inputs only.
// It has no provider, authority, persistent store or promotion operation.
//
// The controller verifies the outer chain, policy and writer first. It
// opens each signed part list once, then passes the previous verified
// data range to Verify. Policy records never advance that pointer.
// Each operation holds bounded private buffers in memory. Durable custody
// of the original ciphertext and the ordered manifest belongs to the
// controller, as do process quotas, locks and the final installation audit.
package bundle

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"time"

	"github.com/ontopix/engram/internal/gitraw"
)

// Error deliberately carries no underlying diagnostic, input, path or ID.
type Error string

func (e Error) Error() string { return string(e) }

const (
	ErrCapability     Error = "bundle: unavailable capability"
	ErrLimit          Error = "bundle: local budget exhausted"
	ErrInvalid        Error = "bundle: invalid package"
	ErrHistory        Error = "bundle: invalid lineage"
	ErrAuthentication Error = "bundle: authentication failed"
	ErrCanceled       Error = "bundle: operation canceled"
)

const (
	partBytes  = 32 << 20
	maxParts   = 32
	maxPackage = maxParts * partBytes
	maxHeader  = 4096
)

// Limits are mandatory. ExpandedBytes also bounds repeated reads during
// projection (a small Git tree can expand many times across snapshots).
// DiskBytes reserves space for the private pack, index and loose bases.
type Limits struct {
	PackageBytes, ObjectBytes, ExpandedBytes, DiskBytes int64
	Objects, Reads, Commits, Records                    int
	Timeout                                             time.Duration
	// A nonzero value enables rolling validation. ExpandedBytes bounds
	// unique resident objects, SnapshotBytes bounds every projection,
	// including repeated references. Zero preserves the draft.2 budget.
	SnapshotBytes int64
}

// ScopedLimits separates the cost of the retained Git closure from the
// cost of walking a single tree. The deadline bounds the complete range.
func ScopedLimits() Limits {
	l := SyntheticLimits()
	l.SnapshotBytes = l.ExpandedBytes
	// Scoped receipts retain every unique operation ID. There is no
	// separate publication counter. Every operation must add a commit.
	l.Commits, l.Objects, l.Records = 65536, 65536, 0
	l.Timeout = 5 * time.Minute
	return l
}

// SyntheticLimits deliberately restricts the in-memory experiment. Hosts
// must also isolate the process and enforce OS resource quotas before use.
func SyntheticLimits() Limits {
	return Limits{
		PackageBytes: 64 << 20, ObjectBytes: 16 << 20,
		ExpandedBytes: 128 << 20, DiskBytes: 768 << 20,
		Objects: 10000, Reads: 100000, Commits: 1000, Records: 1000,
		Timeout: time.Minute,
	}
}

func (l Limits) valid() bool {
	return l.SnapshotBytes >= 0 && l.SnapshotBytes <= l.ExpandedBytes &&
		l.PackageBytes > 0 && l.PackageBytes <= maxPackage &&
		l.ObjectBytes > 0 && l.ObjectBytes <= maxPackage && l.ObjectBytes <= l.ExpandedBytes &&
		l.Objects > 0 && l.Objects <= 1_000_000 && l.Reads > 0 && l.Reads <= 10_000_000 &&
		l.Commits > 0 && l.Commits <= l.Objects && ((l.Records > 0 && l.Records <= 1_000_000) || (l.Records == 0 && l.SnapshotBytes > 0)) &&
		l.DiskBytes > 0 && l.Timeout > 0
}

// Codec needs a controller-owned, exclusive 0700 scratch directory outside
// both repositories. The caller serializes access, including crash recovery.
type Codec struct {
	Scratch string
	Limits  Limits
}

// Range is private inventory information. A zero Base denotes the full
// bundle. Format is carried by the OIDs. Length and Digest cover the exact
// original Git bundle, including any prerequisite comment.
type Range struct {
	Base, Tip gitraw.OID
	Length    int64
	Digest    string
}

func (r Range) Format() gitraw.ObjectFormat { return r.Tip.Format() }

// Verified is immutable private evidence for one range and its complete
// reconstructed lineage. It is never a checkout or an accepted ref.
type Verified struct {
	span        Range
	raw         []byte
	objects     objects
	source      Binding
	operation   string
	operations  map[string]bool
	cipherBytes int64
}

func (v *Verified) Range() Range { return v.span }

// OperationID returns private evidence for the received data record after
// Verify succeeds. An audited local Export has no operation ID yet.
func (v *Verified) OperationID() string { return v.operation }

// ReadObject returns a copy. Only objects in the verified closure are visible.
func (v *Verified) ReadObject(ctx context.Context, id gitraw.OID) (gitraw.Object, error) {
	if ctx.Err() != nil {
		return gitraw.Object{}, ErrCanceled
	}
	obj, ok := v.objects[id]
	if !ok {
		return gitraw.Object{}, ErrHistory
	}
	obj.Data = bytes.Clone(obj.Data)
	return obj, nil
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func failure(ctx context.Context, fallback Error) error {
	switch ctx.Err() {
	case context.Canceled:
		return ErrCanceled
	case context.DeadlineExceeded:
		return ErrLimit
	}
	return fallback
}

// A failed write is sticky, even when the producer ignores a short write.
type limitedBuffer struct {
	ctx   context.Context
	buf   bytes.Buffer
	limit int64
	err   error
}

func (w *limitedBuffer) Write(p []byte) (int, error) {
	if w.ctx.Err() != nil {
		w.err = failure(w.ctx, ErrCanceled)
	} else if int64(len(p)) > w.limit-int64(w.buf.Len()) {
		w.err = ErrLimit
	}
	if w.err != nil {
		return 0, w.err
	}
	return w.buf.Write(p)
}

func (w *limitedBuffer) result(err error, fallback Error) ([]byte, error) {
	if w.err != nil {
		return nil, w.err
	}
	if err != nil || w.ctx.Err() != nil {
		return nil, failure(w.ctx, fallback)
	}
	return w.buf.Bytes(), nil
}

type streamReader struct {
	ctx  context.Context
	r    io.Reader
	left int64
	eof  bool
}

func (r *streamReader) Read(p []byte) (int, error) {
	if r.ctx.Err() != nil {
		return 0, failure(r.ctx, ErrCanceled)
	}
	n, err := r.r.Read(p)
	r.eof = err == io.EOF
	r.left -= int64(n)
	return n, err
}
