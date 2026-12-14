package access

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
)

// Parent is the protected outer base, including data or a pending A after
// the active policy. Use "-" for all three IDs before genesis.
type Parent struct {
	PolicyID, RecordID, CommitID string
	Superseding                  bool
}

func (p Parent) valid(active string) bool {
	if active == "-" {
		return p == (Parent{PolicyID: "-", RecordID: "-", CommitID: "-"})
	}
	return p.PolicyID == active && lowerHex(p.RecordID, 64) &&
		(lowerHex(p.CommitID, 40) || lowerHex(p.CommitID, 64))
}

// Evidence requires independent confirmation of the operator and every
// supplied fingerprint in addition to the proof of possession.
type Evidence struct {
	Request          Request
	OperatorVerified bool
	Response         []byte
}

func (Evidence) Format(s fmt.State, _ rune) { redact(s) }

// Review is an explicit administrator decision over this exact directory
// and parent. It must come from the trusted controller, never a repository.
// A recovery audit requires a separate one-change mandate. The verifier
// names the selected opener for genesis or a change of custody.
type Review struct {
	Parent              Parent
	Proposed            Directory
	FullHistoryApproved bool
	RecoveryApproved    bool
	Verifier            string
	Evidence            []Evidence
}

func (Review) Format(s fmt.State, _ rune) { redact(s) }

// Approval is private staging authority only. It never advances History.
type Approval struct {
	directory Directory
	epochs    []string
	fresh     []Retirement
	used      *atomic.Bool
}

func (Approval) Format(s fmt.State, _ rune) { redact(s) }

// Approve checks the exact parent again against controller state, then
// consumes the required proofs together. Hold the controller lock across
// review reconciliation, consumption and durable intent creation.
func (h *History) Approve(ctx context.Context, current Parent, review Review, now int64, store ProofStore) (*Approval, error) {
	if h == nil || !current.valid(h.policyID) || review.Parent != current || !review.FullHistoryApproved {
		return nil, ErrReview
	}
	if len(review.Proposed.Members) > MaxMembers || len(review.Evidence) > MaxMembers+1 {
		return nil, ErrLimit
	}
	d := review.Proposed.clone()
	if now <= 0 || now < h.view.Now || now >= d.Expires {
		return nil, ErrExpired
	}
	if h.view.RecoveryAudit != review.RecoveryApproved || h.recoveryUsed != nil && h.recoveryUsed.Load() {
		return nil, ErrReview
	}
	if h.last.Revision != 0 && !h.view.RecoveryAudit && now >= h.last.Expires {
		return nil, ErrExpired
	}
	if err := h.codec.validateDirectory(ctx, d, false); err != nil {
		return nil, err
	}
	if d.Revision > maxPolicies || directorySize(d) > min(MaxControlBytes, h.remainingBytes) {
		return nil, ErrLimit
	}
	if err := h.transition(d, current.Superseding); err != nil {
		return nil, err
	}
	if h.last.Revision != 0 && !h.view.RecoveryAudit && !h.continuingOpener(d) {
		return nil, ErrReview
	}
	if h.view.RecoveryAudit || h.last.Recovery != d.Recovery {
		if _, ok := d.member(review.Verifier); !ok && review.Verifier != d.Recovery {
			return nil, ErrReview
		}
	}
	fresh, requests := h.changes(d)
	if err := h.consume(ctx, requests, review.Evidence, now, store); err != nil {
		return nil, err
	}
	if h.recoveryUsed != nil && !h.recoveryUsed.CompareAndSwap(false, true) {
		return nil, ErrReview
	}
	var epochs []string
	if h.manifest != nil {
		epochs = slices.Clone(h.manifest.recipients)
	}
	if d.Epoch != h.last.Epoch {
		epochs = append(epochs, d.Recipient)
	}
	return &Approval{directory: d, epochs: epochs, fresh: fresh, used: new(atomic.Bool)}, nil
}

func (h *History) continuingOpener(d Directory) bool {
	if d.Recovery == h.last.Recovery {
		return true
	}
	for _, m := range d.Members {
		if _, ok := h.last.member(m.Recipient); ok {
			return true
		}
	}
	return false
}

func (h *History) changes(d Directory) ([]Retirement, []Request) {
	var fresh []Retirement
	var required []Request
	if d.Epoch != h.last.Epoch {
		fresh = append(fresh, Retirement{EpochKey, d.Epoch, hashText([]byte(d.Recipient))})
	}
	if d.Recovery != h.last.Recovery {
		fresh = append(fresh, Retirement{RecoveryKey, d.Epoch, hashText([]byte(d.Recovery))})
		required = append(required, Request{d.Channel, Member{Recipient: d.Recovery, Role: Recovery}})
	}
	for _, m := range d.Members {
		old, retained := h.last.member(m.Recipient)
		if !retained {
			fresh = append(fresh, Retirement{MemberKey, d.Epoch, hashText([]byte(m.Recipient))})
		}
		newWriter := m.Role == Writer && old.WriterKey != m.WriterKey
		if newWriter {
			fresh = append(fresh, Retirement{WriterKey, d.Epoch, signingFingerprint(m.WriterKey)})
		}
		if !retained || newWriter {
			required = append(required, Request{d.Channel, m})
		}
	}
	return fresh, required
}

func (h *History) consume(ctx context.Context, required []Request, evidence []Evidence, now int64, store ProofStore) error {
	if len(required) != len(evidence) {
		return ErrReview
	}
	if len(required) == 0 {
		return checkContext(ctx)
	}
	if store == nil {
		return ErrUnavailable
	}
	digests := make([][32]byte, 0, len(required))
	for _, request := range required {
		i := slices.IndexFunc(evidence, func(e Evidence) bool { return e.Request == request })
		if i < 0 || !evidence[i].OperatorVerified {
			return ErrReview
		}
		digest, err := h.codec.verifyProof(ctx, Enrollment{request, h.policyID}, evidence[i].Response, now, store)
		if err != nil {
			return err
		}
		digests = append(digests, digest)
	}
	if err := checkContext(ctx); err != nil {
		return err
	}
	if store.Consume(ctx, digests) != nil {
		return ErrProof
	}
	return checkContext(ctx)
}

// Recipients gives the exact private keys.age encryption set, in canonical
// member order followed by the single custodian. No external additions.
func (a *Approval) Recipients() []string {
	out := make([]string, 0, len(a.directory.Members)+1)
	for _, m := range a.directory.Members {
		out = append(out, m.Recipient)
	}
	return append(out, a.directory.Recovery)
}

// OnAbandon identifies fresh material to retire if this attempt is
// abandoned. Journal this set before any handoff. Continuing identities are
// deliberately excluded, including the last accepted epoch.
func (a *Approval) OnAbandon() []Retirement {
	return slices.Clone(a.fresh)
}

// PrepareFiles is a controller-private operation. Encrypt the directory to
// epoch alone, the ring to recipients alone. Validate and retain both files
// in private staging. Never hand these buffers or the files to transport.
type PrepareFiles func(ctx context.Context, epoch string, directory []byte, recipients []string, ring []byte) error

// Stage permits one private construction attempt, with a matching complete
// ring. Re-check the actual ciphertext bounds and stanza mapping in prepare.
// A successful result grants neither release nor activation.
func (a *Approval) Stage(ctx context.Context, ring *Ring, prepare PrepareFiles) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	if prepare == nil || !ring.valid() || a == nil || a.used == nil {
		return ErrUnavailable
	}
	if ring.scope != a.directory.Scope || !slices.Equal(ring.recipients, a.epochs) {
		return ErrHistory
	}
	if !a.used.CompareAndSwap(false, true) {
		return ErrReview
	}
	d, err := directoryText(a.directory)
	if err != nil {
		return err
	}
	defer clear(d)
	b := ring.plaintext()
	defer clear(b)
	if prepare(ctx, a.directory.Recipient, d, a.Recipients(), b) != nil {
		return ErrPrivateIO
	}
	return checkContext(ctx)
}
