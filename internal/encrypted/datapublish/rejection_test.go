//go:build ed25519lab && ((darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android))

package datapublish

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"slices"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

func TestBindingAndWriter(t *testing.T) {
	f := native(t, "sha1", "sha256")
	ctx := t.Context()
	c := f.config
	c.PointPin[0] ^= 1
	if p, err := Open(ctx, c); err != ErrCapability || p != nil {
		t.Fatal("mismatched provider pin accepted")
	}
	c = f.config
	c.Root = f.in.Writer
	if p, err := Open(ctx, c); err != ErrInvalid || p != nil {
		t.Fatal("substituted administrator accepted")
	}
	for _, tc := range []struct {
		name   string
		want   error
		change func(*Input)
	}{
		{"destination", ErrInvalid, func(in *Input) { in.Destination.Destination[0] ^= 1 }},
		{"outer format", ErrInvalid, func(in *Input) { in.Destination.Format = "sha1" }},
		{"ref", ErrInvalid, func(in *Input) { in.Destination.Ref += "-other" }},
		{"root", ErrInvalid, func(in *Input) { in.Parent.Root = in.Scope }},
		{"channel", ErrInvalid, func(in *Input) { in.Parent.Channel = in.Attempt }},
		{"record", ErrInvalid, func(in *Input) { in.Parent.Record = in.Scope }},
		{"epoch", ErrInvalid, func(in *Input) { in.Parent.Epoch++ }},
		{"mandate expired", ErrTime, func(in *Input) { in.Expires = f.now }},
		{"missing retirement log", ErrCapability, func(in *Input) { in.Retired = nil }},
		{"retired key", ErrInvalid, func(in *Input) {
			in.Retired = []access.Retirement{{Role: access.WriterKey, Epoch: 1, Fingerprint: digest(in.Writer)}}
		}},
		{"grant", ErrDenied, func(in *Input) { in.Grant.Access = "reader" }},
		{"wrong identity", ErrDenied, func(in *Input) { in.Identity = f.secrets[f.d.Members[1].Recipient] }},
		{"other current writer", ErrDenied, func(in *Input) { in.Writer = f.other.Public().(ed25519.PublicKey) }},
		{"recovery", ErrDenied, func(in *Input) {
			in.Identity = f.secrets[f.d.Recovery]
			in.Grant.Recipient = digest([]byte(f.d.Recovery))
		}},
		{"unexpected path", ErrInvalid, func(in *Input) {
			in.Line = slices.Clone(in.Line)
			in.Line[2].Payloads = map[string][]byte{"other": in.Line[2].Payloads["parts/00000000"]}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := f.in
			tc.change(&in)
			rejected(t, f.p, in, tc.want)
		})
	}
	in := f.in
	in.Source = f.extend(t, in.Source.Range().Tip)
	in.SignData = func(_ context.Context, _ string, raw []byte) ([]byte, error) { return ed25519.Sign(f.other, raw), nil }
	rejected(t, f.p, in, ErrDenied)
	in.SignData = func(context.Context, string, []byte) ([]byte, error) { return nil, errors.New("private signer error") }
	rejected(t, f.p, in, ErrCapability)
	in.SignData = func(ctx context.Context, kind string, raw []byte) ([]byte, error) {
		f.now = f.d.Expires
		return f.in.SignData(ctx, kind, raw)
	}
	rejected(t, f.p, in, ErrTime)
}

// Re-sign a real incremental ciphertext after making a private change.
// Both the signed file list and Git IDs are correct. Verifying just the
// outer signatures or the original seal would accept the substitution.
func TestReverifyAssembledChild(t *testing.T) {
	f := native(t, "sha1", "sha256")
	in := f.in
	ctx := t.Context()
	in.Source = f.extend(t, in.Source.Range().Tip)
	a, err := f.p.audit(ctx, in, f.now)
	must(t, err)
	defer a.ring.Destroy()
	received := in
	received.Source = a.previous
	rejected(t, f.p, received, ErrInvalid)
	clock := window{now: f.p.now, until: a.expires}
	i := Intent{Parent: in.Parent, Result: in.Parent, Range: in.Source.Range(), Writer: digest(in.Writer)}
	i.Result.Sequence++
	i.Result.Tip = i.Range.Tip.String()
	child, err := f.p.assemble(ctx, in, a, &clock, &i)
	must(t, err)
	must(t, f.p.verifyCandidate(ctx, in, a, child, i, &clock))
	path := "parts/00000000"
	payload := child.Payloads[path]
	plain, err := f.p.age.Decrypt(ctx, ageprovider.Data, 1, f.secrets[a.epoch], io.NopCloser(bytes.NewReader(payload)))
	must(t, err)
	defer clear(plain)
	duplicate := bytes.Replace(plain, []byte(i.Operation), []byte(a.previous.OperationID()), 1)
	defer clear(duplicate)
	if bytes.Equal(plain, duplicate) {
		t.Fatal("operation substitution failed")
	}
	for _, test := range []struct {
		name      string
		data      []byte
		operation string
	}{
		{"repeated operation", f.encrypt(t, ageprovider.Data, []string{a.epoch}, bytes.NewReader(duplicate)), a.previous.OperationID()},
		{"wrong recipient", f.encrypt(t, ageprovider.Data, []string{f.d.Recovery}, bytes.NewReader(plain)), i.Operation},
		{"truncated stream", payload[:len(payload)-1], i.Operation},
		{"wrong intent operation", payload, a.previous.OperationID()},
	} {
		t.Run(test.name, func(t *testing.T) {
			modified := f.appendEntry(t, in, wire.Record{Kind: wire.Data, Revision: 1, Epoch: 1}, map[string][]byte{path: test.data}, f.writer)
			actual := modified.Line[len(modified.Line)-1]
			intent := i
			intent.Result.Commit, intent.Result.Record, intent.Operation = actual.ID, modified.Parent.Record, test.operation
			if err := f.p.verifyCandidate(ctx, in, a, actual, intent, &clock); err == nil {
				t.Fatal("accepted privately inconsistent D")
			}
		})
	}
	bad := child
	bad.Envelope = outergit.Envelope{Kind: outergit.Data, Record: child.Record, Signature: child.Signature}
	if f.p.verifyCandidate(ctx, in, a, bad, i, &clock) == nil {
		t.Fatal("accepted missing candidate payload")
	}
}
