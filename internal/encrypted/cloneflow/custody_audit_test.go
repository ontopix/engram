//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// The private host supplies the exact frozen base. Read-back adds precisely
// one A/P pair and the previous audit commitment. Neither path takes a grant.
type custodyOrder struct {
	Base, Authorization, Head           evidence.Checkpoint
	Recipient, Directory, PreviousAudit string
	PolicyExpires                       int64
}

// The host checks its independent mandate before opening and again before
// completion. The synthetic clock is stationary for one isolated inspection.
type custodyAuthority func(context.Context, custodyOrder) (int64, error)

func custodyScope(rec wire.Record) access.Scope {
	return access.Scope{Channel: rec.Channel, Revision: rec.Revision, Epoch: rec.Epoch}
}

// custodyAudit borrows an immutable, complete line. Its only result is a
// private digest. No clone journal, observation, checkout or data handle is
// available here. Only the outgoing controller can request private staging.
func custodyAudit(ctx context.Context, r *Reader, line []outergit.Entry, identity []byte, retired []access.Retirement,
	order custodyOrder, authorize custodyAuthority, change *custodyReplacement) (string, error) {
	if authorize == nil || retired == nil || r == nil || order.Base.Binding != r.binding || order.Head.Binding != r.binding ||
		order.Base.Sequence < 3 || order.Base.Target != "" || order.Head.Target != "" || int64(len(line)) != order.Head.Sequence {
		return "", ErrTrust
	}
	at, err := authorize(ctx, order)
	if err != nil || at <= 0 || ctx.Err() != nil {
		return "", ErrTrust
	}
	incoming := order.Base != order.Head
	if incoming {
		a := order.Authorization
		if change != nil || a.Binding != r.binding || a.Target == "" || a.Sequence != order.Base.Sequence+1 ||
			order.Head.Sequence != a.Sequence+1 || order.Head.Epoch != order.Base.Epoch+1 ||
			order.Head.Record != order.Head.Policy || order.PreviousAudit == "" || order.Directory == "" || at >= order.PolicyExpires {
			return "", ErrTrust
		}
	} else if order.Authorization != (evidence.Checkpoint{}) || order.PreviousAudit != "" || order.Directory != "" || at < order.PolicyExpires {
		return "", ErrTrust
	}

	admin, err := r.profile.VerifyAdmin(ctx, r.wirePin(), limits(), line)
	if err != nil {
		return "", ErrAudit
	}
	records := make([]wire.Record, len(line))
	ids := make([]string, len(line))
	var policies []access.Policy
	controls := map[string]outergit.Entry{}
	for i, entry := range line {
		rec, err := wire.ParseRecord(entry.Record)
		if err != nil {
			return "", ErrAudit
		}
		id, err := wire.RecordID(entry.Record, entry.Signature)
		if err != nil {
			return "", ErrAudit
		}
		records[i], ids[i] = rec, id
		if rec.Kind == wire.Policy {
			keys, err := ageprovider.StanzaCount(entry.Payloads["keys.age"])
			if err != nil {
				return "", ErrAudit
			}
			directory, err := ageprovider.StanzaCount(entry.Payloads["access.age"])
			if err != nil || directory != 1 {
				return "", ErrAudit
			}
			policies = append(policies, access.Policy{Scope: custodyScope(rec), ID: id, KeyStanzas: keys,
				AccessStanzas: directory, Superseded: i >= 2 && records[i-2].Kind == wire.Authorize})
			controls[id] = entry
		}
	}
	// Reject an unapproved line before using even the offline identity.
	if len(policies) == 0 || line[len(line)-1].ID != order.Head.Commit || ids[len(ids)-1] != order.Head.Record ||
		line[order.Base.Sequence-1].ID != order.Base.Commit || ids[order.Base.Sequence-1] != order.Base.Record ||
		policies[len(policies)-1].ID != order.Head.Policy {
		return "", ErrChanged
	}
	if incoming && (line[len(line)-2].ID != order.Authorization.Commit || ids[len(ids)-2] != order.Authorization.Record) {
		return "", ErrChanged
	}
	opener, err := r.age.Recipient(ctx, identity)
	if err != nil || hash([]byte(opener)) != order.Recipient {
		return "", ErrTrust
	}
	codec, err := r.profile.Codec(r.age)
	if err != nil {
		return "", ErrTrust
	}
	last := policies[len(policies)-1]
	raw, err := r.age.Decrypt(ctx, ageprovider.Keyring, last.KeyStanzas, identity, source(controls[last.ID].Payloads["keys.age"]))
	if err != nil {
		return "", ErrAudit
	}
	defer clear(raw)
	ring, err := codec.ParseRing(ctx, last.Scope, raw)
	if err != nil {
		return "", ErrAudit
	}
	defer ring.Destroy()
	trust := access.Trust{Channel: r.binding.Channel, Administrator: r.admin, Retired: retired}
	view := access.View{Recipient: opener, Now: at, RecoveryAudit: true}
	var active access.Directory
	history, err := codec.Audit(ctx, trust, ring, policies, view, func(ctx context.Context, p access.Policy, key []byte) ([]byte, error) {
		body, err := r.age.Decrypt(ctx, ageprovider.SingleControl, 1, key, source(controls[p.ID].Payloads["access.age"]))
		if err != nil {
			return nil, ErrAudit
		}
		if p.ID == last.ID {
			active, err = codec.ParseDirectory(ctx, last.Scope, body)
			if err != nil || active.Recovery != opener || active.Expires != order.PolicyExpires ||
				incoming && (len(active.Members) != 0 || hash(body) != order.Directory) {
				clear(body)
				return nil, ErrAudit
			}
		}
		return body, nil
	})
	if err != nil {
		return "", ErrAudit
	}
	writers := make(map[string][]wire.Writer, len(policies))
	for id, roster := range history.WritersByPolicy() {
		writers[id] = make([]wire.Writer, len(roster))
		for j, w := range roster {
			writers[id][j] = wire.Writer{Member: w.Member, Key: w.Key}
		}
	}
	signed, err := admin.VerifyWriters(ctx, writers)
	if err != nil || signed.Head().Frozen {
		return "", ErrAudit
	}
	replay := custodyReplay{history: history, ring: ring, signed: signed}
	var policy, tip, digest string
	sum := sha256.New()
	fmt.Fprintln(sum, "engram-e5-custody", r.binding.Channel, r.binding.Root, r.binding.Destination)
	for i, rec := range records {
		switch rec.Kind {
		case wire.Policy:
			policy = ids[i]
		case wire.Data:
			if rec.Policy != policy {
				return "", ErrAudit
			}
			if err := replay.custodyData(ctx, r, rec, ids[i], line[i]); err != nil {
				return "", err
			}
			span := replay.previous.Range()
			tip = span.Tip.String()
			fmt.Fprintln(sum, replay.previous.OperationID(), span.Base.String(), tip, span.Digest, span.Length)
		}
		cp := evidence.Checkpoint{Binding: r.binding, Sequence: rec.Sequence, Commit: line[i].ID, Record: ids[i],
			Policy: policy, Revision: rec.Revision, Epoch: rec.Epoch, Tip: tip, Target: rec.Target, Deadline: rec.Deadline}
		fmt.Fprintln(sum, cp.Commit, cp.Record)
		if rec.Sequence == order.Base.Sequence {
			digest = hex.EncodeToString(sum.Sum(nil))
			if cp != order.Base || incoming && digest != order.PreviousAudit {
				return "", ErrChanged
			}
		}
		if incoming && rec.Sequence == order.Authorization.Sequence && cp != order.Authorization ||
			rec.Sequence == order.Head.Sequence && cp != order.Head {
			return "", ErrChanged
		}
	}
	if replay.previous == nil || digest == "" {
		return "", ErrAudit
	}
	if checked, err := authorize(ctx, order); err != nil || checked != at || ctx.Err() != nil {
		return "", ErrTrust
	}
	if change != nil {
		if err := change.custodyStage(ctx, r, order, at, digest, history, active, raw); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// The verified range never leaves the private audit stack. The previous
// range carries the complete operation inventory through policy changes.
type custodyReplay struct {
	history  *access.History
	ring     *access.Ring
	signed   *wire.SignedHistory
	previous *bundle.Verified
}

func (s *custodyReplay) custodyData(ctx context.Context, r *Reader, rec wire.Record, id string, entry outergit.Entry) error {
	lookup := func(_ context.Context, requested string) (access.VerifiedData, error) {
		fp, ok := s.signed.WriterFingerprint(requested)
		if !ok || id != requested {
			return access.VerifiedData{}, ErrTrust
		}
		return access.VerifiedData{Scope: custodyScope(rec), RecordID: id, PolicyID: rec.Policy, WriterFingerprint: fp}, nil
	}
	var verified *bundle.Verified
	var invalidHistory bool
	err := s.history.OpenData(ctx, s.ring, id, lookup, func(ctx context.Context, d access.VerifiedData, key []byte) error {
		parts := make([]bundle.Part, len(rec.Files))
		for j, file := range rec.Files {
			parts[j] = bundle.Part{Path: file.Path, Length: file.Size, Digest: file.SHA256, Data: entry.Payloads[file.Path]}
		}
		binding := bundle.Binding{Channel: d.Channel, Policy: d.PolicyID, Writer: d.WriterFingerprint}
		opened, err := r.data.Open(ctx, binding, parts, func(ctx context.Context, in io.Reader, out io.Writer) error {
			body, err := r.age.Decrypt(ctx, ageprovider.Data, 1, key, io.NopCloser(in))
			if err != nil {
				return ErrAudit
			}
			defer clear(body)
			_, err = out.Write(body)
			return err
		})
		if err != nil {
			return ErrAudit
		}
		verified, err = r.data.Verify(ctx, opened, s.previous, nil)
		invalidHistory = errors.Is(err, bundle.ErrHistory)
		return err
	})
	if invalidHistory {
		return errInnerHistory
	}
	if err != nil || verified == nil || string(verified.Range().Format()) != r.binding.Inner {
		return ErrAudit
	}
	s.previous = verified
	return nil
}
