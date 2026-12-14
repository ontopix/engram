package access

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
)

// Local experiment budgets, in addition to the per-file profile limits.
// Exceeding either stops the entire audit, never just the older prefix.
const (
	maxPolicies     = 1 << 16
	maxHistoryBytes = 128 << 20
)

// Retirement identifies one fresh key from an abandoned attempt by
// (proposed epoch, canonical public fingerprint). Never overwrite a prior
// entry for the same epoch. Reuse is forbidden at ANY later epoch.
type Retirement struct {
	Epoch       int64
	Fingerprint string
}

func (Retirement) Format(s fmt.State, _ rune) { redact(s) }

// Trust is independently provisioned. A nil retirement log is unavailable,
// distinct from a verified empty log.
type Trust struct {
	Channel, Administrator string
	Retired                []Retirement
}

// Policy comes from the authenticated outer walk. Superseded means the
// immediately preceding authorization replaced a pending authorization.
// Stanza counts come from the strict native provider, never the directory.
type Policy struct {
	Scope
	ID                        string
	Superseded                bool
	KeyStanzas, AccessStanzas int
}

// OpenDirectory opens only the bound access.age, using a borrowed copy of
// the appropriate epoch identity. Return owned, fully authenticated bytes.
type OpenDirectory func(ctx context.Context, p Policy, secret []byte) ([]byte, error)

// View identifies the actual opener of the latest ring. RecoveryAudit
// attests to an independently authorized, frozen §6.3 inspection. It only
// permits inspection and preparation of a separately approved handover.
type View struct {
	Recipient     string
	Now           int64
	RecoveryAudit bool
}

// History holds a verified private prefix and no epoch secrets. A successful
// audit says nothing about Git inclusion or activation. A restricted audit
// allows at most one approval even when renewal requires no new proofs.
type History struct {
	codec               Codec
	channel, policyID   string
	last                Directory
	epochs              []string
	writers             [][]string
	policies            []string
	retired             map[string]bool
	recipients, signers map[string]bool
	view                View
	remainingBytes      int
	recoveryUsed        *atomic.Bool
}

func (History) Format(s fmt.State, _ rune) { redact(s) }

// Writers returns the public verification keys in force at a specific
// historical revision. No other revision is a fallback.
func (h *History) Writers(revision int64) []string {
	if revision < 1 || revision > int64(len(h.writers)) {
		return nil
	}
	return slices.Clone(h.writers[revision-1])
}

// CheckWriter authorizes only the public key of a separately verified
// signature for the exact policy active at the data record. It does not
// grant publication permission or lift a freeze.
func (h *History) CheckWriter(revision int64, policyID, signingKey string) error {
	if h == nil || revision < 1 || revision > int64(len(h.policies)) ||
		h.policies[revision-1] != policyID || !slices.Contains(h.writers[revision-1], signingKey) {
		return ErrDenied
	}
	return nil
}

// Genesis creates an empty private history for explicit channel creation.
func (c Codec) Genesis(ctx context.Context, t Trust) (*History, error) {
	if !lowerHex(t.Channel, 32) {
		return nil, ErrFormat
	}
	if t.Retired == nil || c.Age == nil {
		return nil, ErrUnavailable
	}
	if _, err := c.signingKey(ctx, t.Administrator); err != nil {
		return nil, err
	}
	h := &History{
		codec: c, channel: t.Channel, policyID: "-", remainingBytes: maxHistoryBytes,
		recipients: make(map[string]bool), signers: map[string]bool{t.Administrator: true},
	}
	if len(t.Retired) > maxPolicies {
		return nil, ErrLimit
	}
	h.retired = make(map[string]bool)
	for _, entry := range t.Retired {
		if entry.Epoch < 1 || entry.Epoch > MaxEpochs || !lowerHex(entry.Fingerprint, 64) {
			return nil, ErrHistory
		}
		h.retired[entry.Fingerprint] = true
	}
	if h.retired[signingFingerprint(t.Administrator)] {
		return nil, ErrHistory
	}
	return h, nil
}

// Audit checks every directory in order using only the latest ring. The
// independently verified outer walk is responsible for binding each ID,
// including the pinned administrator, file digests and supersession flags.
func (c Codec) Audit(ctx context.Context, trust Trust, ring *Ring, policies []Policy, view View, open OpenDirectory) (*History, error) {
	if open == nil || !ring.valid() {
		return nil, ErrUnavailable
	}
	if len(policies) > maxPolicies {
		return nil, ErrLimit
	}
	if len(policies) == 0 || policies[len(policies)-1].Scope != ring.scope ||
		ring.scope.Revision != int64(len(policies)) || ring.scope.Channel != trust.Channel {
		return nil, ErrHistory
	}
	h, err := c.Genesis(ctx, trust)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	for i, p := range policies {
		if err := checkContext(ctx); err != nil {
			return nil, err
		}
		if p.Channel != h.channel || p.Revision != int64(i+1) || p.Epoch < 1 || p.Epoch > ring.scope.Epoch ||
			!lowerHex(p.ID, 64) || seen[p.ID] || p.AccessStanzas != 1 || p.KeyStanzas < 1 || p.KeyStanzas > MaxMembers+1 {
			return nil, ErrHistory
		}
		seen[p.ID] = true
		d, err := c.open(ctx, p, ring.secrets[p.Epoch-1], open, &h.remainingBytes)
		if err != nil {
			return nil, err
		}
		if p.KeyStanzas != len(d.Members)+1 || d.Recipient != ring.recipients[p.Epoch-1] {
			return nil, ErrHistory
		}
		if err := h.transition(d, p.Superseded); err != nil {
			return nil, err
		}
		h.record(p.ID, d)
	}
	_, member := h.last.member(view.Recipient)
	if !member && !(view.RecoveryAudit && view.Recipient == h.last.Recovery) {
		return nil, ErrDenied
	}
	if view.Now <= 0 || !view.RecoveryAudit && view.Now >= h.last.Expires {
		return nil, ErrExpired
	}
	h.view = view
	if view.RecoveryAudit {
		h.recoveryUsed = new(atomic.Bool)
	}
	return h, nil
}

func (c Codec) open(ctx context.Context, p Policy, secret []byte, open OpenDirectory, budget *int) (Directory, error) {
	key := slices.Clone(secret)
	defer clear(key)
	text, err := open(ctx, p, key)
	defer clear(text)
	if err != nil {
		return Directory{}, ErrPrivateIO
	}
	if len(text) > *budget {
		return Directory{}, ErrLimit
	}
	*budget -= len(text)
	return c.ParseDirectory(ctx, p.Scope, text)
}

// transition is read-only. Both the verifier and the approving controller
// check the complete history, allowing only continuous grants in the same
// role. The cumulative sets include the protected off-chain retirement log.
func (h *History) transition(d Directory, superseded bool) error {
	old := h.last
	if h.retired[hashText([]byte(d.Recipient))] || h.retired[hashText([]byte(d.Recovery))] {
		return ErrHistory
	}
	if d.Channel != h.channel || d.Revision != old.Revision+1 || superseded && old.Revision == 0 {
		return ErrHistory
	}
	if d.Epoch == old.Epoch+1 {
		if h.recipients[d.Recipient] {
			return ErrHistory
		}
	} else if d.Epoch == old.Epoch {
		if d.Recipient != old.Recipient || superseded || d.Recovery != old.Recovery {
			return ErrHistory
		}
		for _, m := range old.Members {
			if _, retained := d.member(m.Recipient); !retained {
				return ErrHistory
			}
		}
	} else {
		return ErrHistory
	}
	if d.Recovery != old.Recovery && h.recipients[d.Recovery] {
		return ErrHistory
	}
	for _, m := range d.Members {
		if h.retired[hashText([]byte(m.Recipient))] || m.Role == Writer && h.retired[signingFingerprint(m.WriterKey)] {
			return ErrHistory
		}
		prior, continuing := old.member(m.Recipient)
		if !continuing && h.recipients[m.Recipient] {
			return ErrHistory
		}
		if m.Role == Writer && m.WriterKey != prior.WriterKey && h.signers[m.WriterKey] {
			return ErrHistory
		}
	}
	return nil
}

func (h *History) record(id string, d Directory) {
	if d.Epoch != h.last.Epoch {
		h.epochs = append(h.epochs, d.Recipient)
	}
	h.recipients[d.Recipient], h.recipients[d.Recovery] = true, true
	var writers []string
	for _, m := range d.Members {
		h.recipients[m.Recipient] = true
		if m.Role == Writer {
			h.signers[m.WriterKey] = true
			writers = append(writers, m.WriterKey)
		}
	}
	h.policies = append(h.policies, id)
	h.writers = append(h.writers, writers)
	h.last, h.policyID = d, id
}
