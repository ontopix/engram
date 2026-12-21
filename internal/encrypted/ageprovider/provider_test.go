package ageprovider

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNoFallback(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	for _, path := range []string{"", "age", ".", filepath.Join(dir, "missing"), dir} {
		if p, err := Open(t.Context(), path); p != nil || err != ErrCapability {
			t.Fatal("accepted implicit, missing or unsupported toolchain")
		}
	}
	// A file of the correct length with plausible version text cannot pass
	// the digest check or trigger execution.
	fake := filepath.Join(dir, age.name)
	buf := make([]byte, age.size)
	copy(buf, "#!/bin/sh\necho "+version+"\n")
	if err := os.WriteFile(fake, buf, 0500); err != nil {
		t.Fatal("creating fake tool")
	}
	if f := age.verified(fake); f != nil {
		f.Close()
		t.Fatal("verified an impostor")
	}
	if p, err := Open(t.Context(), dir); p != nil || err != ErrCapability {
		t.Fatal("opened an impostor")
	}
	if id, r, err := new(Provider).Generate(t.Context()); id != nil || r != "" || err != ErrCapability {
		t.Fatal("zero provider selected a tool")
	}
}

func TestKeyGatesBeforeInvocation(t *testing.T) {
	p := new(Provider)
	ctx := t.Context()
	pad := func(prefix string, n int) string { return prefix + strings.Repeat("q", n-len(prefix)) }
	for _, prefix := range []string{"age1q", "age1tagpq1", "age1plugin1", "ssh-ed25519 ", "ssh-rsa ", "scrypt ", "#", "AGE1PQ1", publicPrefix + "Q", publicPrefix + "\n", publicPrefix + "\x00"} {
		if err := p.ValidateRecipient(ctx, pad(prefix, publicLen)); err != ErrInvalidKey {
			t.Fatal("unsupported recipient reached helper")
		}
	}
	for _, prefix := range []string{"AGE-SECRET-KEY-1", "AGE-PLUGIN-", "-----BEGIN", "age-encryption", "age-secret-key-pq-1", privatePrefix + "\r", privatePrefix + "\n", privatePrefix + "1"} {
		id := []byte(prefix + strings.Repeat("Q", privateLen-len(prefix)))
		if r, err := p.Recipient(ctx, id); r != "" || err != ErrInvalidKey {
			t.Fatal("unsupported identity reached keygen")
		}
		if out, err := p.Decrypt(ctx, Data, 1, id, input(framing(1))); out != nil || err != ErrInvalidKey {
			t.Fatal("unsupported identity reached age")
		}
	}
}

func TestStreamGuards(t *testing.T) {
	ctx := t.Context()
	p := new(Provider)
	for _, tc := range []struct {
		kind FileKind
		n    int
		want Error
	}{
		{0, 1, ErrFormat}, {Keyring, -1, ErrFormat}, {Keyring, 0, ErrFormat}, {Keyring, maxStanzas + 1, ErrLimit}, {SingleControl, 2, ErrFormat}, {Data, 2, ErrFormat},
	} {
		out, err := p.Decrypt(ctx, tc.kind, tc.n, nil, input(nil))
		if out != nil || err != tc.want {
			t.Fatal("invalid file kind or count reached key handling")
		}
	}
	if out, err := p.Encrypt(ctx, Data, nil, nil); out != nil || err != ErrInput {
		t.Fatal("accepted absent input")
	}
	s := &source{r: bytes.NewReader([]byte("abcd")), limit: 3}
	if _, err := io.ReadAll(s); err != ErrLimit {
		t.Fatal("read a prefix as a complete stream")
	}
	if out, err := stream(ctx, input([]byte("extra")), Data, 1, func(context.Context, *source) ([]byte, error) { return []byte("private"), nil }); out != nil || err != ErrInput {
		t.Fatal("accepted short read")
	}
}

func TestCanceledHeaderRead(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	id := []byte(privatePrefix + strings.Repeat("Q", privateLen-len(privatePrefix)))
	if out, err := new(Provider).Decrypt(ctx, Data, 1, id, r); out != nil || err != ErrCanceled {
		t.Fatal("blocked header read did not stop safely")
	}
}

func TestSlotLimit(t *testing.T) {
	for range cap(slots) {
		slots <- struct{}{}
		defer func() { <-slots }()
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, _, err := new(Provider).Generate(ctx); err != ErrCanceled {
		t.Fatal("helper concurrency was not bounded")
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) {
	return 0, errors.New("private-synthetic-marker")
}

func TestPrivateReadError(t *testing.T) {
	id := []byte(privatePrefix + strings.Repeat("Q", privateLen-len(privatePrefix)))
	out, err := new(Provider).Decrypt(t.Context(), Data, 1, id, io.NopCloser(failingReader{}))
	if out != nil || err != ErrInput {
		t.Fatal("leaked source error")
	}
}

func TestReleaseTargets(t *testing.T) {
	seen := make(map[string]bool)
	for _, target := range [][2]string{{"darwin", "arm64"}, {"linux", "amd64"}, {"linux", "arm64"}} {
		a, b := releaseBinaries(target[0], target[1])
		if a.name != "age" || b.name != "age-keygen" {
			t.Fatal("unexpected binary name")
		}
		for _, tool := range []binary{a, b} {
			digest, err := hex.DecodeString(tool.digest)
			if err != nil || len(digest) != 32 || seen[tool.digest] || tool.size <= 0 {
				t.Fatal("invalid or reused binary pin", target)
			}
			seen[tool.digest] = true
		}
	}
	for _, target := range [][2]string{{"darwin", "amd64"}, {"linux", "386"}, {"android", "arm64"}, {"ios", "arm64"}, {"windows", "amd64"}} {
		a, b := releaseBinaries(target[0], target[1])
		if a.digest != "" || b.digest != "" {
			t.Fatal("unexpected fallback pin", target)
		}
	}
}
