//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
)

// Reconstruct the accepted line from the journal's inclusion and closure
// receipts. Superseded authorizations have no accepted policy and a lost
// A reply needs its subsequently verified inclusion. Data has its own log.
func (l *membershipLab) settledTransfers(s adminjournal.State) (evidence.Checkpoint, string, error) {
	var zero evidence.Checkpoint
	head := l.genesis.release.Result
	if len(l.line) < 3 || l.line[2].ID != head.Commit || l.genesis.receipt == "" {
		return zero, "", ErrTrust
	}
	var steps []adminjournal.Inclusion
	for _, c := range s.Changes {
		a := c.Authorization
		if c.DispatchedAt == 0 || c.AuthorizedAt == 0 || a.Parent != c.Approval.Parent ||
			a.Head != c.Approval.Authorization || a.Attempt != c.Approval.Attempt.ID || a.Audit == "" {
			return zero, "", ErrTrust
		}
		steps = append(steps, a)
		if c.ClosedAt != 0 {
			x := c.Closure
			if c.ConfirmedAt != 0 || x.Receipt == "" || x.Authorization != a.Head || x.Head != a.Head ||
				x.Attempt != c.Release.Attempt.ID || x.IntendedPolicy != c.Release.Result.Record ||
				x.Comparison == "" || !slices.Contains(s.Discarded, a.Head.Target) {
				return zero, "", ErrTrust
			}
			continue
		}
		p := c.Confirmation.Inclusion
		if c.ExposedAt == 0 || c.ConfirmedAt == 0 || p.Audit == "" || p.Attempt != c.Release.Attempt.ID ||
			p.Parent != a.Head || p.Head != c.Release.Result {
			return zero, "", ErrTrust
		}
		steps = append(steps, p)
	}
	if len(steps) != len(l.transfers) || len(l.line) != 3+len(steps)+len(l.uploads) {
		return zero, "", ErrTrust
	}
	control, data := 0, 0
	for _, entry := range l.line[3:] {
		if entry.Parent != head.Commit {
			return zero, "", ErrTrust
		}
		if entry.Kind == outergit.Data {
			if data >= len(l.uploads) {
				return zero, "", ErrTrust
			}
			a := l.uploads[data]
			r := a.Receipt
			if a.Phase != datajournal.Confirmed || a.Dispatch.Handle == "" || a.View.Head != head ||
				r.Audit == "" || r.Parent != head || r.Child != a.Child || r.Head != a.Child.Head ||
				r.Attempt != a.Attempt || r.Operation != a.Child.Operation || r.Occurrences != 1 {
				return zero, "", ErrTrust
			}
			head = r.Head
			data++
		} else {
			if control >= len(steps) {
				return zero, "", ErrTrust
			}
			sent, inc := l.transfers[control], steps[control]
			if inc.Parent != head || sent.Binding != l.f.publisher.dst || sent.Expected != head.Commit ||
				sent.Tip != inc.Head.Commit || sent.Kind != entry.Kind || sent.Dispatch != outergit.TransferPossible ||
				!sent.Local.Closed || !sent.Local.CASAttempted || sent.Intermediate != "" {
				return zero, "", ErrTrust
			}
			head = inc.Head
			control++
		}
		if head.Commit != entry.ID {
			return zero, "", ErrTrust
		}
	}
	// The administrative journal can advance over one fully checked
	// direct data child at shutdown, including after an earlier rotation.
	if head != s.Floor && (data == 0 || l.uploads[data-1].Receipt.Parent != s.Floor || l.uploads[data-1].Receipt.Head != head) {
		return zero, "", ErrTrust
	}
	return head, membershipDigest("settled", l.genesis.release, l.genesis.receipt, l.transfers, s.Changes, l.uploads), nil
}

func (l *membershipLab) sameData(got Result) bool {
	if got.Data == nil {
		return false
	}
	if len(l.uploads) == 0 {
		return got.Data.OperationID() == l.genesis.creation.Operation && got.Data.Range() == l.f.export.Range()
	}
	last := l.uploads[len(l.uploads)-1].Child
	span, err := datajournal.RangeOf(got.Data.Range())
	return err == nil && got.Data.OperationID() == last.Operation && span == last.Range
}

// After the exceptional path, exercise an ordinary rotation. Require
// independent read-back of the last data child and all prior receipts.
func (l *membershipLab) rotateAfterUpload(t *testing.T, upload datajournal.Attempt, trail *auditTrail, got Result) {
	t.Helper()
	before := l.state
	receipt, err := trail.receipt(upload.Intent, got)
	must(t, err)
	if upload.Phase != datajournal.Confirmed || receipt != upload.Receipt || receipt.Parent != before.Floor {
		t.Fatal("new data was not independently confirmed")
	}
	l.line = trail.entries
	l.uploads = append(l.uploads, upload)
	missing := *l
	missing.uploads = missing.uploads[1:]
	if _, _, err := missing.settledTransfers(before); err == nil {
		t.Fatal("incomplete upload inventory permitted another rotation")
	}
	for i, change := range before.Changes {
		if change.ClosedAt == 0 {
			continue
		}
		incomplete := before
		incomplete.Changes = slices.Clone(before.Changes)
		incomplete.Changes[i].Closure.Receipt = ""
		if _, _, err := l.settledTransfers(incomplete); err == nil {
			t.Fatal("missing supersession receipt permitted another rotation")
		}
	}
	rotate := l.membershipReviewFor(t, "rotate", nil)
	if rotate.intent.Parent != got.Checkpoint || l.state.Audit != got.Digest {
		t.Fatal("rotation fell back to the original data head")
	}
	rotate.membershipAuthorize(t, "")
	if rotate.membershipActivate(t, "") == "" || l.state.Frozen() ||
		l.state.Floor.Tip != got.Checkpoint.Tip || l.state.Floor.Epoch != before.Floor.Epoch+1 ||
		l.state.Floor.Sequence != got.Checkpoint.Sequence+2 || !slices.Equal(l.state.Discarded, before.Discarded) ||
		!slices.Equal(l.state.Retired, before.Retired) || !slices.Equal(l.state.Spent, before.Spent) {
		t.Fatal("ordinary rotation lost the audited lineage or earlier obligations")
	}
	t.Log("ordinary rotation preserved the latest data child and earlier decision receipts")
}
