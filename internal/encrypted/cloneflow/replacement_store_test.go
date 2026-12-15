//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/journalstore"
	"github.com/ontopix/engram/internal/encrypted/labsign"
)

// receipts.Journal is deliberately restricted to a single handover. Use
// evidence's native migration phases with separate, test-only sealed images.
// All callers are serialized. Only public commitments and private signed
// packets enter these images, never a key, plaintext range or object.
type replacementPacket struct {
	Nonce          string
	Request, Reply []byte
}

type replacementStep struct {
	Number           int // zero for A1, one for the atomic P1/D1 pair
	Parent, Head     evidence.Checkpoint
	Operation, Audit string
}

// Private fingerprints from the reviewed keyring, including the offline
// recipient. Only P1/D1 transfers keys. A lost ref update cannot erase this
// inventory or the marker that every listed recipient may have received K1.
type replacementRoster struct {
	Writer, Reader, Custodian string
	EpochKey, Proofs          string
	Epoch, Expires            int64
}

type replacementImage struct {
	Local       evidence.Peer
	Manifest    evidence.Migration
	Ranges      []evidence.Range
	Packets     map[string]replacementPacket
	Steps       []replacementStep
	Approved    []replacementStep
	Roster      replacementRoster
	Initial     evidence.Plan
	Instruction string
	ExposedAt   int64
}

type replacementStore struct {
	dir      string
	slot     *witness
	local    evidence.Peer
	manifest evidence.Migration
}

func (s replacementStore) transaction(ctx context.Context, create bool, edit func(*replacementImage) (bool, error)) error {
	store, anchor, err := journalstore.Data(s.dir, s.slot)
	if err != nil {
		return ErrTrust
	}
	old, err := anchor.Load(ctx)
	if err != nil || create != (old.Generation == 0) {
		return ErrTrust
	}
	raw, err := store.Load(ctx)
	if err != nil {
		return ErrTrust
	}
	img := replacementImage{Local: s.local, Manifest: s.manifest, Packets: map[string]replacementPacket{}}
	if !create {
		img = replacementImage{}
		if sha256.Sum256(raw) != old.Digest || json.Unmarshal(raw, &img) != nil || img.Local != s.local || img.Manifest != s.manifest || img.Packets == nil {
			return ErrTrust
		}
	}
	write, err := edit(&img)
	if err != nil {
		return err
	}
	m := s.manifest
	got, err := evidence.BindManifest(m.Source, m.Target, m.Mandate, img.Ranges)
	if err != nil || got != m {
		return ErrTrust
	}
	if !write {
		return ctx.Err()
	}
	raw, err = json.Marshal(img)
	if err != nil {
		return ErrTrust
	}
	next := datajournal.Seal{Generation: old.Generation + 1, Digest: sha256.Sum256(raw)}
	return store.CompareAndSwap(ctx, old, next, raw)
}

func (s replacementStore) read(ctx context.Context) (replacementImage, error) {
	var out replacementImage
	err := s.transaction(ctx, false, func(img *replacementImage) (bool, error) { out = *img; return false, nil })
	if err != nil {
		return replacementImage{}, err
	}
	return out, nil
}

func (s replacementStore) Reserve(ctx context.Context, id, nonce string, request []byte) (bool, error) {
	fresh := false
	err := s.transaction(ctx, false, func(img *replacementImage) (bool, error) {
		if p, ok := img.Packets[id]; ok {
			if p.Nonce != nonce || !bytes.Equal(request, p.Request) {
				return false, ErrTrust
			}
			return false, nil
		}
		for _, p := range img.Packets {
			if p.Nonce == nonce {
				return false, ErrTrust
			}
		}
		if id == "" || nonce == "" || len(request) == 0 {
			return false, ErrTrust
		}
		img.Packets[id] = replacementPacket{Nonce: nonce, Request: bytes.Clone(request)}
		fresh = true
		return true, nil
	})
	return fresh && err == nil, err
}

func (s replacementStore) Load(ctx context.Context, id string) ([]byte, []byte, error) {
	img, err := s.read(ctx)
	p, ok := img.Packets[id]
	if err != nil || !ok {
		return nil, nil, ErrTrust
	}
	return p.Request, p.Reply, nil
}

func (s replacementStore) Complete(ctx context.Context, id string, req, reply []byte) error {
	return s.transaction(ctx, false, func(img *replacementImage) (bool, error) {
		p, ok := img.Packets[id]
		if !ok || !bytes.Equal(req, p.Request) || len(reply) == 0 || p.Reply != nil && !bytes.Equal(p.Reply, reply) {
			return false, ErrTrust
		}
		if p.Reply != nil {
			return false, nil
		}
		p.Reply = bytes.Clone(reply)
		img.Packets[id] = p
		return true, nil
	})
}

// An attempted dispatch cannot confirm a prior intent, even when supplied
// with an audit digest. All data steps must match the independent preflight.
func (s replacementStore) dispatch(ctx context.Context, step replacementStep, at int64) error {
	return s.transaction(ctx, false, func(img *replacementImage) (bool, error) {
		n := step.Number
		if n < 0 || n > len(img.Ranges) || step.Head.Binding != img.Manifest.Target ||
			step.Audit != "" || len(img.Steps) != n || at <= 0 {
			return false, ErrTrust
		}
		if n == 0 {
			if step.Parent != (evidence.Checkpoint{}) || step.Head.Sequence != 1 || step.Head.Target == "" || step.Operation != "" {
				return false, ErrTrust
			}
		} else if len(img.Approved) != len(img.Ranges) || img.Approved[n-1] != step ||
			img.Steps[n-1].Head != step.Parent || img.Steps[n-1].Audit == "" || step.Operation == "" ||
			step.Head.Sequence != int64(n+2) || step.Head.Tip != img.Ranges[n-1].Tip || step.Parent.Tip != img.Ranges[n-1].Base {
			return false, ErrTrust
		}
		if n == 1 {
			p := img.Initial
			packet := img.Packets[p.ID]
			if img.ExposedAt != 0 || img.Roster.Epoch != step.Head.Epoch || img.Roster.EpochKey == "" ||
				p.Subject != step.Head || p.Verification.Authorization != step.Parent || p.Verification.Phase != "migration-initial" ||
				at >= min(p.Expires, step.Parent.Deadline, img.Roster.Expires) || packet.Reply != nil ||
				len(packet.Request) == 0 || hash(packet.Request) != img.Instruction {
				return false, ErrTrust
			}
			img.ExposedAt = at
		}
		img.Steps = append(img.Steps, step)
		return true, nil
	})
}

// Only the successful independent read-back path can settle an attempt.
func (s replacementStore) confirm(ctx context.Context, step replacementStep) error {
	return s.transaction(ctx, false, func(img *replacementImage) (bool, error) {
		n := step.Number
		pending := step
		pending.Audit = ""
		if n < 0 || n >= len(img.Steps) || len(img.Steps) != n+1 || img.Steps[n] != pending ||
			step.Audit == "" || n > 0 && img.ExposedAt == 0 {
			return false, ErrTrust
		}
		img.Steps[n] = step
		return true, nil
	})
}

type replacementPeer struct {
	*peer
	log replacementStore
}

func replacementIdentity(t *testing.T, profile labsign.Profile, pins map[evidence.Peer]ed25519.PublicKey, role string) *replacementPeer {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(nil)
	must(t, err)
	t.Cleanup(func() { clear(key) })
	id := evidence.Peer{Role: role, Fingerprint: hash(pub)}
	pins[id] = pub
	return &replacementPeer{peer: &peer{self: id, key: key, pins: pins, profile: profile}}
}

func (p *replacementPeer) bind(t *testing.T, m evidence.Migration, ranges []evidence.Range) {
	t.Helper()
	p.log = replacementStore{dir: private(t), slot: &witness{}, local: p.self, manifest: m}
	must(t, p.log.transaction(t.Context(), true, func(img *replacementImage) (bool, error) {
		img.Ranges = slices.Clone(ranges)
		return true, nil
	}))
}

// Reuse the strict evidence signing boundary and synthetic clock from W.
// The two instructions have different IDs but share the same role pins,
// operation, manifest and controller-wide nonce domain.
func (p *replacementPeer) controller(plan evidence.Plan, at int64) (evidence.Controller, *custodyHost) {
	local := *p.peer
	local.plan = plan
	host := &custodyHost{peer: &local, at: at}
	return evidence.Controller{Host: host, Store: p.log}, host
}
