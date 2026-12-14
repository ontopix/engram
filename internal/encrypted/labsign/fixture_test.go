package labsign

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

var (
	binding = wire.Binding{Channel: "0123456789abcdef0123456789abcdef", Ref: "refs/heads/lab", Outer: "sha256"}
	budget  = wire.Limits{Records: 6, Bytes: 1 << 16}
)

// Synthetic seeds, opaque payloads and an exact allowlist of generated
// points. No external provider can be substituted through the public API.
func key(label byte) ed25519.PrivateKey {
	return ed25519.NewKeyFromSeed(bytes.Repeat([]byte{label}, ed25519.SeedSize))
}

func pub(label byte) ed25519.PublicKey { return key(label).Public().(ed25519.PublicKey) }

func digest(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func require[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

type story struct {
	line    []outergit.Entry
	rosters map[string][]wire.Writer
	points  map[point]error
}

func (s *story) provider(context.Context) wire.PointValidator {
	return func(k point) error {
		err, known := s.points[k]
		if !known {
			return wire.ErrKey
		}
		return err
	}
}

func (s *story) profile(t *testing.T) Profile {
	t.Helper()
	return require(newProfile(t.Context(), pub(1), s.provider))
}

func (s *story) id(i int) string {
	return require(wire.RecordID(s.line[i].Record, s.line[i].Signature))
}

func (s *story) floor() wire.RestrictiveFloor {
	return wire.RestrictiveFloor{OID: s.line[2].ID, ID: s.id(2), PolicyID: s.id(1), Sequence: 3, Revision: 1, Epoch: 1}
}

func fixture() *story {
	s := &story{rosters: make(map[string][]wire.Writer), points: make(map[point]error)}
	var parent, previous, policy string
	add := func(r wire.Record, signer byte, payloads ...string) {
		r.Binding, r.Sequence = binding, int64(len(s.line)+1)
		r.Parent, r.Previous, r.Policy = parent, previous, policy
		e := outergit.Envelope{Kind: outergit.Kind(r.Kind), Payloads: map[string][]byte{}}
		for i, b := range payloads {
			path := "parts/00000000"
			if r.Kind == wire.Policy {
				path = []string{"access.age", "keys.age"}[i]
			}
			e.Payloads[path] = []byte(b)
			r.Files = append(r.Files, wire.File{Path: path, Size: int64(len(b)), SHA256: digest([]byte(b))})
		}
		e.Record = require(r.MarshalText())
		e.Signature = ed25519.Sign(key(signer), e.Record)
		s.points[point(pub(signer))], s.points[point(e.Signature)] = nil, nil
		id := require(outergit.CommitID(gitraw.SHA256, parent, e))
		s.line = append(s.line, outergit.Entry{ID: id, Parent: parent, Envelope: e})
		parent, previous = id, require(wire.RecordID(e.Record, e.Signature))
	}
	for i, label := range []string{"1", "2"} {
		rev, writer := int64(i+1), byte(i+2)
		a, k := "access"+label, "keys"+label
		target := require(wire.PolicyTarget([]byte(a), []byte(k)))
		add(wire.Record{Kind: wire.Authorize, Revision: rev - 1, Epoch: rev - 1, Deadline: 100, Target: target}, 1)
		add(wire.Record{Kind: wire.Policy, Revision: rev, Epoch: rev}, 1, a, k)
		policy = previous
		s.rosters[policy] = []wire.Writer{{Member: digest([]byte(label)), Key: pub(writer)}}
		add(wire.Record{Kind: wire.Data, Revision: rev, Epoch: rev}, writer, "data"+label)
	}
	return s
}
