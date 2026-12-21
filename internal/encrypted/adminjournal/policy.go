//go:build darwin && arm64 && !ios

package adminjournal

import (
	"slices"
	"strings"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

func id(s string, n int) bool {
	if len(s) != n {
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
	for _, v := range fields {
		if !id(v, 64) {
			return false
		}
	}
	return true
}

func oid(format, s string) bool {
	return format == "sha1" && id(s, 40) || format == "sha256" && id(s, 64)
}

func ref(s string) bool {
	if len(s) > wire.MaxRefBytes || !strings.HasPrefix(s, "refs/heads/") {
		return false
	}
	for p := range strings.SplitSeq(s, "/") {
		if p == "" || p[0] == '.' || strings.HasSuffix(p, ".") || strings.HasSuffix(p, ".lock") || strings.Contains(p, "..") {
			return false
		}
		for _, c := range p {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
				return false
			}
		}
	}
	return true
}

func validFloor(h evidence.Checkpoint) bool {
	return id(h.Channel, 32) && hashes(h.Destination, h.Root, h.Record, h.Policy) && ref(h.Ref) &&
		oid(h.Outer, h.Commit) && oid(h.Inner, h.Tip) && h.Target == "" && h.Deadline == 0 &&
		h.Sequence >= 3 && h.Sequence <= maxEntries && h.Epoch >= 1 && h.Epoch <= access.MaxEpochs &&
		h.Epoch <= h.Revision && h.Revision <= (h.Sequence-1)/2 && (h.Record != h.Policy || h.Revision > 1)
}

func distinct(parent, h evidence.Checkpoint) bool {
	return h.Binding == parent.Binding && h.Sequence == parent.Sequence+1 && h.Sequence <= maxEntries &&
		h.Commit != parent.Commit && oid(h.Outer, h.Commit) && h.Record != parent.Record &&
		h.Record != parent.Policy && hashes(h.Record)
}

// Authorization preserves the entire active checkpoint except for the
// outer coordinates and the new commitment and deadline.
func authorization(parent, a evidence.Checkpoint) bool {
	if !distinct(parent, a) || !hashes(a.Target) || a.Deadline <= 0 {
		return false
	}
	parent.Sequence, parent.Commit, parent.Record = a.Sequence, a.Commit, a.Record
	parent.Target, parent.Deadline = a.Target, a.Deadline
	return parent == a
}

func validRetirement(r access.Retirement) bool {
	switch r.Role {
	case access.MemberKey, access.WriterKey, access.RecoveryKey, access.EpochKey:
		return r.Epoch > 0 && r.Epoch <= access.MaxEpochs && hashes(r.Fingerprint)
	}
	return false
}

func inventory(p Policy, root string, retired []access.Retirement) bool {
	if len(p.Epochs) < 1 || len(p.Epochs) > access.MaxEpochs || len(p.Members) > access.MaxMembers || p.Expires <= 0 {
		return false
	}
	seen := map[string]bool{root: true}
	for _, r := range retired {
		if !validRetirement(r) || seen[r.Fingerprint] {
			return false
		}
		seen[r.Fingerprint] = true
	}
	add := func(fp string) bool {
		if !hashes(fp) || seen[fp] {
			return false
		}
		seen[fp] = true
		return true
	}
	if !add(p.Recovery) {
		return false
	}
	for _, fp := range p.Epochs {
		if !add(fp) {
			return false
		}
	}
	for i, m := range p.Members {
		if !add(m.Recipient) || i > 0 && p.Members[i-1].Recipient >= m.Recipient ||
			m.Writer != "" && !add(m.Writer) {
			return false
		}
	}
	return true
}

func (p Policy) contains(recipient string) bool {
	return p.Recovery == recipient || slices.ContainsFunc(p.Members, func(m Member) bool { return m.Recipient == recipient })
}

func unique(fields []string) bool {
	seen := make(map[string]bool)
	for _, fp := range fields {
		if !hashes(fp) || seen[fp] {
			return false
		}
		seen[fp] = true
	}
	return true
}

// Derive new material from the full protected inventory. Never let a
// caller omit a candidate from the off-chain retirement set. The host
// additionally runs access.History over the whole pre-bootstrap history.
func (s *State) policyChange(a Approval) error {
	old, p := s.Active, a.Proposed
	e := int64(len(p.Epochs))
	if !inventory(p, s.Floor.Root, s.Retired) || e < s.Floor.Epoch || e > s.Floor.Epoch+1 ||
		!slices.Equal(old.Epochs, p.Epochs[:s.Floor.Epoch]) {
		return ErrInvalid
	}
	if len(a.Fresh) > 2*access.MaxMembers+2 || len(a.Proofs) > access.MaxMembers+1 ||
		len(s.Retired)+len(a.Fresh) > maxEntries || len(s.Spent)+len(a.Proofs) > maxEntries {
		return ErrLimit
	}

	fresh := make(map[access.Retirement]bool)
	add := func(role access.KeyRole, fp string) {
		fresh[access.Retirement{Role: role, Epoch: e, Fingerprint: fp}] = true
	}
	required := make(map[Member]bool)
	if e > s.Floor.Epoch {
		add(access.EpochKey, p.Epochs[e-1])
	}
	custody := old.Recovery != p.Recovery
	if custody {
		add(access.RecoveryKey, p.Recovery)
		required[Member{Recipient: p.Recovery}] = true
	}
	members := make(map[string]string)
	for _, m := range old.Members {
		members[m.Recipient] = m.Writer
	}
	retained := 0
	for _, m := range p.Members {
		writer, ok := members[m.Recipient]
		if ok {
			retained++
		} else {
			add(access.MemberKey, m.Recipient)
			required[m] = true
		}
		if m.Writer != "" && writer != m.Writer {
			add(access.WriterKey, m.Writer)
			required[m] = true
		}
	}
	// A previous grant cannot reappear as fresh material in any role.
	// Accepted history is distinct from the off-chain retirement log.
	used := make(map[string]bool)
	remember := func(prior Policy) {
		used[prior.Recovery] = true
		for _, fp := range prior.Epochs {
			used[fp] = true
		}
		for _, m := range prior.Members {
			used[m.Recipient], used[m.Writer] = true, true
		}
	}
	remember(s.Initial)
	remember(old)
	receipts := make(map[string]bool)
	for _, c := range s.Changes {
		if c.ConfirmedAt != 0 {
			remember(c.Approval.Proposed)
		}
		for _, proof := range c.Approval.Proofs {
			receipts[proof.Receipt] = true
		}
	}
	for _, r := range a.Fresh {
		if !fresh[r] || used[r.Fingerprint] {
			return ErrInvalid
		}
		delete(fresh, r)
	}
	if len(fresh) != 0 {
		return ErrInvalid
	}
	for _, proof := range a.Proofs {
		key := Member{Recipient: proof.Recipient, Writer: proof.Writer}
		if !required[key] || !hashes(proof.Nonce, proof.Receipt) ||
			receipts[proof.Receipt] || slices.Contains(s.Spent, proof.Nonce) {
			return ErrInvalid
		}
		if proof.Expires <= s.TimeFloor || proof.Expires-s.TimeFloor > 600 {
			return ErrTime
		}
		delete(required, key)
		receipts[proof.Receipt] = true
		s.Spent = append(s.Spent, proof.Nonce)
	}
	if len(required) != 0 {
		return ErrInvalid
	}

	removal := custody || retained != len(old.Members)
	if (removal || s.Pending.Sequence != 0) && e != s.Floor.Epoch+1 {
		return ErrInvalid
	}
	recovery := a.Recovery != (Recovery{})
	if !recovery && (s.TimeFloor >= old.Expires || custody && retained == 0) {
		return ErrBlocked
	}
	if recovery && !hashes(a.Recovery.Mandate, a.Recovery.Audit, a.Recovery.Backup) {
		return ErrInvalid
	}
	if (recovery || custody || a.Verifier != "") && !p.contains(a.Verifier) {
		return ErrInvalid
	}
	if recovery || removal || s.Pending.Sequence != 0 || a.Independent != (Comparison{}) {
		earliest := s.stop().PausedAt
		if len(s.Changes) > 0 {
			earliest = max(earliest, s.Changes[len(s.Changes)-1].ClosedAt)
		}
		if !s.compare(a.Independent, a.Attempt.ID, a.Parent, earliest) {
			return ErrInvalid
		}
	}
	return nil
}
