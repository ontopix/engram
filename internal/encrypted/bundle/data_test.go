package bundle

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/gitraw"
)

func TestStrictDataAndBundleFraming(t *testing.T) {
	c, f := codec(t), setup(t, gitraw.SHA256)
	base := f.head(t)
	f.advance(t)
	d := f.native(t, c, base, firstOp)
	valid := append([]byte(d.header()), d.raw...)
	if _, err := parseData(sourceBinding, valid); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string][2]string{
		"profile":         {"draft.2", "draft.1"},
		"channel":         {"channel a", "channel b"},
		"policy":          {"policy b", "policy a"},
		"writer":          {"writer c", "writer d"},
		"operation":       {"operation 0", "operation A"},
		"spacing":         {"writer ", "writer  "},
		"newlines":        {"\n", "\r\n"},
		"format":          {"inner sha256", "inner sha1"},
		"base":            {"base " + base.String(), "base -"},
		"same tip":        {"tip " + d.span.Tip.String(), "tip " + base.String()},
		"wrong tip":       {"tip " + d.span.Tip.String(), "tip " + strings.Repeat("a", 64)},
		"leading zero":    {"\nbundle ", "\nbundle 0"},
		"overflow":        {"\nbundle ", "\nbundle 9223372036854775808"},
		"digest":          {d.span.Digest, strings.Repeat("f", 64)},
		"extra field":     {"\n\n", "\nextra 1\n\n"},
		"oversize header": {"channel ", strings.Repeat("a", maxHeader)},
	} {
		t.Run(name, func(t *testing.T) {
			plain := bytes.Replace(valid, []byte(edit[0]), []byte(edit[1]), 1)
			if bytes.Equal(plain, valid) {
				t.Fatal("mutation did not apply")
			}
			_, err := parseData(sourceBinding, plain)
			reject(t, err)
		})
	}
	for _, bad := range [][]byte{nil, valid[:len(valid)-1], append(bytes.Clone(valid), 1)} {
		_, err := parseData(sourceBinding, bad)
		reject(t, err)
	}
	// Recompute every enclosing length and digest. An authenticated writer
	// cannot expand the v3 grammar or select a checkout branch.
	pre := "-" + base.String() + " synthetic base\n"
	for name, edit := range map[string][2]string{
		"v2":                   {"# v3", "# v2"},
		"other branch":         {syntheticRef, "refs/heads/main"},
		"extra ref":            {syntheticRef, syntheticRef + "\n" + base.String() + " refs/heads/main"},
		"capability":           {"@object-format", "@filter=blob:none\n@object-format"},
		"format mismatch":      {"@object-format=sha256", "@object-format=sha1"},
		"no prerequisite":      {pre, ""},
		"two prerequisites":    {pre, pre + pre},
		"other prerequisite":   {pre, "-" + strings.Repeat("d", 64) + " ignored\n"},
		"other advertised tip": {d.span.Tip.String() + " " + syntheticRef, base.String() + " " + syntheticRef},
		"extra input":          {"\n\nPACK", "\n\n\nPACK"},
	} {
		t.Run(name, func(t *testing.T) {
			x := *d
			x.raw = bytes.Replace(d.raw, []byte(edit[0]), []byte(edit[1]), 1)
			if bytes.Equal(x.raw, d.raw) {
				t.Fatal("mutation did not apply")
			}
			x.span.Length = int64(len(x.raw))
			x.span.Digest = digest(x.raw)
			_, err := parseData(sourceBinding, append([]byte(x.header()), x.raw...))
			reject(t, err)
		})
	}
	clean(t, c)
}

func TestCiphertextOnlyPartsAndAuthentication(t *testing.T) {
	c, f := codec(t), setup(t, gitraw.SHA1)
	ctx := t.Context()
	v, err := c.Export(ctx, f.root, gitraw.OID{}, f.head(t))
	check(t, err)
	r := &recording{pad: partBytes}
	sealed, err := c.Seal(ctx, v, sourceBinding, r.encrypt)
	check(t, err)
	parts := sealed.Parts
	if len(parts) != 2 || parts[0].Length != partBytes || parts[0].Path != "parts/00000000" ||
		parts[1].Path != "parts/00000001" || parts[1].Length != int64(len(r.plain)+1) {
		t.Fatal("wrong ciphertext split")
	}
	calls := 0
	auth := func(ctx context.Context, in io.Reader, out io.Writer) error {
		calls++
		return r.decrypt(ctx, in, out)
	}
	p, err := c.Open(ctx, sourceBinding, parts, auth)
	check(t, err)
	if calls != 1 || !bytes.Equal(v.raw, p.raw) || bytes.Contains(parts[0].Data, []byte("engram-data")) {
		t.Fatal("expected a single authenticated ciphertext stream")
	}
	for _, bad := range [][]Part{
		nil, make([]Part, maxParts+1), {parts[1], parts[0]}, {parts[0], parts[0]},
		{{partPath(0), 0, digest(nil), nil}},
		{{partPath(0), math.MaxInt64, "", nil}},
		{{partPath(0), 1, "", []byte{1}}, parts[1]},
		{{partPath(0), 1, digest([]byte{0}), []byte{1}}},
	} {
		result, err := c.Open(ctx, sourceBinding, bad, auth)
		reject(t, err)
		if result != nil || calls != 1 {
			t.Fatal("invalid parts reached provider")
		}
	}
	bounded := c
	bounded.Limits.PackageBytes = partBytes
	_, err = bounded.Open(ctx, sourceBinding, parts, auth)
	if err != ErrLimit || calls != 1 {
		t.Fatal("package bound enforced too late")
	}
	// A truncated final part can still have a valid public digest. Only
	// the provider knows whether the complete stream authenticated.
	bad := slices.Clone(parts)
	bad[1].Length--
	bad[1].Data = bad[1].Data[:bad[1].Length]
	bad[1].Digest = digest(bad[1].Data)
	_, err = c.Open(ctx, sourceBinding, bad, auth)
	if err != ErrAuthentication || calls != 2 {
		t.Fatal("truncated stream accepted")
	}
	for _, decrypt := range []Decrypt{
		func(ctx context.Context, in io.Reader, out io.Writer) error {
			if err := auth(ctx, in, out); err != nil {
				return err
			}
			return errors.New("private identity and path")
		},
		func(_ context.Context, in io.Reader, out io.Writer) error {
			_, err := out.Write(r.plain)
			return err
		},
		func(_ context.Context, in io.Reader, out io.Writer) error {
			_, _ = io.CopyN(io.Discard, in, parts[0].Length+parts[1].Length)
			_, err := out.Write(r.plain)
			return err
		},
	} {
		result, err := c.Open(ctx, sourceBinding, parts, decrypt)
		if result != nil || err != ErrAuthentication {
			t.Fatalf("early plaintext or leaked error: %v", err)
		}
	}
	_, err = c.Open(ctx, newBinding, parts, auth)
	reject(t, err)
	_, err = c.Open(ctx, sourceBinding, parts, nil)
	if err != ErrCapability {
		t.Fatal("missing decryptor")
	}
	_, err = c.Seal(ctx, v, sourceBinding, nil)
	if err != ErrCapability {
		t.Fatal("missing encryptor")
	}
	// Output budgets remain sticky even if a provider ignores Write errors.
	bounded.Limits.PackageBytes = int64(len(r.plain))
	out, err := bounded.Seal(ctx, v, sourceBinding, func(_ context.Context, in io.Reader, out io.Writer) error {
		_, _ = io.Copy(out, in)
		_, _ = out.Write([]byte{0})
		return nil
	})
	if err != ErrLimit || out != nil {
		t.Fatal("partial output on overrun")
	}
	clean(t, c)
}

func TestReserveGenesis(t *testing.T) {
	ctx := t.Context()
	c, f := codec(t), setup(t, gitraw.SHA1)
	base := f.head(t)
	v, err := c.Export(ctx, f.root, gitraw.OID{}, base)
	check(t, err)
	snapshot := *v
	op, seal, err := c.ReserveGenesis(ctx, v)
	check(t, err)
	if !lowerHex(op, 32) || seal == nil || v.OperationID() != "" {
		t.Fatal("invalid reservation")
	}
	copied := seal
	*v = Verified{}
	r := new(recording)
	sealed, err := seal(ctx, sourceBinding, r.encrypt)
	check(t, err)
	opened, err := c.Open(ctx, sourceBinding, sealed.Parts, r.decrypt)
	check(t, err)
	if sealed.OperationID() != op || opened.operation != op || opened.span != snapshot.span ||
		!bytes.Equal(snapshot.raw, opened.raw) {
		t.Fatal("reservation did not bind the operation and full export")
	}
	if got, err := copied(ctx, newBinding, r.encrypt); got != nil || err != ErrInvalid {
		t.Fatal("reservation reused")
	}
	next, fail, err := c.ReserveGenesis(ctx, &snapshot)
	check(t, err)
	if op == next {
		t.Fatal("operation reused")
	}
	if got, err := fail(ctx, sourceBinding, nil); got != nil || err != ErrCapability {
		t.Fatal("absent provider")
	}
	if got, err := fail(ctx, sourceBinding, r.encrypt); got != nil || err != ErrInvalid {
		t.Fatal("failed attempt retried")
	}
	incremental, err := c.Export(ctx, f.root, base, f.advance(t))
	check(t, err)
	damaged, received := snapshot, snapshot
	damaged.span.Digest = strings.Repeat("0", 64)
	received.cipherBytes = 1
	for _, bad := range []*Verified{nil, {}, incremental, &damaged, &received} {
		if id, fn, err := c.ReserveGenesis(ctx, bad); id != "" || fn != nil || err != ErrInvalid {
			t.Fatal("reserved for a non-export or invalid range")
		}
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if id, fn, err := c.ReserveGenesis(stopped, &snapshot); id != "" || fn != nil || err != ErrCanceled {
		t.Fatal("reservation ignored cancellation")
	}
	c.Limits.PackageBytes = snapshot.span.Length
	if id, fn, err := c.ReserveGenesis(ctx, &snapshot); id != "" || fn != nil || err != ErrLimit {
		t.Fatal("reservation ignored budget")
	}
	clean(t, c)
}
