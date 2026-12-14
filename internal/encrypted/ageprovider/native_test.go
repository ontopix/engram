package ageprovider

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func native(t *testing.T) *Provider {
	t.Helper()
	dir := os.Getenv("ENGRAM_TEST_AGE_DIR")
	if dir == "" {
		t.Skip("set ENGRAM_TEST_AGE_DIR to the verified isolated release directory")
	}
	p, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatalf("opening pinned age: %v", err)
	}
	return p
}

type pair struct {
	id     []byte
	public string
}

func generate(t *testing.T, p *Provider) pair {
	t.Helper()
	id, r, err := p.Generate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { clear(id) })
	return pair{id, r}
}

func input(data []byte) io.ReadCloser {
	return io.NopCloser(bytes.NewReader(data))
}

func seal(t *testing.T, p *Provider, kind FileKind, recipients []string, data []byte) []byte {
	t.Helper()
	c, err := p.Encrypt(t.Context(), kind, recipients, input(data))
	if err != nil {
		t.Fatal(err)
	}
	if count, err := StanzaCount(c); err != nil || count != len(recipients) {
		t.Fatal("wrong stanza count or format")
	}
	return c
}

func TestNativeRoles(t *testing.T) {
	p := native(t)
	ctx := t.Context()
	a, b, recovery, epoch := generate(t, p), generate(t, p), generate(t, p), generate(t, p)
	seen := make(map[string]bool)
	for _, k := range []pair{a, b, recovery, epoch} {
		if seen[k.public] || !identityShape(k.id) || !recipientShape(k.public) {
			t.Fatal("non-independent keys or wrong encoding")
		}
		seen[k.public] = true
		if err := p.ValidateRecipient(ctx, k.public); err != nil {
			t.Fatal(err)
		}
		if r, err := p.Recipient(ctx, k.id); err != nil || r != k.public {
			t.Fatal("derivation mismatch")
		}
	}
	members := []string{a.public, b.public, recovery.public}
	ring := seal(t, p, Keyring, members, epoch.id)
	if bytes.Equal(ring, seal(t, p, Keyring, members, epoch.id)) {
		t.Fatal("repeated ciphertext")
	}
	for _, k := range []pair{a, b, recovery, epoch} {
		if bytes.Contains(ring, k.id) || bytes.Contains(ring, []byte(k.public)) {
			t.Fatal("private marker found in ciphertext")
		}
	}
	for _, k := range []pair{a, b, recovery} {
		out, err := p.Decrypt(ctx, Keyring, 3, k.id, input(ring))
		if err != nil || !bytes.Equal(out, epoch.id) {
			t.Fatalf("ring round trip: %v", err)
		}
		clear(out)
	}
	for _, n := range []int{0, 1, 2, 3, 4, maxStanzas + 1} {
		if out, err := p.Decrypt(ctx, Keyring, n, epoch.id, input(ring)); err == nil || out != nil {
			t.Fatal("accepted wrong identity or count")
		}
	}
	if out, err := p.Decrypt(ctx, Keyring, 2, a.id, input(ring)); err != ErrFormat || out != nil {
		t.Fatal("accepted an extra stanza")
	}
	for _, offset := range []int{1, 2} {
		bad := bytes.Clone(ring)
		copy(bad[len(intro)+offset*stanzaLen:], "-> unknown-stanza ")
		if out, err := p.Decrypt(ctx, Keyring, 3, a.id, input(bad)); err != ErrFormat || out != nil {
			t.Fatal("did not reject unknown stanza after an authorized recipient")
		}
	}
	data := []byte("synthetic/private/path\x00private author\n")
	for _, kind := range []FileKind{SingleControl, Data} {
		c := seal(t, p, kind, []string{epoch.public}, data)
		if bytes.Contains(c, data) {
			t.Fatal("private marker found in envelope")
		}
		if out, err := p.Decrypt(ctx, kind, 1, recovery.id, input(c)); err != ErrAuthentication || out != nil {
			t.Fatal("recovery identity opened epoch ciphertext")
		}
		if out, err := p.Decrypt(ctx, kind, 1, epoch.id, input(c)); err != nil || !bytes.Equal(out, data) {
			t.Fatal("epoch round trip")
		}
	}
}

func TestNativeInvalidKeys(t *testing.T) {
	p := native(t)
	k := generate(t, p)
	ctx := t.Context()
	invalid := func(b []byte) []byte {
		c := bytes.Clone(b)
		i := len(c) - 1
		if c[i] == '8' {
			c[i] = '9'
		} else {
			c[i] = '8'
		}
		return c
	}
	for _, r := range []string{string(invalid([]byte(k.public))), strings.ToUpper(k.public), k.public + "\n", k.public + "\n" + k.public, "#" + k.public} {
		if err := p.ValidateRecipient(ctx, r); err != ErrInvalidKey {
			t.Fatal("accepted malformed recipient or leaked an error")
		}
	}
	badID := invalid(k.id)
	defer clear(badID)
	if r, err := p.Recipient(ctx, badID); err != ErrInvalidKey || r != "" {
		t.Fatal("accepted invalid identity checksum")
	}
	if out, err := p.Encrypt(ctx, Keyring, []string{k.public, k.public}, input(nil)); err != ErrInvalidKey || out != nil {
		t.Fatal("accepted duplicate recipient")
	}
}

func TestNativeAuthentication(t *testing.T) {
	p := native(t)
	k := generate(t, p)
	ctx := t.Context()
	data := bytes.Repeat([]byte{0xab}, 3*chunkLen+19)
	c := seal(t, p, Data, []string{k.public}, data)
	for _, i := range []int{len(intro) + len(hybrid), headerSize(1) - fieldLen - 1, headerSize(1), len(c) - 1} {
		bad := bytes.Clone(c)
		if bad[i] == 'A' {
			bad[i] = 'B'
		} else {
			bad[i] = 'A'
		}
		if out, err := p.Decrypt(ctx, Data, 1, k.id, input(bad)); err != ErrAuthentication || out != nil {
			t.Fatal("released bytes after tampering")
		}
	}
	for _, bad := range [][]byte{c[:len(c)-1], c[:len(c)-19-tagLen], append(bytes.Clone(c), 0), append(bytes.Clone(c), c...)} {
		if out, err := p.Decrypt(ctx, Data, 1, k.id, input(bad)); err != ErrAuthentication || out != nil {
			t.Fatal("accepted incomplete stream or extra bytes")
		}
	}
	for _, n := range []int{0, 1, chunkLen - 1, chunkLen, chunkLen + 1, len(data)} {
		msg := seal(t, p, Data, []string{k.public}, data[:n])
		if out, err := p.Decrypt(ctx, Data, 1, k.id, input(msg)); err != nil || !bytes.Equal(out, data[:n]) {
			t.Fatalf("chunk boundary %d: %v", n, err)
		}
	}
}

func TestNativeStreamBounds(t *testing.T) {
	p := native(t)
	k := generate(t, p)
	recipient := []string{k.public}
	n := maxControl - headerSize(1) - nonceLen - (maxControl/chunkLen)*tagLen
	b := make([]byte, maxControl+1)
	c := seal(t, p, SingleControl, recipient, b[:n])
	if len(c) != maxControl {
		t.Fatal("wrong size at control limit")
	}
	for _, size := range []int{n + 1, len(b)} {
		if out, err := p.Encrypt(t.Context(), SingleControl, recipient, input(b[:size])); err != ErrLimit || out != nil {
			t.Fatalf("control overflow: %v", err)
		}
	}
	large := seal(t, p, Data, recipient, b[:n+1])
	if out, err := p.Decrypt(t.Context(), SingleControl, 1, k.id, input(large)); err != ErrLimit || out != nil {
		t.Fatalf("oversized ciphertext: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if out, err := p.Decrypt(ctx, Data, 1, k.id, input(c)); err != ErrCanceled || out != nil {
		t.Fatal("accepted canceled decryption")
	}
}

// Exercise an actual private pipe larger than a typical argv or pipe limit.
func TestNativeFullRing(t *testing.T) {
	p := native(t)
	recipients := make([]string, maxStanzas)
	var last pair
	for i := range recipients {
		last = generate(t, p)
		recipients[i] = last.public
		if i != len(recipients)-1 {
			clear(last.id)
		}
	}
	msg := []byte("synthetic full recipient set")
	c := seal(t, p, Keyring, recipients, msg)
	out, err := p.Decrypt(t.Context(), Keyring, maxStanzas, last.id, input(c))
	if err != nil || !bytes.Equal(out, msg) {
		t.Fatalf("last recipient of maximum ring: %v", err)
	}
}

func TestNativeSourceFailures(t *testing.T) {
	p := native(t)
	k := generate(t, p)
	recipients := []string{k.public}
	c := seal(t, p, Data, recipients, []byte("synthetic message"))
	fail := func() io.ReadCloser {
		return io.NopCloser(io.MultiReader(bytes.NewReader(c), failingReader{}))
	}
	if out, err := p.Encrypt(t.Context(), Data, recipients, fail()); out != nil || err != ErrInput {
		t.Fatal("encrypted a partial read")
	}
	if out, err := p.Decrypt(t.Context(), Data, 1, k.id, fail()); out != nil || err != ErrInput {
		t.Fatal("released bytes after source failure at end of valid ciphertext")
	}
	if out, err := p.Decrypt(t.Context(), Data, 1, k.id, failedClose{bytes.NewReader(c)}); out != nil || err != ErrInput {
		t.Fatal("released bytes after failed source close")
	}
	r, w := io.Pipe()
	defer w.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	if out, err := p.Encrypt(ctx, Data, recipients, r); out != nil || err != ErrCanceled {
		t.Fatal("did not cancel blocked stdin")
	}
}

type failedClose struct{ io.Reader }

func (failedClose) Close() error { return io.ErrUnexpectedEOF }

func TestNativePinRechecked(t *testing.T) {
	p := native(t)
	for _, tool := range []binary{age, keygen} {
		tool.digest = strings.Repeat("0", 64)
		if out, err := p.run(t.Context(), tool, []string{"--version"}, nil, nil, 32, ErrCapability); out != nil || err != ErrCapability {
			t.Fatal("trusted a version string despite a digest mismatch")
		}
	}
}

func TestNativePartBoundary(t *testing.T) {
	p := native(t)
	k := generate(t, p)
	const part = 32 << 20
	plain := make([]byte, part)
	plain[part-1] = 1
	c := seal(t, p, Data, []string{k.public}, plain)
	join := func(a, b []byte) io.ReadCloser {
		return io.NopCloser(io.MultiReader(bytes.NewReader(a), bytes.NewReader(b)))
	}
	first, second := c[:part], c[part:]
	out, err := p.Decrypt(t.Context(), Data, 1, k.id, join(first, second))
	if err != nil || !bytes.Equal(out, plain) {
		t.Fatal("did not authenticate across a part boundary")
	}
	clear(out)
	for _, bad := range []io.ReadCloser{input(first), join(second, first)} {
		if out, err := p.Decrypt(t.Context(), Data, 1, k.id, bad); err == nil || out != nil {
			t.Fatal("returned part of a truncated or reordered package")
		}
	}
}
