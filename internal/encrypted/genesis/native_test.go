//go:build ed25519lab && ((darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android))

package genesis

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/labsign"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// A generated source with no remotes, hooks, user configuration or credentials.
func export(t *testing.T, c bundle.Codec) *bundle.Verified {
	root := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)...)
		cmd.Dir = root
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
			"GIT_ALLOW_PROTOCOL=", "GIT_ATTR_NOSYSTEM=1", "GIT_AUTHOR_NAME=Lab", "GIT_COMMITTER_NAME=Lab",
			"GIT_AUTHOR_EMAIL=lab@example.invalid", "GIT_COMMITTER_EMAIL=lab@example.invalid"}
		raw, err := cmd.Output()
		check(t, err)
		return strings.TrimSpace(string(raw))
	}
	git("init", "--template=", "--object-format=sha1", "--initial-branch=accepted")
	check(t, os.CopyFS(root, os.DirFS("../../../examples/minimal")))
	check(t, os.WriteFile(filepath.Join(root, "lab.bin"), []byte("private test attachment"), 0600))
	git("add", "--all")
	git("commit", "--no-gpg-sign", "-m", "private test root")
	tip, err := gitraw.ParseOID(gitraw.SHA1, git("rev-parse", "HEAD"))
	check(t, err)
	v, err := c.Export(t.Context(), root, gitraw.OID{}, tip)
	check(t, err)
	return v
}

// A single, serial batch of generated proofs. No persistence or credentials.
type proofs map[[32]byte][]byte

func (p proofs) Reserve(_ context.Context, _ [32]byte, _ int64, b []byte) error {
	id := sha256.Sum256(b)
	if p[id] != nil {
		return access.ErrProof
	}
	p[id] = bytes.Clone(b)
	return nil
}

func (p proofs) Pending(_ context.Context, id [32]byte) ([]byte, error) {
	return bytes.Clone(p[id]), nil
}

func (p proofs) Consume(_ context.Context, ids [][32]byte) error {
	if len(ids) != len(p) {
		return access.ErrProof
	}
	for _, id := range ids {
		if p[id] == nil {
			return access.ErrProof
		}
	}
	for _, b := range p {
		clear(b)
	}
	clear(p)
	return nil
}

type fixture struct {
	in            Input
	admin, writer ed25519.PrivateKey
	codec         access.Codec
	directory     access.Directory
	secrets       map[string][]byte
	now           int64
	calls         []string
}

func native(t *testing.T) *fixture {
	ctx := t.Context()
	pin, err := hex.DecodeString(os.Getenv("ENGRAM_ED25519_LAB_SHA256"))
	if err != nil || len(pin) != 32 {
		t.Fatal("reviewed helper and pin required")
	}
	admin, ak, err := ed25519.GenerateKey(nil)
	check(t, err)
	writer, wk, err := ed25519.GenerateKey(nil)
	check(t, err)
	t.Cleanup(func() { clear(ak); clear(wk) })
	p, err := labsign.NewNative(ctx, admin, os.Getenv("ENGRAM_ED25519_LAB_HELPER"), [32]byte(pin), 3*time.Second)
	check(t, err)
	age, err := ageprovider.Open(ctx, os.Getenv("ENGRAM_TEST_AGE_DIR"))
	check(t, err)
	codec, err := p.Codec(age)
	check(t, err)
	f := &fixture{admin: ak, writer: wk, codec: codec, secrets: make(map[string][]byte), now: 100}
	generate := func() string {
		secret, recipient, err := age.Generate(ctx)
		check(t, err)
		t.Cleanup(func() { clear(secret) })
		f.secrets[recipient] = secret
		return recipient
	}
	channel := hash("channel")[:32]
	d := access.Directory{
		Scope: access.Scope{Channel: channel, Revision: 1, Epoch: 1}, Recipient: generate(), Recovery: generate(), Expires: 600,
		Members: []access.Member{
			{Recipient: generate(), Role: access.Writer, WriterKey: hex.EncodeToString(writer)},
			{Recipient: generate(), Role: access.Reader},
		},
	}
	f.directory = d
	ring, err := codec.NewRing(ctx, d.Scope, [][]byte{f.secrets[d.Recipient]})
	check(t, err)
	t.Cleanup(ring.Destroy)
	c := bundle.Codec{Scratch: t.TempDir(), Limits: bundle.SyntheticLimits()}
	check(t, os.Chmod(c.Scratch, 0700))
	f.in = Input{
		Binding: evidence.Binding{Channel: channel, Ref: "refs/heads/lab", Outer: "sha256", Inner: "sha1",
			Root: digest(admin), Destination: hash("lab endpoint")},
		Profile: p, Age: age, Bundle: c, Limits: wire.Limits{Records: 3, Bytes: 1 << 20},
		Ring: ring, Source: export(t, c), Epoch: d.Recipient, Administrator: admin, Writer: writer,
		Attempt: hash("creation")[:32], Scope: hash("authority and export"), Deadline: 200, Expires: 220,
		Now:               func(context.Context) (int64, error) { return f.now, nil },
		SignAuthorization: f.sign(wire.Authorize, ak),
	}
	return f
}

func (f *fixture) sign(kind string, k ed25519.PrivateKey) wire.RecordSigner {
	return func(_ context.Context, actual string, raw []byte) ([]byte, error) {
		f.calls = append(f.calls, actual)
		r, err := wire.ParseRecord(raw)
		if err != nil || actual != kind || r.Kind != kind || r.Channel != f.directory.Channel {
			return nil, errors.New("private signing detail")
		}
		return ed25519.Sign(k, raw), nil
	}
}

func (f *fixture) approved(t *testing.T) Input {
	ctx, d := t.Context(), f.directory
	f.calls, f.now = nil, 100
	h, err := f.codec.Genesis(ctx, access.Trust{Channel: d.Channel, Administrator: hex.EncodeToString(f.in.Administrator), Retired: []access.Retirement{}})
	check(t, err)
	store := make(proofs)
	parent := access.Parent{PolicyID: "-", RecordID: "-", CommitID: "-"}
	review := access.Review{Parent: parent, Proposed: d, FullHistoryApproved: true, Verifier: d.Members[0].Recipient}
	for _, m := range append(slices.Clone(d.Members), access.Member{Recipient: d.Recovery, Role: access.Recovery}) {
		enroll := access.Enrollment{Request: access.Request{Channel: d.Channel, Member: m}, PolicyID: "-"}
		b, err := f.codec.Issue(ctx, enroll, f.now, 150, store, func(ctx context.Context, to string, plain []byte) ([]byte, error) {
			return f.in.Age.Encrypt(ctx, ageprovider.SingleControl, []string{to}, io.NopCloser(bytes.NewReader(plain)))
		})
		check(t, err)
		plain, err := f.in.Age.Decrypt(ctx, ageprovider.SingleControl, 1, f.secrets[m.Recipient], io.NopCloser(bytes.NewReader(b)))
		check(t, err)
		response, err := f.codec.Respond(ctx, enroll, plain, f.now, func(_ context.Context, key string, line []byte) ([]byte, error) {
			if key != hex.EncodeToString(f.in.Writer) {
				return nil, access.ErrKey
			}
			return ed25519.Sign(f.writer, line), nil
		})
		clear(plain)
		check(t, err)
		review.Evidence = append(review.Evidence, access.Evidence{Request: enroll.Request, OperatorVerified: true, Response: response})
	}
	in := f.in
	in.Approval, err = h.Approve(ctx, parent, review, f.now, store)
	check(t, err)
	return in
}

func (f *fixture) mandate(proof clonejournal.Comparison) Release {
	return Release{
		Attempt: hash("release")[:32], Scope: hash("release scope"), Expires: 180,
		Confirm: func(_ context.Context, c clonejournal.Creation) (clonejournal.Comparison, error) {
			f.calls = append(f.calls, "confirmed")
			c.Recipients[0] = "changed"
			return proof, nil
		},
		SignPolicy: f.sign(wire.Policy, f.admin), SignData: f.sign(wire.Data, f.writer),
	}
}

// Exercise the actual journal contract with a private test-only slot.
type slot struct{ seal clonejournal.Seal }

func (s *slot) Load(context.Context) (clonejournal.Seal, error) { return s.seal, nil }
func (s *slot) CompareAndSwap(_ context.Context, old, next clonejournal.Seal) error {
	if s.seal != old || old.Generation+1 != next.Generation {
		return clonejournal.ErrChanged
	}
	s.seal = next
	return nil
}

func TestNativeGenesis(t *testing.T) {
	f := native(t)
	ctx := t.Context()
	in := f.approved(t)
	pending, err := Build(ctx, in)
	check(t, err)
	if again, err := Build(ctx, in); again != nil || err != ErrDenied {
		t.Fatal("approval reused")
	}
	env, c := pending.Authorization()
	a := c.Authorization
	if env.Kind != outergit.Authorize || len(env.Payloads) != 0 || !slices.Equal(f.calls, []string{wire.Authorize}) ||
		!identifier(c.Operation, 32) || c.Tip != in.Source.Range().Tip.String() || a.Tip != "" || a.Policy != "" ||
		bytes.Contains(env.Record, []byte(c.Operation)) || bytes.Contains(env.Record, []byte(c.Tip)) {
		t.Fatal("invalid A1 boundary")
	}
	want := []string{digest([]byte(f.directory.Recovery))}
	for _, m := range f.directory.Members {
		want = append(want, digest([]byte(m.Recipient)))
	}
	slices.Sort(want)
	if c.EpochFingerprint != digest([]byte(in.Epoch)) || !slices.Equal(c.Recipients, want) {
		t.Fatal("wrong exposure set")
	}
	// The first publisher cannot mutate either private staging or the intent.
	env.Record[0], env.Signature[0], c.Recipients[0] = 0, 0, ""
	env, c = pending.Authorization()
	if !slices.Equal(c.Recipients, want) {
		t.Fatal("mutable creation")
	}
	a1 := outergit.Entry{ID: a.Commit, Envelope: env}
	pin := wire.Binding{Channel: a.Channel, Ref: a.Ref, Outer: a.Outer}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	check(t, err)
	check(t, os.Chmod(dir, 0700))
	j := clonejournal.Journal{Dir: dir, Now: in.Now, Anchor: new(slot), Pin: clonejournal.Pin{
		Binding: in.Binding, Branch: "refs/heads/accepted", Checkout: hash("checkout"), Approval: hash("order"), Creation: true,
	}}
	state, err := j.Create(ctx, func(_ context.Context, p clonejournal.Pin) error {
		if p != j.Pin {
			return clonejournal.ErrInvalid
		}
		return nil
	})
	check(t, err)
	state, err = j.PrepareCreation(ctx, state.Generation, c)
	check(t, err)
	f.now++
	state, err = j.Receive(ctx, state.Generation, func(ctx context.Context, floor wire.RestrictiveFloor, keep clonejournal.Keep) (clonejournal.Audit, error) {
		cursor, err := in.Profile.NewReceiver(ctx, pin, in.Limits, floor)
		check(t, err)
		hold, err := cursor.Step(ctx, a1)
		check(t, err)
		check(t, keep(*hold, []clonejournal.Link{{Kind: wire.Authorize, Commit: a.Commit, Record: a.Record}}))
		check(t, cursor.Finish())
		return clonejournal.Audit{Head: a}, nil
	})
	check(t, err)
	proof := clonejournal.Comparison{Attempt: hash("release")[:32], Head: a, Digest: hash("independent test comparison"), Observed: f.now, Expires: 160}
	f.now++
	mandate := f.mandate(proof)
	alias := *pending
	pair, err := pending.Prepare(ctx, mandate)
	check(t, err)
	if again, err := alias.Prepare(ctx, mandate); again != nil || err != ErrSpent ||
		!slices.Equal(f.calls, []string{wire.Authorize, "confirmed", wire.Policy, wire.Data}) {
		t.Fatal("incorrect ordering or repeated signing")
	}
	r := pair.Metadata()
	if r.Result.Tip != c.Tip || r.Result.Binding != in.Binding || r.PolicyExpires != f.directory.Expires || r.Instruction != "" {
		t.Fatal("incorrect private metadata")
	}
	r.Instruction = hash("authenticated instruction")
	state, err = j.PrepareRelease(ctx, state.Generation, r)
	check(t, err)
	f.now++
	aliasPair := *pair
	out, err := pair.Deliver(ctx, func(ctx context.Context, got clonejournal.Creation, intent clonejournal.Release) (clonejournal.State, error) {
		if !slices.Equal(got.Recipients, want) || intent != pair.Metadata() {
			t.Fatal("authority received different intent")
		}
		return j.Expose(ctx, state.Generation, func(_ context.Context, _ clonejournal.Pin, actual clonejournal.Creation, release clonejournal.Release) (clonejournal.Comparison, error) {
			if actual.Authorization != a || release != r || !slices.Equal(actual.Recipients, want) {
				return clonejournal.Comparison{}, clonejournal.ErrInvalid
			}
			return proof, nil
		})
	})
	check(t, err)
	if again, err := aliasPair.Deliver(ctx, nil); err != ErrSpent || again[0].Record != nil || again[1].Record != nil {
		t.Fatal("pair delivered twice")
	}
	line := []outergit.Entry{a1,
		{ID: r.PolicyCommit, Parent: a.Commit, Envelope: out[0]},
		{ID: r.Result.Commit, Parent: r.PolicyCommit, Envelope: out[1]},
	}
	admin, err := in.Profile.VerifyAdmin(ctx, pin, in.Limits, line)
	check(t, err)
	signed, err := admin.VerifyWriters(ctx, map[string][]wire.Writer{r.Result.Policy: {
		{Member: digest([]byte(f.directory.Members[0].Recipient)), Key: in.Writer},
	}})
	check(t, err)
	head := signed.Head()
	writer, ok := signed.WriterFingerprint(r.Result.Record)
	if !ok || writer != digest(in.Writer) || head.OID != r.Result.Commit || head.ID != r.Result.Record || head.PolicyID != r.Result.Policy {
		t.Fatal("wrong policy or writer")
	}
	controls := out[0].Payloads
	target, err := wire.PolicyTarget(controls["access.age"], controls["keys.age"])
	check(t, err)
	if target != a.Target {
		t.Fatal("changed target")
	}
	// Open keys.age under every approved recipient, including recovery.
	for who, secret := range f.secrets {
		raw, err := in.Age.Decrypt(ctx, ageprovider.Keyring, len(want), secret, io.NopCloser(bytes.NewReader(controls["keys.age"])))
		if who == in.Epoch {
			if err == nil || raw != nil {
				t.Fatal("epoch could read keys.age")
			}
			continue
		}
		check(t, err)
		ring, err := f.codec.ParseRing(ctx, f.directory.Scope, raw)
		clear(raw)
		check(t, err)
		ring.Destroy()
	}
	epoch := f.secrets[in.Epoch]
	directory, err := in.Age.Decrypt(ctx, ageprovider.SingleControl, 1, epoch, io.NopCloser(bytes.NewReader(controls["access.age"])))
	check(t, err)
	defer clear(directory)
	expected, err := f.codec.EncodeDirectory(ctx, f.directory)
	check(t, err)
	defer clear(expected)
	if !bytes.Equal(directory, expected) {
		t.Fatal("directory substitution")
	}
	data, err := wire.ParseRecord(out[1].Record)
	check(t, err)
	var parts []bundle.Part
	for _, file := range data.Files {
		parts = append(parts, bundle.Part{Path: file.Path, Length: file.Size, Digest: file.SHA256, Data: out[1].Payloads[file.Path]})
	}
	b := bundle.Binding{Channel: a.Channel, Policy: head.PolicyID, Writer: writer}
	opened, err := in.Bundle.Open(ctx, b, parts, func(ctx context.Context, src io.Reader, dst io.Writer) error {
		plain, err := in.Age.Decrypt(ctx, ageprovider.Data, 1, epoch, io.NopCloser(src))
		if err != nil {
			return err
		}
		defer clear(plain)
		_, err = dst.Write(plain)
		return err
	})
	check(t, err)
	v, err := in.Bundle.Verify(ctx, opened, nil, in.Source)
	check(t, err)
	if v.Range() != in.Source.Range() || v.OperationID() != c.Operation {
		t.Fatal("wrong full range, digest or reserved operation")
	}
}

func TestNativeRefusals(t *testing.T) {
	f := native(t)
	ctx := t.Context()
	t.Run("preflight", func(t *testing.T) {
		in := f.approved(t)
		for _, change := range []func(*Input){
			func(v *Input) { v.Binding.Inner = "sha256" },
			func(v *Input) { v.Deadline = f.now },
			func(v *Input) { v.Expires = f.now },
			func(v *Input) { v.Limits.Records = 2 },
			func(v *Input) { v.Bundle.Limits.PackageBytes = v.Source.Range().Length },
			func(v *Input) { v.Bundle.Limits.Timeout = 0 },
			func(v *Input) { v.SignAuthorization = nil },
			func(v *Input) { v.Now = nil },
			func(v *Input) { v.Profile = labsign.Profile{} },
			func(v *Input) {
				v.Now = func(context.Context) (int64, error) { return 100, errors.New("private clock detail") }
			},
		} {
			bad := in
			change(&bad)
			if p, err := Build(ctx, bad); p != nil || err == nil {
				t.Fatal("incomplete or expired mandate")
			} else if _, ok := err.(Error); !ok {
				t.Fatal("provider error escaped")
			}
		}
		in.Limits.Bytes = 128
		if p, err := Build(ctx, in); p != nil || err != ErrLimit || len(f.calls) != 0 {
			t.Fatal("wire budget not checked before A1 signature")
		}
	})
	t.Run("unapproved writer", func(t *testing.T) {
		in := f.approved(t)
		other, key, err := ed25519.GenerateKey(nil)
		check(t, err)
		clear(key)
		in.Writer = other
		if p, err := Build(ctx, in); p != nil || err != ErrDenied || len(f.calls) != 0 {
			t.Fatal("unapproved writer")
		}
	})
	t.Run("substituted epoch", func(t *testing.T) {
		in := f.approved(t)
		in.Epoch = f.directory.Recovery
		if p, err := Build(ctx, in); p != nil || err != ErrInvalid || len(f.calls) != 0 {
			t.Fatal("substituted epoch")
		}
	})
	for _, name := range []string{"target", "policy signer", "data signer", "expired after policy", "regression", "canceled"} {
		t.Run(name, func(t *testing.T) {
			in := f.approved(t)
			p, err := Build(ctx, in)
			check(t, err)
			_, c := p.Authorization()
			r := f.mandate(clonejournal.Comparison{
				Attempt: hash("release")[:32], Head: c.Authorization, Digest: hash("comparison"), Observed: f.now, Expires: 160,
			})
			call, cancel := context.WithCancel(ctx)
			defer cancel()
			want, calls := ErrDenied, []string{wire.Authorize, "confirmed"}
			switch name {
			case "target":
				p.stage.keys[0] ^= 1
				want = ErrInvalid
			case "policy signer":
				r.SignPolicy = f.sign(wire.Policy, f.writer)
				calls = append(calls, wire.Policy)
			case "data signer":
				r.SignData = f.sign(wire.Data, f.admin)
				calls = append(calls, wire.Policy, wire.Data)
			case "expired after policy":
				want = ErrTime
				calls = append(calls, wire.Policy)
				sign := r.SignPolicy
				r.SignPolicy = func(ctx context.Context, kind string, raw []byte) ([]byte, error) {
					f.now = 160
					return sign(ctx, kind, raw)
				}
			case "regression":
				f.now--
				want, calls = ErrTime, calls[:1]
			case "canceled":
				cancel()
				want, calls = ErrCanceled, calls[:1]
			}
			if pair, err := p.Prepare(call, r); pair != nil || err != want || !slices.Equal(f.calls, calls) {
				t.Fatalf("unexpected preparation result %v, stages %v", err, f.calls)
			}
		})
	}
}
