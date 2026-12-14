//go:build darwin && arm64 && !ios && ed25519lab

package decisionhold

import (
	"context"
	"slices"

	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/offlinepull"
)

var _ offlinepull.Check = Journal{}.Guard

// Guard is offlinepull.Bridge.Guard. Inspect must supply the original
// accepted branch even during continuation. The bridge verifies the exact
// retained pair and Authorize must approve the action, target and index.
// Abort restores that original branch and only discards a private draft.
// Neither abort nor a non-divergent integration releases any hold.
func (j Journal) Guard(ctx context.Context, d offlinepull.Decision) error {
	p := j.Data.Pin
	checkoutID, err := checkout.DestinationID(d.Root)
	if err != nil || checkoutID != p.Checkout || d.Branch != p.Branch ||
		d.Checkpoint.Binding != p.Binding || (d.Action == offlinepull.Integrate) != (d.Replay == [32]byte{}) {
		return ErrChanged
	}
	t, err := j.inspect(ctx)
	if err != nil {
		return err
	}
	line := t.local.Accepted
	if t.data.Last().Pending() || d.Checkpoint != t.local.Head || d.Original != line[len(line)-1] ||
		t.state.Active() && !t.local.contains(t.state.Hold) {
		return ErrBlocked
	}
	common := slices.Index(line, d.Common)
	if common < 0 {
		return ErrChanged
	}
	if len(d.Transform) == 0 {
		// Equal, fast-forward or already ahead. An empty list cannot
		// disguise divergence when neither side ends at the common tip.
		if d.Action != offlinepull.Integrate || d.Common != d.Original && d.Common.String() != d.Checkpoint.Tip {
			return ErrChanged
		}
		return nil
	}
	if !slices.Equal(line[common+1:], d.Transform) || d.Common.String() == d.Checkpoint.Tip {
		return ErrChanged
	}
	switch d.Action {
	case offlinepull.Abort:
		return nil
	case offlinepull.Integrate, offlinepull.Continue:
		if !t.state.Active() {
			return nil
		}
	}
	return ErrBlocked
}
