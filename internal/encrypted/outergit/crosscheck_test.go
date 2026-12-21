package outergit

// Exercise the real incremental verifier through the receive-only callback.
// The fixture uses signed opaque payloads, never a live authority.
import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

func TestDraftTwoReceiveHolds(t *testing.T) {
	var corpus struct {
		Stories map[string]struct {
			Channel, Ref, Outer string
			Keys                map[string]string `json:"signing_keys"`
			Frames              []struct {
				Record, Signature, OID string
				ID                     string `json:"record_id"`
				Payload                map[string]string
			}
		}
	}
	raw, err := os.ReadFile("../../../tools/encrypted-transport/vectors.json")
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(raw)) != "d0ea385eb3b76a848a2fa70bec3b60415ab8545905905664bc9333a0d5f0c6dd" || json.Unmarshal(raw, &corpus) != nil {
		t.Fatal("unreviewed corpus")
	}
	s := corpus.Stories["worked"]
	root, err := hex.DecodeString(s.Keys["admin"])
	if err != nil || len(root) != 32 || len(s.Frames) != 9 {
		t.Fatal("fixture setup")
	}
	points := func(k [32]byte) error {
		if k != [32]byte(root) {
			return wire.ErrKey
		}
		return nil
	}
	floor := wire.RestrictiveFloor{OID: s.Frames[2].OID, ID: s.Frames[2].ID, PolicyID: s.Frames[1].ID, Sequence: 3, Revision: 1, Epoch: 1}
	binding := Binding{Destination: [32]byte{1}, Ref: s.Ref, Format: gitraw.SHA256}
	pin := wire.Binding{Channel: s.Channel, Ref: s.Ref, Outer: s.Outer}
	limits := wire.Limits{Records: 128, Bytes: 2 << 20}
	for _, tc := range []struct {
		name          string
		order         []int
		badSignature  int
		failAfterWalk bool
		want          []int64
	}{
		{"illegal-data", []int{4, 6}, 0, false, []int64{4}},
		{"unrelated-policy", []int{4, 8}, 0, false, []int64{4}},
		{"bad-policy-signature", []int{4, 5}, 5, false, []int64{4}},
		{"bad-later-authorization", []int{4, 5, 6, 7}, 7, false, []int64{4, 5}},
		{"untrusted-authorization", []int{4}, 4, false, nil},
		{"later-audit-failure", []int{4, 5, 6, 7, 8, 9}, 0, true, []int64{4, 5, -7, -8}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &batchView{objects: make(objectSet)}
			for _, seq := range append([]int{1, 2, 3}, tc.order...) {
				f := s.Frames[seq-1]
				rec, e := wire.ParseRecord([]byte(f.Record))
				if e != nil {
					t.Fatal(e)
				}
				sig, e := hex.DecodeString(f.Signature)
				if e != nil {
					t.Fatal(e)
				}
				if seq == tc.badSignature {
					sig[0] ^= 1
				}
				env := Envelope{Kind: Kind(rec.Kind), Record: []byte(f.Record), Signature: sig, Payloads: map[string][]byte{}}
				for path, encoded := range f.Payload {
					b, e := hex.DecodeString(encoded)
					if e != nil {
						t.Fatal(e)
					}
					env.Payloads[path] = b
				}
				v.tip, e = v.objects.build(binding.Format, v.tip, env)
				if e != nil {
					t.Fatal(e)
				}
				if seq <= 3 && v.tip != f.OID {
					t.Fatal("wrong synthetic floor")
				}
			}
			var got []int64
			var verifier *wire.RestrictiveVerifier
			begin := func(ctx context.Context, b Binding, oid string) (Step, error) {
				if b != binding || oid != floor.OID {
					return nil, ErrChanged
				}
				var err error
				verifier, err = wire.NewRestrictiveVerifier(pin, limits, root, points, floor)
				if err != nil {
					return nil, err
				}
				return func(ctx context.Context, e Entry) error {
					rec, err := wire.ParseRecord(e.Record)
					if err != nil {
						return err
					}
					c := wire.Commit{OID: e.ID, Parent: e.Parent, Record: e.Record, Signature: e.Signature}
					for _, f := range rec.Files {
						c.Payloads = append(c.Payloads, wire.Blob{Path: f.Path, Body: bytes.NewReader(e.Payloads[f.Path])})
					}
					hold, err := verifier.Step(ctx, c)
					if err != nil {
						return err
					}
					if hold != nil {
						seq := hold.Sequence
						if hold.ID != s.Frames[seq-1].ID || hold.OID != e.ID {
							t.Fatal("unbound hold")
						}
						if hold.PreventiveOnly {
							seq = -seq
						}
						got = append(got, seq)
					}
					return nil
				}, nil
			}
			finished := false
			client := Client{Binding: binding, Transport: v, Verify: func(_ context.Context, _ Binding, _ []Entry) error {
				if verifier == nil || verifier.Finish() != nil {
					t.Fatal("invalid restriction stream")
				}
				finished = true
				// Fail the subsequent, separate full audit. No prefix can be promoted.
				return ErrUnverified
			}}
			tip, err := client.Receive(t.Context(), floor.OID, begin)
			if err == nil || tip != "" || finished != tc.failAfterWalk || !slices.Equal(got, tc.want) {
				t.Fatalf("failure=%v finished=%t holds=%v", err, finished, got)
			}
		})
	}
}
