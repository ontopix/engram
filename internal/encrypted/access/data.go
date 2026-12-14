package access

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"slices"
)

type auditedPolicy struct {
	scope   Scope
	id      string
	writers []auditedWriter
}

type auditedWriter struct {
	member, key, fingerprint string
}

// PolicyWriter pairs the encryption fingerprint H(ASCII(recipient)) with
// the raw public signing key. The association is private evidence.
type PolicyWriter struct {
	Member string
	Key    ed25519.PublicKey
}

func (PolicyWriter) Format(s fmt.State, _ rune)   { redact(s) }
func (PolicyWriter) MarshalJSON() ([]byte, error) { return nil, ErrDenied }

// WritersByPolicy returns an independent roster for every audited policy ID,
// including an explicit empty slice when all writers are suspended. It is
// solely for verification of historical signatures.
func (h *History) WritersByPolicy() map[string][]PolicyWriter {
	if h == nil {
		return nil
	}
	out := make(map[string][]PolicyWriter, len(h.policies))
	for _, p := range h.policies {
		roster := make([]PolicyWriter, len(p.writers))
		for i, w := range p.writers {
			// The directory audit checked the exact canonical hex encoding.
			key, _ := hex.DecodeString(w.key)
			roster[i] = PolicyWriter{Member: w.member, Key: key}
		}
		out[p.id] = roster
	}
	return out
}

func (h *History) policy(revision int64) *auditedPolicy {
	if h == nil || revision < 1 || revision > int64(len(h.policies)) {
		return nil
	}
	return &h.policies[revision-1]
}

// Writers returns canonical hex verification keys. An unknown revision
// returns nil. An audited policy without writers returns an empty slice.
func (h *History) Writers(revision int64) []string {
	p := h.policy(revision)
	if p == nil {
		return nil
	}
	keys := make([]string, len(p.writers))
	for i, w := range p.writers {
		keys[i] = w.key
	}
	return keys
}

// CheckWriter checks the key of a separately verified historical signature.
// It grants no authority to publish, even at the last audited revision.
func (h *History) CheckWriter(revision int64, policyID, signingKey string) error {
	p := h.policy(revision)
	if p == nil || p.id != policyID || !slices.ContainsFunc(p.writers, func(w auditedWriter) bool { return w.key == signingKey }) {
		return ErrDenied
	}
	return nil
}

// VerifiedData describes one signed data record. WriterFingerprint is the
// SHA-256 digest of the unique verifying public key, not the member digest.
type VerifiedData struct {
	Scope
	RecordID, PolicyID, WriterFingerprint string
}

// LookupData is a trusted adapter for this audit's authenticated outer walk.
// It must limit lookups to the authorized range, bind the exact data record
// to its active policy and return the result of verifying its signature
// against the audited roster. Never take these fields from a plaintext header.
type LookupData func(ctx context.Context, recordID string) (VerifiedData, error)

// OpenDataFile opens only this record's complete, digest-checked ciphertext
// in private quarantine. Authenticate to EOF, check the header against data
// and validate the bundle there. Never retain the borrowed identity.
type OpenDataFile func(ctx context.Context, data VerifiedData, identity []byte) error

// OpenData lends a temporary copy of the exact historical epoch identity
// after the directory audit and writer verification. This is an inspection
// operation, including during restricted recovery. It grants no export,
// publication or live synchronization rights.
func (h *History) OpenData(ctx context.Context, ring *Ring, recordID string, lookup LookupData, open OpenDataFile) error {
	if ctx == nil || lookup == nil || open == nil || !ring.valid() {
		return ErrUnavailable
	}
	if err := checkContext(ctx); err != nil {
		return err
	}
	if h == nil || h.manifest != ring.ringManifest || !lowerHex(recordID, 64) {
		return ErrDenied
	}
	data, err := lookup(ctx, recordID)
	if canceled := checkContext(ctx); canceled != nil {
		return canceled
	}
	if err != nil || data.RecordID != recordID || data.RecordID == data.PolicyID {
		return ErrDenied
	}
	p := h.policy(data.Revision)
	if p == nil || data.Scope != p.scope || data.PolicyID != p.id ||
		!slices.ContainsFunc(p.writers, func(w auditedWriter) bool { return w.fingerprint == data.WriterFingerprint }) {
		return ErrDenied
	}
	if !ring.valid() || h.manifest != ring.ringManifest || data.Epoch < 1 || data.Epoch > int64(len(ring.secrets)) {
		return ErrHistory
	}
	key := slices.Clone(ring.secrets[data.Epoch-1])
	defer clear(key)
	err = open(ctx, data, key)
	if canceled := checkContext(ctx); canceled != nil {
		return canceled
	}
	if err != nil {
		return ErrPrivateIO
	}
	return nil
}
