//go:build ed25519lab && ((darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android))

package datapublish

import (
	"bytes"
	"context"
	"encoding/hex"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

func rejected(t *testing.T, p *Publisher, in Input, want error) {
	t.Helper()
	candidate, err := p.Prepare(t.Context(), in)
	if candidate != nil || err == nil || err != want {
		t.Fatalf("unexpected preparation result, error %v, want %v", err, want)
	}
}

func TestPrivateIncrement(t *testing.T) {
	for _, formats := range [][2]string{{"sha1", "sha256"}, {"sha256", "sha1"}} {
		t.Run(strings.Join(formats[:], "-"), func(t *testing.T) {
			f := native(t, formats[0], formats[1])
			in := f.in
			ctx := t.Context()
			epoch := f.d.Recipient
			if formats[0] == "sha256" {
				// Remove the second writer and rotate without changing D1.
				d := f.d
				d.Revision, d.Epoch, d.Recipient, d.Members = 2, 2, f.generate(t), d.Members[:1]
				in, epoch = f.policy(t, d), d.Recipient
			}
			rejected(t, f.p, in, ErrNoChanges)
			if f.calls != 0 {
				t.Fatal("equal tips invoked signer")
			}
			in.Source = f.extend(t, f.in.Source.Range().Tip)
			prepared, err := f.p.Prepare(ctx, in)
			must(t, err)
			i := prepared.Metadata()
			h := in.Parent
			want := h
			want.Sequence++
			want.Commit, want.Record, want.Tip = i.Result.Commit, i.Result.Record, in.Source.Range().Tip.String()
			if f.calls != 1 || i.Parent != h || i.Result != want || i.Range != in.Source.Range() ||
				i.Member != in.Grant.Recipient || i.Writer != digest(in.Writer) || i.EpochFingerprint != digest([]byte(epoch)) ||
				i.Attempt != in.Attempt || i.Scope != in.Scope || i.Expires != in.Expires || i.PolicyExpires != f.d.Expires ||
				!identifier(i.Operation, 32) || !identifier(i.Result.Record, 64) || !identifier(i.Result.Commit, in.Destination.Format.HexWidth()) {
				t.Fatal("incomplete or inconsistent private intent")
			}
			env, err := prepared.Deliver(ctx, func(_ context.Context, got Intent) (Exposure, error) {
				if got != i {
					t.Fatal("journal saw a different attempt")
				}
				return Exposure{Intent: i, At: f.now}, nil
			})
			must(t, err)
			record, err := wire.ParseRecord(env.Record)
			must(t, err)
			id, err := wire.RecordID(env.Record, env.Signature)
			must(t, err)
			oid, err := outergit.CommitID(in.Destination.Format, h.Commit, env)
			must(t, err)
			if id != i.Result.Record || oid != i.Result.Commit || env.Kind != outergit.Data ||
				record.Parent != h.Commit || record.Previous != h.Record || record.Sequence != h.Sequence+1 ||
				record.Policy != h.Policy || record.Revision != h.Revision || record.Epoch != h.Epoch ||
				len(record.Files) != 1 || len(env.Payloads) != 1 {
				t.Fatal("wrong delivered child")
			}
			payload := env.Payloads["parts/00000000"]
			for _, secret := range []string{i.Operation, h.Tip, want.Tip, i.Writer, epoch, "E6 private change", "e6-private.bin"} {
				if bytes.Contains(env.Record, []byte(secret)) || bytes.Contains(payload, []byte(secret)) {
					t.Fatal("private marker in envelope")
				}
			}
			plain, err := f.p.age.Decrypt(ctx, ageprovider.Data, 1, f.secrets[epoch], io.NopCloser(bytes.NewReader(payload)))
			must(t, err)
			defer clear(plain)
			_, body, ok := bytes.Cut(plain, []byte("\n\n"))
			if !ok || !bytes.Contains(plain, []byte("\noperation "+i.Operation+"\n")) || digest(body) != i.Range.Digest {
				t.Fatal("wrong private operation or bundle")
			}
			if epoch != f.d.Recipient {
				old, err := f.p.age.Decrypt(ctx, ageprovider.Data, 1, f.secrets[f.d.Recipient], io.NopCloser(bytes.NewReader(payload)))
				if err == nil || old != nil {
					t.Fatal("retired epoch decrypted new data")
				}
			}
			// A later observation with this child must reproduce the exact
			// lineage, then stop without generating another operation.
			in.Line = append(slices.Clip(in.Line), outergit.Entry{ID: oid, Parent: h.Commit, Envelope: env})
			in.Parent = want
			rejected(t, f.p, in, ErrNoChanges)
			if f.calls != 1 || git(t, f.root, "rev-parse", "HEAD") != want.Tip || git(t, f.root, "status", "--porcelain") != "" {
				t.Fatal("extra signature or source change")
			}
		})
	}
}

func TestSameTipPolicyChange(t *testing.T) {
	f := native(t, "sha1", "sha256")
	d := f.d
	d.Revision++
	d.Members = slices.Clone(d.Members)
	current := f.policy(t, d)
	if current.Parent.Tip != f.in.Parent.Tip || current.Parent.Policy == f.in.Parent.Policy {
		t.Fatal("invalid policy-only fixture")
	}
	rejected(t, f.p, current, ErrNoChanges)
	stale := current
	stale.Parent.Policy = f.in.Parent.Policy
	rejected(t, f.p, stale, ErrInvalid)
	stale = current
	stale.Parent = f.in.Parent
	rejected(t, f.p, stale, ErrInvalid)
	pending := current
	pending.Line = pending.Line[:len(pending.Line)-1]
	a := pending.Line[len(pending.Line)-1]
	r, err := wire.ParseRecord(a.Record)
	must(t, err)
	pending.Parent = f.in.Parent
	pending.Parent.Commit, pending.Parent.Sequence = a.ID, r.Sequence
	pending.Parent.Record, err = wire.RecordID(a.Record, a.Signature)
	must(t, err)
	pending.Parent.Target, pending.Parent.Deadline = r.Target, r.Deadline
	rejected(t, f.p, pending, ErrDenied)
	f.now = r.Deadline
	rejected(t, f.p, pending, ErrDenied)
	d.Expires = f.now
	rejected(t, f.p, f.policy(t, d), ErrTime)
	d.Expires = 500
	d.Members[0].Role, d.Members[0].WriterKey = access.Reader, ""
	demoted := f.policy(t, d)
	rejected(t, f.p, demoted, ErrDenied)
	d.Members[0].Role, d.Members[0].WriterKey = access.Writer, hex.EncodeToString(key(t)[32:])
	replaced := f.policy(t, d)
	rejected(t, f.p, replaced, ErrDenied)
	demoted.Source = f.extend(t, f.in.Source.Range().Tip)
	replaced.Source = demoted.Source
	rejected(t, f.p, demoted, ErrDenied)
	rejected(t, f.p, replaced, ErrDenied)
	if f.calls != 0 {
		t.Fatal("signed despite unchanged tip or withdrawn grant")
	}
}

func TestRangeAndLimits(t *testing.T) {
	f := native(t, "sha256", "sha1")
	in := f.in
	base := in.Source.Range().Tip
	in.Source = f.extend(t, base)
	later := in
	later.Source = f.extend(t, in.Source.Range().Tip)
	rejected(t, f.p, later, ErrInvalid)
	later.Source = f.export(t, gitraw.OID{})
	rejected(t, f.p, later, ErrInvalid)
	p := *f.p
	p.limits.Records = in.Parent.Sequence
	rejected(t, &p, f.in, ErrNoChanges)
	rejected(t, &p, in, ErrLimit)
	p = *f.p
	p.codec.Limits.Records = 1
	rejected(t, &p, in, ErrLimit)
	p = *f.p
	p.codec.Limits.PackageBytes = 1
	rejected(t, &p, in, ErrLimit)
	p = *f.p
	p.limits.Bytes = in.Source.Range().Length + 1
	for _, e := range in.Line {
		p.limits.Bytes += int64(len(e.Record) + len(e.Signature))
		for _, data := range e.Payloads {
			p.limits.Bytes += int64(len(data))
		}
	}
	rejected(t, &p, in, ErrLimit)
	if f.calls != 0 {
		t.Fatal("exhausted or discontinuous candidate reached signer")
	}
}
