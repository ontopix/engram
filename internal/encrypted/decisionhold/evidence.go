//go:build darwin && arm64 && !ios

package decisionhold

import (
	"strings"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

func id(s string, n int) bool {
	return n > 0 && len(s) == n && strings.Trim(s, "0") != "" && strings.Trim(s, "0123456789abcdef") == ""
}

func oid(format, s string) bool { return id(s, gitraw.ObjectFormat(format).HexWidth()) }

func branch(s string) bool {
	if len(s) > wire.MaxRefBytes || !strings.HasPrefix(s, "refs/heads/") {
		return false
	}
	for part := range strings.SplitSeq(s, "/") {
		if part == "" || part[0] == '.' || strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") ||
			strings.Contains(part, "..") || strings.Trim(part, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.-") != "" {
			return false
		}
	}
	return true
}

func validPin(p datajournal.Pin) bool {
	return id(p.Destination, 64) && id(p.Root, 64) && id(p.Channel, 32) && id(p.Checkout, 64) &&
		branch(p.Ref) && branch(p.Branch) && gitraw.ObjectFormat(p.Inner).HexWidth() > 0 && gitraw.ObjectFormat(p.Outer).HexWidth() > 0
}

// Shape checks are needed even before an E6 request exists. Inspect
// authenticates the exact checkpoint, its ancestry and current eligibility.
func live(p datajournal.Pin, h evidence.Checkpoint) bool {
	return h.Binding == p.Binding && h.Target == "" && h.Deadline == 0 &&
		h.Sequence >= 3 && h.Revision <= (h.Sequence-1)/2 && h.Revision >= h.Epoch &&
		h.Epoch >= 1 && h.Epoch <= wire.MaxEpoch && (h.Record != h.Policy || h.Revision > 1) &&
		oid(p.Outer, h.Commit) && oid(p.Inner, h.Tip) && id(h.Record, 64) && id(h.Policy, 64)
}

func validDecision(p datajournal.Pin, d datajournal.Decision) bool {
	return id(d.ID, 32) && d.Profile == wire.Profile && live(p, d.Base) &&
		(d.Freshness == datajournal.Continuity || d.Freshness == datajournal.Independent)
}

func (h Hold) valid(p datajournal.Pin) bool {
	if h == (Hold{}) {
		return true
	}
	if !validDecision(p, h.Decision) || !oid(p.Inner, h.Base) {
		return false
	}
	if h.Tip == "" {
		return h.Request == (datajournal.Request{})
	}
	if !oid(p.Inner, h.Tip) || h.Base == h.Tip || h.Tip == h.Decision.Base.Tip {
		return false
	}
	r := h.Request
	return r == (datajournal.Request{}) || r.Mode == datajournal.Guarded && r.Decision == h.Decision &&
		r.Tip == h.Tip && id(r.Attempt, 32) && r.RetryOf == "" && !r.Authority.Automatic &&
		r.Authority.MaxAttempts == 1 && r.Authority.Freshness == h.Decision.Freshness
}

func (l Local) valid(p datajournal.Pin) bool {
	if !live(p, l.Head) || len(l.Accepted) == 0 || len(l.Accepted) > bundle.SyntheticLimits().Commits {
		return false
	}
	seen := make(map[gitraw.OID]bool, len(l.Accepted))
	for _, c := range l.Accepted {
		if string(c.Format()) != p.Inner || !oid(p.Inner, c.String()) || seen[c] {
			return false
		}
		seen[c] = true
	}
	return true
}

func (l Local) tip() string { return l.Accepted[len(l.Accepted)-1].String() }

func (l Local) index(oid string) int {
	for i, c := range l.Accepted {
		if c.String() == oid {
			return i
		}
	}
	return -1
}

func (l Local) contains(h Hold) bool {
	origin, base, tip := l.index(h.Decision.Base.Tip), l.index(h.Base), l.index(h.Tip)
	return origin >= 0 && base >= origin && tip > base
}
