//go:build darwin && arm64 && !ios && ed25519lab

package sharedview

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// Report contains private historical evidence. Empty IDs or zero times
// indicate missing evidence. Freshness describes this call alone. Only a
// completed installation contributes integration evidence in this journal.
// A later E6 integration requires its own separate, protected host receipt.
type Report struct {
	Profile                   string
	Mode                      Action
	Generation                uint64
	Observed                  evidence.Checkpoint
	ObservedAt, PolicyExpires int64
	Integrated                evidence.Checkpoint
	IntegratedAt              int64
	LocalTip, Publication     string
	ReadCommit, SnapshotID    string
	Freshness, Restriction    string
}

func (Report) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "[private shared report]") }
func (Report) MarshalJSON() ([]byte, error) { return nil, ErrDenied }

// Status requires private inspection authority even when blocked. It
// describes retained receipts, never a successful read. It takes no clone
// path, Git lock, transport or object capability.
func (c *Controller) Status(ctx context.Context) (Report, error) {
	s, err := c.load(ctx)
	if err != nil {
		return Report{}, err
	}
	approval, now, err := c.check(ctx, s, Inspect, destination{})
	if err != nil {
		return Report{}, err
	}
	return describe(s, approval, now), nil
}

func describe(s clonejournal.State, approval Approval, now int64) Report {
	r := Report{Profile: wire.Profile, Mode: Inspect, Generation: s.Generation,
		Observed: s.Observed.Head, ObservedAt: s.Observed.At, PolicyExpires: s.Observed.PolicyExpires,
		LocalTip: approval.LocalTip.String(), Publication: "unknown"}
	if s.Installation.CompletedAt != 0 {
		r.Integrated, r.IntegratedAt = s.Installation.Head, s.Installation.CompletedAt
	}
	if err := restriction(s, now, false); err != nil {
		r.Restriction = Public(err)
	}
	return r
}

// Public is the entire progress/diagnostic surface. Do not format,
// unwrap or forward an arbitrary provider error, even as a cause.
func Public(err error) string {
	switch err {
	case nil:
		return "complete"
	case ErrDenied:
		return "access-denied"
	case ErrTime:
		return "time-check-failed"
	case ErrPending:
		return "pending-authorization"
	case ErrBlocked:
		return "restricted"
	case ErrState:
		return "state-unavailable"
	case ErrData:
		return "snapshot-unavailable"
	case ErrRefresh:
		return "refresh-required"
	case ErrExport:
		return "export-unavailable"
	case ErrCleanup:
		return "inspect-staging"
	default:
		return "incomplete"
	}
}

// PrivateJSON is for the authorized local recipient only. No raw audit
// digest, invitation, grant, path, member, commit message or key material.
func (r Report) PrivateJSON() ([]byte, error) {
	if r.Profile != wire.Profile || r.Generation == 0 {
		return nil, ErrDenied
	}
	type checkpoint struct {
		Channel     string `json:"channel"`
		Destination string `json:"destination_id"`
		Root        string `json:"root"`
		Ref         string `json:"outer_ref"`
		Outer       string `json:"outer_format"`
		Inner       string `json:"inner_format"`
		Sequence    int64  `json:"sequence"`
		Commit      string `json:"outer_commit"`
		Record      string `json:"record_id"`
		Policy      string `json:"policy_id"`
		Revision    int64  `json:"revision"`
		Epoch       int64  `json:"epoch"`
	}
	project := func(h evidence.Checkpoint) *checkpoint {
		if h.Sequence == 0 {
			return nil
		}
		return &checkpoint{h.Channel, h.Destination, h.Root, h.Ref, h.Outer, h.Inner, h.Sequence, h.Commit, h.Record, h.Policy, h.Revision, h.Epoch}
	}
	return json.Marshal(map[string]any{
		"profile": r.Profile, "mode": r.Mode, "generation": r.Generation,
		"refreshed": r.Mode == Observe, "freshness": optional(r.Freshness), "restriction": optional(r.Restriction),
		"observed": project(r.Observed), "observed_tip": optional(r.Observed.Tip), "observed_at": optional(r.ObservedAt),
		"policy_expires": optional(r.PolicyExpires),
		"integrated":     project(r.Integrated), "integrated_tip": optional(r.Integrated.Tip), "integrated_at": optional(r.IntegratedAt),
		"local_tip": optional(r.LocalTip), "publication": r.Publication,
		"read_commit": optional(r.ReadCommit), "snapshot_id": optional(r.SnapshotID),
	})
}

func optional[T string | int64](v T) any {
	var zero T
	if v == zero {
		return nil
	}
	return v
}
