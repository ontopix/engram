// Package evidence is a synthetic, private controller exchange for draft 2.
// It has no transport, key provider, durable store or live authorization path.
package evidence

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// Error is a closed diagnostic category. Never forward provider diagnostics.
type Error string

func (e Error) Error() string { return string(e) }

const (
	ErrInvalid     Error = "invalid private evidence"
	ErrTrust       Error = "private evidence not authenticated"
	ErrTime        Error = "private evidence outside time window"
	ErrReplay      Error = "private evidence already reserved"
	ErrUnavailable Error = "private evidence capability unavailable"
	ErrUnresolved  Error = "private evidence unresolved"
)

const (
	Invitation  = "invitation"
	Comparison  = "independent-comparison"
	Instruction = "verification-instruction"
	Receipt     = "verification-receipt"
	Closure     = "transfer-closure"
	Order       = "migration-order"
)

// Peer identifies a separately provisioned, role-specific private exchange key.
type Peer struct {
	Role, Fingerprint string
}

// Binding includes the host's opaque commitment to the exact approved endpoint.
type Binding struct {
	Channel, Root, Destination, Ref, Outer, Inner string
}

// Checkpoint describes the exact subject. Target and Deadline denote a pending
// authorization. Only pending genesis lacks an active policy and inner tip.
type Checkpoint struct {
	Binding
	Sequence               int64
	Commit, Record, Policy string
	Revision, Epoch        int64
	Tip, Target            string
	Deadline               int64
}

type Grant struct {
	Recipient, Access string
}

// Verification binds A separately from the expected activated policy and
// resulting head (Subject). The subject tip is also the reviewed inner tip.
type Verification struct {
	Phase         string
	Authorization Checkpoint
	PolicyExpires int64
}

// Reconciliation commits to the protected inventories and independent proofs
// checked by the host. A digest alone cannot establish closure.
type Reconciliation struct {
	Attempt, IntendedPolicy                              string
	Transfers, Writers, Fence, Method, Proof, Comparison string
	ResolvedAt, ComparedAt                               int64
}

// Plan is the immutable expectation supplied independently at both ends.
// ID identifies one exchange. Operation can span multiple distinct exchanges.
// Scope commits to the original protected operation context, including limits.
type Plan struct {
	Purpose              string
	Issuer, Audience     Peer
	ID, Operation, Scope string
	Expires              int64
	Subject              Checkpoint
	Grant                Grant          `json:",omitzero"`
	Verification         Verification   `json:",omitzero"`
	Migration            Migration      `json:",omitzero"`
	Closure              Reconciliation `json:",omitzero"`
}

// Result is an attestation from a restricted host check, never a permission.
// A comparison attests to the exact Subject, relative to Floor.
type Result struct {
	Outcome  string
	Actual   Checkpoint `json:",omitzero"`
	Audit    string     `json:",omitzero"`
	Floor    Checkpoint `json:",omitzero"`
	Observed int64      `json:",omitzero"`
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func identifier(s string, size int) bool {
	if len(s) != size {
		return false
	}
	nonzero := false
	for i := range len(s) {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
		nonzero = nonzero || c != '0'
	}
	return nonzero
}

func hashes(fields ...string) bool {
	for _, f := range fields {
		if !identifier(f, 64) {
			return false
		}
	}
	return true
}

func oid(format, id string) bool {
	return format == "sha1" && identifier(id, 40) || format == "sha256" && identifier(id, 64)
}

// E0 accepts a conservative subset of ref names. No Git invocation.
func (b Binding) valid() bool {
	if !identifier(b.Channel, 32) || !hashes(b.Root, b.Destination) ||
		len(b.Ref) > 1024 || !strings.HasPrefix(b.Ref, "refs/heads/") ||
		b.Inner != "sha1" && b.Inner != "sha256" {
		return false
	}
	for _, part := range strings.Split(b.Ref, "/") {
		if part == "" || part[0] == '.' || strings.HasSuffix(part, ".") ||
			strings.HasSuffix(part, ".lock") || strings.Contains(part, "..") {
			return false
		}
		for _, c := range part {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
				c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
				return false
			}
		}
	}
	return b.Outer == "sha1" || b.Outer == "sha256"
}

func (c Checkpoint) valid() bool {
	if !c.Binding.valid() || !oid(c.Outer, c.Commit) || !hashes(c.Record) {
		return false
	}
	if c.Target != "" {
		if !hashes(c.Target) || c.Deadline <= 0 {
			return false
		}
		if c.Sequence == 1 {
			return c.Policy == "" && c.Tip == "" && c.Revision == 0 && c.Epoch == 0
		}
		if c.Sequence < 4 || c.Revision > (c.Sequence-2)/2 {
			return false
		}
	} else if c.Deadline != 0 {
		return false
	}
	return c.Sequence >= 3 && (c.Record != c.Policy || c.Revision > 1 && c.Target == "") &&
		c.Epoch >= 1 && c.Epoch <= 4096 &&
		c.Revision >= c.Epoch && c.Revision <= (c.Sequence-1)/2 &&
		hashes(c.Policy) && oid(c.Inner, c.Tip)
}

func (p Plan) roles(issuer, audience string) bool {
	return p.Issuer.Role == issuer && p.Audience.Role == audience
}

func (p Plan) valid() bool {
	if !hashes(p.Issuer.Fingerprint, p.Audience.Fingerprint, p.Scope) ||
		p.Issuer.Fingerprint == p.Audience.Fingerprint ||
		!identifier(p.ID, 32) || !identifier(p.Operation, 32) || p.Expires <= 0 ||
		!p.Subject.valid() {
		return false
	}
	for _, peer := range []Peer{p.Issuer, p.Audience} {
		if peer.Fingerprint == p.Subject.Root || peer.Fingerprint == p.Migration.Source.Root ||
			peer.Fingerprint == p.Grant.Recipient {
			return false
		}
	}

	// The union is closed. Even authenticated fields from another purpose fail.
	grant := p.Grant != (Grant{})
	verify := p.Verification != (Verification{})
	migrate := p.Migration != (Migration{})
	closeAttempt := p.Closure != (Reconciliation{})
	pending := p.Subject.Target != ""
	switch p.Purpose {
	case Invitation:
		return p.roles("administrator", "member") && !pending && !verify && !migrate && !closeAttempt &&
			hashes(p.Grant.Recipient) && (p.Grant.Access == "reader" || p.Grant.Access == "writer")
	case Comparison:
		return p.roles("operator", "observer") && !grant && !verify && !migrate && !closeAttempt
	case Instruction:
		return p.roles("administrator", "verifier") && !pending && !grant && !closeAttempt &&
			p.validInstruction(migrate)
	case Closure:
		c := p.Closure
		return p.roles("operator", "administrator") && pending && !grant && !verify && !migrate &&
			identifier(c.Attempt, 32) && hashes(c.IntendedPolicy, c.Transfers, c.Writers, c.Fence, c.Proof, c.Comparison) &&
			(c.Method == "no-handoff" || c.Method == "all-terminal" || c.Method == "barrier") &&
			c.ResolvedAt > 0 && c.ComparedAt > c.ResolvedAt && c.ComparedAt < p.Expires
	case Order:
		return p.roles("source-owner", "administrator") && !grant && !verify && !closeAttempt &&
			p.Subject.Sequence == 1 && p.Migration.valid(p.Subject.Binding)
	}
	return false
}

func (p Plan) validInstruction(migrate bool) bool {
	v, head := p.Verification, p.Subject
	a := v.Authorization
	if !a.valid() || a.Binding != head.Binding || a.Target == "" ||
		a.Record == head.Record || a.Record == head.Policy || a.Commit == head.Commit || a.Policy == head.Policy ||
		v.PolicyExpires < p.Expires || head.Revision != a.Revision+1 ||
		head.Epoch < a.Epoch || head.Epoch > a.Epoch+1 {
		return false
	}
	if v.Phase == "handover" {
		return !migrate && a.Sequence > 1 && head.Sequence-1 == a.Sequence &&
			head.Tip == a.Tip && head.Record == head.Policy
	}
	if a.Sequence != 1 || head.Record == head.Policy {
		return false
	}
	switch v.Phase {
	case "creation":
		return !migrate && head.Sequence == 3
	case "migration-initial":
		return p.Migration.valid(head.Binding) && head.Sequence == 3 && head.Tip == p.Migration.First.Tip
	case "migration-final":
		return p.Migration.valid(head.Binding) && head.Sequence == int64(p.Migration.Count)+2 &&
			head.Tip == p.Migration.Source.Tip
	}
	return false
}

func (r Result) valid(p Plan, requested, answered int64) bool {
	switch p.Purpose {
	case Instruction:
		return r.Outcome == "verified" && r.Actual == p.Subject && hashes(r.Audit) &&
			r.Floor == (Checkpoint{}) && r.Observed == 0
	case Order:
		return r == (Result{Outcome: "approved"})
	case Comparison:
		if r.Observed < requested || r.Observed > answered || r.Actual != p.Subject || r.Audit != "" {
			return false
		}
		switch r.Outcome {
		case "creation":
			return p.Subject.Sequence == 1 && r.Floor == (Checkpoint{})
		case "equal":
			return p.Subject.Sequence > 1 && r.Floor == p.Subject
		case "extension":
			return r.Floor.valid() && r.Floor.Binding == p.Subject.Binding &&
				r.Floor.Sequence < p.Subject.Sequence && r.Floor.Record != p.Subject.Record &&
				r.Floor.Commit != p.Subject.Commit
		}
	}
	return false
}

// Range binds an original source record and exact private bundle bytes.
type Range struct {
	Number            int
	Record, Base, Tip string
	Length            int64
	Digest            string
}

// Migration is shared by the order and both distinct verification phases.
type Migration struct {
	Source            Checkpoint
	Target            Binding
	Mandate, Manifest string
	Count             int
	First             Range
}

const maxRanges = 256

func (m Migration) valid(target Binding) bool {
	s := m.Source
	return s.valid() && s.Target == "" && m.Target == target && s.Channel != target.Channel &&
		s.Root != target.Root && s.Destination != target.Destination && s.Inner == target.Inner &&
		hashes(m.Mandate, m.Manifest) && m.Count >= 1 && m.Count <= maxRanges &&
		int64(m.Count) <= s.Sequence-2*s.Revision &&
		m.First.valid(s.Inner, 1, "") && (m.Count == 1) == (s.Tip == m.First.Tip)
}

func (r Range) valid(format string, number int, base string) bool {
	return r.Number == number && r.Base == base && oid(format, r.Tip) && r.Tip != base &&
		r.Length > 0 && r.Length <= 1<<30 && hashes(r.Record, r.Digest)
}

// BindManifest computes the commitment each peer must reproduce from its own
// verified private inventory. Authentication covers this digest in both plans.
func BindManifest(source Checkpoint, target Binding, mandate string, ranges []Range) (Migration, error) {
	if !target.valid() || len(ranges) == 0 || len(ranges) > maxRanges {
		return Migration{}, ErrInvalid
	}
	m := Migration{Source: source, Target: target, Mandate: mandate, Count: len(ranges), First: ranges[0]}
	if !source.valid() || !hashes(mandate) {
		return Migration{}, ErrInvalid
	}
	base := ""
	records, tips := make(map[string]bool), make(map[string]bool)
	for i, r := range ranges {
		if !r.valid(source.Inner, i+1, base) || records[r.Record] || tips[r.Tip] {
			return Migration{}, ErrInvalid
		}
		records[r.Record], tips[r.Tip] = true, true
		base = r.Tip
	}
	if base != source.Tip || source.Record != source.Policy && ranges[len(ranges)-1].Record != source.Record {
		return Migration{}, ErrInvalid
	}
	raw, err := json.Marshal(struct {
		Version string
		Source  Checkpoint
		Target  Binding
		Count   int
		Ranges  []Range
	}{version + "/manifest", source, target, len(ranges), ranges})
	m.Manifest = digest(raw)
	if err != nil || !m.valid(target) {
		return Migration{}, ErrInvalid
	}
	return m, nil
}
