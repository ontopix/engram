package wire

import (
	"bytes"
	"crypto/ed25519"
	"fmt"
	"testing"
)

// All fixtures are synthetic. Labels stand in for opaque payloads, and
// sequential numbers for previously checked outer commit IDs. No Git, age,
// real identity, system clock or external dependency is involved.
const (
	rootKey  byte = 1
	northKey byte = 2
	southKey byte = 3
	deadline      = 100
)

var (
	binding = Binding{"0123456789abcdef0123456789abcdef", "refs/heads/wire", "sha1"}
	budget  = Limits{Records: 100, Bytes: 1 << 20}
)

func syntheticKey(n byte) ed25519.PrivateKey {
	return ed25519.NewKeyFromSeed(bytes.Repeat([]byte{n}, ed25519.SeedSize))
}

func public(n byte) ed25519.PublicKey {
	return syntheticKey(n).Public().(ed25519.PublicKey)
}

// Exact allowlist derived only from known synthetic seeds. This is not a
// generic point parser and never accepts a point supplied by the transcript.
func knownPoints(keys ...byte) PointValidator {
	known := make(map[publicKey]bool)
	for _, id := range keys {
		known[publicKey(public(id))] = true
	}
	return func(key publicKey) error {
		if !known[key] {
			return ErrKey
		}
		return nil
	}
}

func writer(n byte) Writer {
	return Writer{Member: hash([]byte{n}), Key: public(n)}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

type fixture struct {
	pin             Binding
	chain           []Commit
	policy          string
	revision, epoch int64
	rosters         map[string][]Writer
}

func empty() *fixture {
	return &fixture{pin: binding, rosters: make(map[string][]Writer)}
}

func genesis() *fixture {
	f := empty()
	f.authorize("")
	f.policyChange("", 1, northKey)
	f.data(northKey)
	return f
}

func (f *fixture) append(r Record, signer byte, payloads ...string) {
	r.Binding, r.Policy = f.pin, f.policy
	r.Sequence = int64(len(f.chain) + 1)
	if n := len(f.chain); n > 0 {
		r.Parent = f.chain[n-1].OID
		r.Previous = f.id(n - 1)
	}
	width := 40
	if f.pin.Outer == "sha256" {
		width = 64
	}
	c := Commit{OID: fmt.Sprintf("%0*x", width, r.Sequence), Parent: r.Parent}
	for i, data := range payloads {
		name := "parts/00000000"
		if r.Kind == Policy {
			name = []string{"access.age", "keys.age"}[i]
		}
		r.Files = append(r.Files, File{name, int64(len(data)), hash([]byte(data))})
		c.Payloads = append(c.Payloads, Blob{name, bytes.NewReader([]byte(data))})
	}
	c.Record = must(r.MarshalText())
	c.Signature = ed25519.Sign(syntheticKey(signer), c.Record)
	f.chain = append(f.chain, c)
}

func (f *fixture) id(i int) string {
	c := f.chain[i]
	return must(RecordID(c.Record, c.Signature))
}

func (f *fixture) authorize(label string) {
	target := must(PolicyTarget([]byte("abc"+label), []byte("xyz"+label)))
	f.append(Record{Kind: Authorize, Revision: f.revision, Epoch: f.epoch, Target: target, Deadline: deadline}, rootKey)
}

func (f *fixture) policyChange(label string, epoch int64, writers ...byte) {
	f.revision++
	f.epoch = epoch
	f.append(Record{Kind: Policy, Revision: f.revision, Epoch: f.epoch}, rootKey, "abc"+label, "xyz"+label)
	f.policy = f.id(len(f.chain) - 1)
	f.rosters[f.policy] = nil
	for _, id := range writers {
		f.rosters[f.policy] = append(f.rosters[f.policy], writer(id))
	}
}

func (f *fixture) data(signer byte) {
	f.append(Record{Kind: Data, Revision: f.revision, Epoch: f.epoch}, signer, "payload")
}

// Rewrite a canonical record and sign the mutation to isolate semantic
// failures from failed Ed25519 verification.
func (f *fixture) edit(i int, signer byte, change func(*Record)) {
	c := &f.chain[i]
	r := must(ParseRecord(c.Record))
	change(&r)
	c.Record = must(r.MarshalText())
	c.Signature = ed25519.Sign(syntheticKey(signer), c.Record)
}

func (f *fixture) inspect(t *testing.T) *History {
	t.Helper()
	h, err := Inspect(t.Context(), f.pin, budget, f.chain)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func (f *fixture) admin(t *testing.T) *AdminHistory {
	t.Helper()
	a, err := f.inspect(t).VerifyAdmin(t.Context(), public(rootKey), knownPoints(rootKey, northKey, southKey))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (f *fixture) signed(t *testing.T) *SignedHistory {
	t.Helper()
	s, err := f.admin(t).VerifyWriters(t.Context(), f.rosters)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
