package access

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func dataHistory(t *testing.T) (*History, *Ring) {
	t.Helper()
	reader := Member{"env1", Reader, ""}
	dirs := []Directory{
		directory(1, 1, north),
		directory(2, 1, north, Member{"env2", Writer, public(3)}),
		directory(3, 2, reader),
		directory(4, 3, reader, Member{"env3", Writer, public(4)}),
		directory(5, 3, reader, Member{"env3", Writer, public(5)}, Member{"env4", Reader, ""}),
	}
	dirs[0].Expires = now - 1
	ring := makeRing(t, dirs[4].Scope, "epoch1", "epoch2", "epoch3")
	h, err := codec.Audit(t.Context(), trust(), ring, records(dirs), View{"env4", now, false}, opener(dirs))
	must(t, err)
	return h, ring
}

func TestWritersByPolicyIncludesSuspensionsAndIndependentCopies(t *testing.T) {
	h, _ := dataHistory(t)
	rosters := h.WritersByPolicy()
	if len(rosters) != 5 || rosters[id(3)] == nil || len(rosters[id(3)]) != 0 || h.Writers(3) == nil || h.Writers(6) != nil {
		t.Fatal("suspended and unknown policies must be distinguishable")
	}
	check := func(revision int64, recipient string, key byte) {
		t.Helper()
		fp := fmt.Sprintf("%x", sha256.Sum256([]byte(recipient)))
		for _, w := range rosters[id(revision)] {
			if w.Member == fp && bytes.Equal(w.Key, syntheticKey(key).Public().(ed25519.PublicKey)) {
				return
			}
		}
		t.Fatal("missing historical member and key association")
	}
	check(1, "env1", 2)
	check(2, "env1", 2)
	check(2, "env2", 3)
	check(4, "env3", 4)
	check(5, "env3", 5)
	if len(rosters[id(2)]) != 2 || len(rosters[id(4)]) != 1 || len(rosters[id(5)]) != 1 {
		t.Fatal("extra historical writers")
	}
	if b, err := json.Marshal(rosters); err == nil || b != nil || fmt.Sprintf("%#v", rosters[id(1)][0]) != "[redacted]" {
		t.Fatal("implicit export of private association")
	}
	clear(rosters[id(1)][0].Key)
	rosters[id(1)][0].Member = ""
	delete(rosters, id(3))
	check(2, "env1", 2)
	rosters = h.WritersByPolicy()
	check(1, "env1", 2)
	if rosters[id(3)] == nil {
		t.Fatal("mutable roster map")
	}
}

func TestOpenDataRequiresVerifiedWriterAndBorrowsOnlyHistoricalIdentity(t *testing.T) {
	ctx := t.Context()
	h, ring := dataHistory(t)
	rosters := h.WritersByPolicy()
	for _, tc := range []struct {
		revision, epoch int64
		signer          byte
	}{
		{1, 1, 2}, {2, 1, 3}, {4, 3, 4}, {5, 3, 5},
	} {
		// Isolate the signature-to-fingerprint boundary from outer framing.
		raw := []byte(fmt.Sprintf("synthetic signed record %d", tc.revision))
		sig := ed25519.Sign(syntheticKey(tc.signer), raw)
		recordID := hashText(append(bytes.Clone(raw), sig...))
		verified := VerifiedData{Scope{channel, tc.revision, tc.epoch}, recordID, id(tc.revision), ""}
		lookup := func(_ context.Context, requested string) (VerifiedData, error) {
			if requested != recordID {
				return VerifiedData{}, privateFailure
			}
			for _, w := range rosters[verified.PolicyID] {
				if ed25519.Verify(w.Key, raw, sig) {
					if verified.WriterFingerprint != "" {
						return VerifiedData{}, privateFailure
					}
					verified.WriterFingerprint = hashText(w.Key)
				}
			}
			if verified.WriterFingerprint == "" {
				return VerifiedData{}, privateFailure
			}
			return verified, nil
		}
		var borrowed []byte
		err := h.OpenData(ctx, ring, recordID, lookup, func(_ context.Context, d VerifiedData, key []byte) error {
			if verified.WriterFingerprint == "" || d != verified || !bytes.Equal(key, secret(fmt.Sprintf("epoch%d", tc.epoch))) {
				t.Fatal("incorrect data context or epoch")
			}
			borrowed = key
			key[0] ^= 1
			return nil
		})
		must(t, err)
		if len(borrowed) == 0 || !bytes.Equal(borrowed, make([]byte, len(borrowed))) {
			t.Fatal("data identity survived callback")
		}
		if !bytes.Equal(ring.secrets[tc.epoch-1], secret(fmt.Sprintf("epoch%d", tc.epoch))) {
			t.Fatal("callback mutated authoritative ring")
		}
		sig[0] ^= 1
		verified.WriterFingerprint = ""
		rejected(t, h.OpenData(ctx, ring, recordID, lookup, func(context.Context, VerifiedData, []byte) error {
			t.Fatal("invalid signature reached the opener")
			return nil
		}))
	}
	rejected(t, h.CheckWriter(5, id(5), public(4)))
}

func TestOpenDataRejectsUnboundRecordsBeforeSecretAccess(t *testing.T) {
	h, ring := dataHistory(t)
	ctx := t.Context()
	valid := VerifiedData{Scope{channel, 4, 3}, id(44), id(4), signingFingerprint(public(4))}
	never := func(context.Context, VerifiedData, []byte) error {
		t.Fatal("invalid context reached the opener")
		return nil
	}
	lookup := func(_ context.Context, recordID string) (VerifiedData, error) {
		if recordID != valid.RecordID {
			return valid, privateFailure
		}
		return valid, nil
	}
	for name, change := range map[string]func(*VerifiedData){
		"wrong record":               func(d *VerifiedData) { d.RecordID = id(99) },
		"wrong channel":              func(d *VerifiedData) { d.Channel = strings.Repeat("a", 32) },
		"wrong policy":               func(d *VerifiedData) { d.PolicyID = id(5) },
		"wrong revision":             func(d *VerifiedData) { d.Revision = 5 },
		"missing revision":           func(d *VerifiedData) { d.Revision = 0 },
		"unverified revision":        func(d *VerifiedData) { d.Revision = 6 },
		"wrong epoch":                func(d *VerifiedData) { d.Epoch = 1 },
		"negative epoch":             func(d *VerifiedData) { d.Epoch = -1 },
		"future epoch":               func(d *VerifiedData) { d.Epoch = 4 },
		"missing signature":          func(d *VerifiedData) { d.WriterFingerprint = "" },
		"member digest":              func(d *VerifiedData) { d.WriterFingerprint = hashText([]byte("env3")) },
		"wrong writer on same epoch": func(d *VerifiedData) { d.WriterFingerprint = signingFingerprint(public(5)) },
		"suspended writers":          func(d *VerifiedData) { d.Revision, d.Epoch, d.PolicyID = 3, 2, id(3) },
	} {
		t.Run(name, func(t *testing.T) {
			bad := valid
			change(&bad)
			rejected(t, h.OpenData(ctx, ring, valid.RecordID, func(context.Context, string) (VerifiedData, error) { return bad, nil }, never))
		})
	}
	rejected(t, h.OpenData(ctx, ring, id(55), lookup, never)) // outside the authorized range
	rejected(t, h.OpenData(ctx, ring, "bad", lookup, never))
	rejected(t, h.OpenData(ctx, ring, valid.RecordID, nil, never))
	rejected(t, h.OpenData(ctx, ring, valid.RecordID, lookup, nil))
	rejected(t, h.OpenData(ctx, nil, valid.RecordID, lookup, never))
	empty, err := codec.Genesis(ctx, trust())
	must(t, err)
	rejected(t, empty.OpenData(ctx, ring, valid.RecordID, lookup, never))
	for _, other := range []*Ring{
		makeRing(t, ring.scope, "epoch1", "epoch2", "epoch9"),
		makeRing(t, ring.scope, "epoch1", "epoch2", "epoch3"),
		makeRing(t, Scope{channel, 1, 1}, "epoch1"),
	} {
		rejected(t, h.OpenData(ctx, other, valid.RecordID, lookup, never))
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	rejected(t, h.OpenData(canceled, ring, valid.RecordID, lookup, never))
	during, cancelLookup := context.WithCancel(ctx)
	defer cancelLookup()
	rejected(t, h.OpenData(during, ring, valid.RecordID, func(context.Context, string) (VerifiedData, error) {
		cancelLookup()
		return valid, nil
	}, never))
	ring.Destroy()
	rejected(t, h.OpenData(ctx, ring, valid.RecordID, lookup, never))
}

func TestOpenDataCleansUpOnFailureAndCancellationInRecovery(t *testing.T) {
	ctx := t.Context()
	d := directory(1, 1, north)
	d.Expires = now
	dirs := []Directory{d}
	ring := makeRing(t, d.Scope, "epoch1")
	h, err := codec.Audit(ctx, trust(), ring, records(dirs), View{"safe1", now, true}, opener(dirs))
	must(t, err)
	lookup := func(_ context.Context, r string) (VerifiedData, error) {
		return VerifiedData{d.Scope, r, id(1), signingFingerprint(north.WriterKey)}, nil
	}
	for _, want := range []Error{ErrPrivateIO, ErrCanceled} {
		run, cancel := context.WithCancel(ctx)
		var borrowed []byte
		err := h.OpenData(run, ring, id(99), lookup, func(_ context.Context, _ VerifiedData, key []byte) error {
			borrowed = key
			if want == ErrCanceled {
				cancel()
				return nil
			}
			return privateFailure
		})
		cancel()
		if err != want || len(borrowed) == 0 || !bytes.Equal(borrowed, make([]byte, len(borrowed))) {
			t.Fatal("restricted audit did not sanitize failure or clear identity")
		}
	}
}
