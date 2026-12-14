package wire

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"time"
)

// PointValidator is a required trusted capability, not a check supplied by
// the repository. It must reject off-curve, noncanonical (including the sign
// of zero) and small-order Ed25519 public keys. It must return ErrCapability
// if it cannot complete the check. It receives a copy of the exact key.
//
// E0 is open: crypto/ed25519 has no standalone strict public point parser.
// In particular Verify alone is insufficient for these checks, and some
// directory keys might never sign. There is deliberately no default or
// production implementation here. Synthetic tests pin known generated keys.
type PointValidator func([ed25519.PublicKeySize]byte) error

type publicKey = [ed25519.PublicKeySize]byte

// Validate checks a public key independently of any signature, for example
// a writer key in a policy with no data. A nil validator fails closed.
func (v PointValidator) Validate(raw ed25519.PublicKey) error {
	_, err := checkedKey(raw, v)
	return err
}

func checkedKey(raw ed25519.PublicKey, validate PointValidator) (publicKey, error) {
	if len(raw) != ed25519.PublicKeySize {
		return publicKey{}, ErrKey
	}
	if validate == nil {
		return publicKey{}, ErrCapability
	}
	key := publicKey(raw)
	if err := validate(key); err != nil {
		if errors.Is(err, ErrCapability) {
			return publicKey{}, ErrCapability
		}
		return publicKey{}, ErrKey
	}
	return key, nil
}

// Use pure Ed25519 directly on the original blob, including its final LF.
// Go checks S < L and compares R byte-for-byte to the canonical encoding
// of [S]B - [k]A, without multiplying by the cofactor. This verifies R on
// the curve for this signature. It cannot replace checkedKey for A.
func verify(key publicKey, raw, signature []byte) bool {
	return ed25519.Verify(key[:], raw, signature)
}

// RecordSigner is an isolated, single-purpose provider for one reviewed
// record. It must enforce the approved kind, exact bytes and role, including
// the controller's historical key checks. Wire never receives private keys.
type RecordSigner func(ctx context.Context, kind string, raw []byte) ([]byte, error)

// Sign frames a record and checks the provider's raw signature against the
// exact original bytes and independently supplied public key. The caller must
// establish authority before invoking it, including phase two for a policy.
func (r Record) Sign(ctx context.Context, key ed25519.PublicKey, check PointValidator, sign RecordSigner) (raw, signature []byte, err error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if sign == nil {
		return nil, nil, ErrCapability
	}
	pub, err := checkedKey(key, check)
	if err != nil {
		return nil, nil, err
	}
	raw, err = r.MarshalText()
	if err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	sig, err := sign(ctx, r.Kind, bytes.Clone(raw))
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if err != nil {
		return nil, nil, ErrCapability
	}
	if len(sig) != ed25519.SignatureSize {
		return nil, nil, ErrSignature
	}
	signature = bytes.Clone(sig)
	if !verify(pub, raw, signature) {
		return nil, nil, ErrSignature
	}
	return raw, signature, nil
}

// AdminHistory authenticates only administrative records. Data signatures
// remain untrusted. This is the boundary before opening the latest ring.
type AdminHistory struct {
	history History
	root    publicKey
	check   PointValidator
}

// VerifyAdmin checks every authorization and policy with the independently
// pinned root. A key found in the repository cannot establish this pin.
func (h *History) VerifyAdmin(ctx context.Context, pinned ed25519.PublicKey, check PointValidator) (*AdminHistory, error) {
	if h == nil || len(h.entries) == 0 {
		return nil, ErrTransition
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snapshot := *h
	root, err := checkedKey(pinned, check)
	if err != nil {
		return nil, err
	}
	for _, e := range snapshot.entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if e.record.Kind != Data && !verify(root, e.raw, e.signature) {
			return nil, ErrSignature
		}
	}
	return &AdminHistory{history: snapshot, root: root, check: check}, nil
}

// Writer associates a public signing key with the fingerprint of the
// canonical member recipient, as established by the private directory audit.
type Writer struct {
	Member string
	Key    ed25519.PublicKey
}

// SignedHistory verifies public signatures relative to supplied keys. It
// does not attest to the directories, membership, exposure or live access.
type SignedHistory struct {
	history History
	writers map[string]string
}

// Head returns the same immutable public state that the signatures cover.
func (s *SignedHistory) Head() Head { return s.history.Head() }

// WriterFingerprint returns the unique signing fingerprint for a data
// record ID, for comparison with the decrypted data header.
func (s *SignedHistory) WriterFingerprint(id string) (string, bool) {
	fp, ok := s.writers[id]
	return fp, ok
}

// VerifyWriters takes the complete writer roster for each policy record ID,
// even for policies without data. The access adapter must independently
// verify the directory, recipient histories, required rotations and retired
// material outside this chain. Provide an explicit empty roster for a policy
// suspending all writers. No roster is needed for A1 alone.
func (a *AdminHistory) VerifyWriters(ctx context.Context, byPolicy map[string][]Writer) (*SignedHistory, error) {
	if a == nil || len(a.history.entries) == 0 || a.check == nil {
		return nil, ErrCapability
	}
	if int64(len(byPolicy)) != a.history.head.Revision {
		return nil, ErrRole
	}
	seen := make(map[publicKey]bool)
	var active map[publicKey]string
	s := &SignedHistory{history: a.history, writers: make(map[string]string)}
	for _, e := range a.history.entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		switch e.record.Kind {
		case Policy:
			roster, ok := byPolicy[e.id]
			if !ok || (e.record.Revision == 1 && len(roster) == 0) {
				return nil, ErrRole
			}
			if len(roster) > MaxWriters {
				return nil, ErrLimit
			}
			next := make(map[publicKey]string, len(roster))
			members := make(map[string]bool, len(roster))
			for _, w := range roster {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				key, err := checkedKey(w.Key, a.check)
				if err != nil {
					return nil, err
				}
				// Once absent, a seen key has no active owner and cannot
				// return, even under the same member in a later revision.
				if !digest(w.Member) || members[w.Member] || key == a.root ||
					next[key] != "" || (seen[key] && active[key] != w.Member) {
					return nil, ErrRole
				}
				seen[key], members[w.Member], next[key] = true, true, w.Member
			}
			active = next
		case Data:
			for key := range active {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				if verify(key, e.raw, e.signature) {
					if _, matched := s.writers[e.id]; matched {
						return nil, ErrSignature
					}
					s.writers[e.id] = hash(key[:])
				}
			}
			if _, matched := s.writers[e.id]; !matched {
				return nil, ErrSignature
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s, nil
}

// Dispatch describes the exact previously observed parent of one proposed
// ref update. Only explicit creation has no parent. Now must report failure
// on an unavailable or regressing trusted clock.
type Dispatch struct {
	Create           bool
	Parent, Previous string
	Now              func() (time.Time, error)
}

// CheckDispatch checks only the public update shape and deadline, never
// permission to send. The controller must separately enforce the independent
// observation, exact destination, policy expiry, exposure journal, eligibility
// and conditional ref update. Historical verification never calls this method.
func (s *SignedHistory) CheckDispatch(d Dispatch) error {
	if s == nil || len(s.history.entries) == 0 {
		return ErrCapability
	}
	entries := s.history.entries
	first := len(entries) - 1
	if len(entries) == 3 {
		// P1 and D1 must advance the observed A1 in one update.
		first--
	}
	r := entries[first].record
	if d.Create != (first == 0) || d.Parent != r.Parent || d.Previous != r.Previous {
		return ErrDispatch
	}
	if d.Now == nil {
		return ErrCapability
	}
	now, err := d.Now()
	if err != nil || now.IsZero() {
		return ErrCapability
	}
	if r.Kind == Policy {
		r = entries[first-1].record
	}
	// A replacement has its own deadline. An expired predecessor remains
	// frozen until superseded and does not invalidate historical signatures.
	if r.Kind == Authorize && now.Unix() >= r.Deadline {
		return ErrDeadline
	}
	return nil
}
