package ageprovider

import (
	"bytes"
	"context"
	"io"
	"testing"
)

// Stream the synthetic input with a final marker. Avoid keeping a third
// full-size copy alongside ciphertext and quarantined plaintext under -race.
type zeros struct{}

func (zeros) Read(b []byte) (int, error) {
	clear(b)
	return len(b), nil
}

func boundaryInput(n int) io.ReadCloser {
	return io.NopCloser(io.MultiReader(io.LimitReader(zeros{}, int64(n-1)), bytes.NewReader([]byte{1})))
}

func checkPlaintext(t *testing.T, out []byte, n int, err error) {
	t.Helper()
	defer clear(out)
	if err != nil || len(out) != n || out[n-1] != 1 || bytes.Count(out, []byte{0}) != n-1 {
		t.Fatalf("round trip of %d bytes returned %d bytes, error %v", n, len(out), err)
	}
}

// Produce an independently authenticated, one-byte oversized fixture with
// the pinned native tool. Only this test calls the private process runner
// with room for that extra byte. The provider keeps its normal limits.
func oversizedFixture(t *testing.T, p *Provider, recipients []string, id []byte, plain, size int) []byte {
	t.Helper()
	list, err := recipientList(recipients)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	src := boundaryInput(plain)
	defer src.Close()
	c, err := p.run(ctx, age, []string{"-e", "-R", keyFD}, src, list, size, ErrCapability)
	if err != nil || len(c) != size {
		t.Fatalf("native fixture size %d, want %d, error %v", len(c), size, err)
	}
	out, err := p.run(ctx, age, []string{"-d", "-i", keyFD}, bytes.NewReader(c), id, plain, ErrAuthentication)
	checkPlaintext(t, out, plain, err)
	return c
}

func TestNativeStreamBounds(t *testing.T) {
	p := native(t)
	// Fixed reference lengths are independent of encryptedSize and the
	// implementation's limit constants. All four +1 cases fit the same
	// final age chunk as the corresponding exact-size ciphertext.
	for _, tc := range []struct {
		name                  string
		kind                  FileKind
		stanzas, plain, limit int
	}{
		{"Data", Data, 1, 67_090_837, 64 << 20},
		{"SingleControl", SingleControl, 1, 2_094_997, 2 << 20},
		{"KeyringOne", Keyring, 1, 2_094_997, 2 << 20},
		{"KeyringTwo", Keyring, 2, 2_093_440, 2 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := generate(t, p)
			recipients := []string{k.public}
			if tc.stanzas == 2 {
				recipients = append(recipients, generate(t, p).public)
			}
			t.Run("Exact", func(t *testing.T) {
				c, err := p.Encrypt(t.Context(), tc.kind, recipients, boundaryInput(tc.plain))
				if err != nil || len(c) != tc.limit || cap(c) > tc.limit {
					t.Fatalf("ciphertext len %d cap %d, limit %d, error %v", len(c), cap(c), tc.limit, err)
				}
				if got, err := StanzaCount(c); err != nil || got != tc.stanzas {
					t.Fatal("invalid framing at exact limit")
				}
				out, err := p.Decrypt(t.Context(), tc.kind, tc.stanzas, k.id, input(c))
				checkPlaintext(t, out, tc.plain, err)

				// Supply a complete valid prefix, then the extra byte in a
				// separate read. A silent EOF at the limit would accept it.
				trailing := io.NopCloser(io.MultiReader(bytes.NewReader(c), bytes.NewReader([]byte{0})))
				if out, err := p.Decrypt(t.Context(), tc.kind, tc.stanzas, k.id, trailing); err != ErrLimit || out != nil {
					t.Fatalf("valid prefix plus extra byte returned %d bytes, error %v", len(out), err)
				}
			})
			t.Run("ValidPlusOne", func(t *testing.T) {
				c := oversizedFixture(t, p, recipients, k.id, tc.plain+1, tc.limit+1)
				got, err := StanzaCount(c)
				if tc.stanzas == 1 && tc.kind != Data {
					// A generic one-stanza header cannot distinguish control from data.
					if got != 1 || err != nil {
						t.Fatal("expected a structurally valid single-recipient data envelope")
					}
				} else if err != ErrLimit || got != 0 {
					t.Fatal("framing check missed an unambiguous ciphertext overflow")
				}
				if out, err := p.Decrypt(t.Context(), tc.kind, tc.stanzas, k.id, input(c)); err != ErrLimit || out != nil {
					t.Fatalf("oversized valid ciphertext returned %d bytes, error %v", len(out), err)
				}
			})
			t.Run("Plaintext", func(t *testing.T) {
				for _, size := range []int{tc.plain + 1, tc.limit, tc.limit + 1} {
					if out, err := p.Encrypt(t.Context(), tc.kind, recipients, boundaryInput(size)); err != ErrLimit || out != nil {
						t.Fatalf("plaintext size %d returned %d bytes, error %v", size, len(out), err)
					}
				}
			})
		})
	}
}
