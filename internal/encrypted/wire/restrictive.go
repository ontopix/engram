package wire

import (
	"context"
	"crypto/ed25519"
)

// RestrictiveFloor is the public part of an independently authenticated
// checkpoint for the pinned binding and root. Its data prefix must already
// be audited. An exact pending A1 can also anchor a new channel. Creation
// alone is reserved for an independently approved creation binding before
// A1. Neither a repository claim nor a Restriction can supply this trust.
type RestrictiveFloor struct {
	Creation                  bool
	OID, ID, PolicyID         string
	Sequence, Revision, Epoch int64
}

func (f RestrictiveFloor) valid(outer string) bool {
	if f.Creation {
		return f == (RestrictiveFloor{Creation: true})
	}
	if !oid(outer, f.OID) || !digest(f.ID) {
		return false
	}
	if f.Sequence == 1 {
		return f.PolicyID == "" && f.Revision == 0 && f.Epoch == 0
	}
	return f.Sequence >= 3 && digest(f.PolicyID) && f.Epoch > 0 &&
		f.Epoch <= MaxEpoch && f.Revision >= f.Epoch
}

// Restriction is an authenticated administrative hold only. Kind is Authorize
// (freeze) or Policy (deny older policies). PolicyID is the policy in effect
// after this record. Target and Deadline apply only to Authorize.
//
// PreventiveOnly means that data since the trusted floor still needs writer
// verification and inner audit. In that case only stop use for investigation.
// No result here establishes access, a checkpoint, or successful observation.
type Restriction struct {
	Kind                      string
	OID, ID, PolicyID         string
	Sequence, Revision, Epoch int64
	Target                    string
	Deadline                  int64
	PreventiveOnly            bool
}

// RestrictiveVerifier consumes one complete outer stream from A1, oldest
// first. Use it serially. It retains neither a History nor payload readers.
// Copies share the same cursor and terminal failure.
type RestrictiveVerifier struct {
	*restrictiveState
}

type restrictiveState struct {
	scan       *chainScan
	root       publicKey
	floor      RestrictiveFloor
	preventive bool
	stopped    error
}

// NewRestrictiveVerifier takes pins supplied together by the trusted
// controller. The zero floor is invalid. All records, including the prefix
// through the floor, count against the same budgets.
func NewRestrictiveVerifier(pin Binding, limits Limits, root ed25519.PublicKey, check PointValidator, floor RestrictiveFloor) (*RestrictiveVerifier, error) {
	scan, err := newChainScan(pin, limits)
	if err != nil {
		return nil, err
	}
	if !floor.valid(pin.Outer) {
		return nil, ErrLink
	}
	if floor.Sequence > limits.Records {
		return nil, ErrLimit
	}
	key, err := checkedKey(root, check)
	if err != nil {
		return nil, err
	}
	return &RestrictiveVerifier{&restrictiveState{scan: scan, root: key, floor: floor}}, nil
}

// Step consumes one adapter-checked Commit and reads each payload once.
// Persist each non-nil hold under the pinned binding before requesting the
// next commit. Keep it even if later steps, Finish, or the full audit fail.
// No hold is emitted through the floor or for a data record itself.
func (v *RestrictiveVerifier) Step(ctx context.Context, c Commit) (*Restriction, error) {
	if v == nil || v.restrictiveState == nil {
		return nil, ErrTransition
	}
	if v.stopped != nil {
		return nil, v.stopped
	}
	// No reader callback can advance a partially checked candidate.
	v.stopped = ErrTransition
	before := v.scan.head
	e, err := v.scan.step(ctx, c)
	if err == nil && e.record.Kind != Data && !verify(v.root, e.raw, e.signature) {
		err = ErrSignature
	}
	h := v.scan.head
	if err == nil && h.Sequence == v.floor.Sequence {
		if h.OID != v.floor.OID || h.ID != v.floor.ID || h.PolicyID != v.floor.PolicyID ||
			h.Revision != v.floor.Revision || h.Epoch != v.floor.Epoch {
			err = ErrLink
		}
	}
	if err == nil {
		err = ctx.Err()
	}
	v.stopped = err
	if err != nil {
		return nil, err
	}
	if h.Sequence <= v.floor.Sequence || h.Sequence == 2 {
		return nil, nil
	}
	kind := e.record.Kind
	if kind == Data {
		v.preventive = true
		if before.Sequence != 2 {
			return nil, nil
		}
		// P1 is eligible only with its structural D1. Report the signed
		// P1 coordinates, never the unverified D1 as a policy or tip.
		h, kind = before, Policy
	}
	return &Restriction{
		Kind: kind, OID: h.OID, ID: h.ID, PolicyID: h.PolicyID,
		Sequence: h.Sequence, Revision: h.Revision, Epoch: h.Epoch,
		Target: h.Target, Deadline: h.Deadline, PreventiveOnly: v.preventive,
	}, nil
}

// Finish is mandatory at clean EOF. It detects a missing floor, an empty
// stream and a truncated P1/D1 pair. It never returns a history or releases
// a hold. On an adapter failure discard the verifier and keep prior holds.
func (v *RestrictiveVerifier) Finish() error {
	if v == nil || v.restrictiveState == nil {
		return ErrTransition
	}
	if v.stopped != nil {
		return v.stopped
	}
	if err := v.scan.finish(); err != nil {
		v.stopped = err
	} else if v.scan.head.Sequence < v.floor.Sequence {
		v.stopped = ErrLink
	} else {
		v.stopped = ErrTransition
		return nil
	}
	return v.stopped
}
