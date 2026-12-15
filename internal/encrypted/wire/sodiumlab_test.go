//go:build ed25519lab && ((darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64)))

package wire

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Only the opt-in lab tests read the operator's two explicit inputs. Missing
// pins fail the requested experiment rather than skipping the native tests.
func labInputs(t *testing.T) (string, [sha256.Size]byte) {
	t.Helper()
	path := os.Getenv("ENGRAM_ED25519_LAB_HELPER")
	hash, err := hex.DecodeString(os.Getenv("ENGRAM_ED25519_LAB_SHA256"))
	if path == "" || err != nil || len(hash) != sha256.Size {
		t.Fatal("supply the laboratory path and independent SHA-256 per tools/ed25519check")
	}
	return path, [sha256.Size]byte(hash)
}

func labValidator(t *testing.T) PointValidator {
	t.Helper()
	path, pin := labInputs(t)
	return SodiumLabValidator(t.Context(), path, pin, 2*time.Second)
}

func TestSodiumLabVectors(t *testing.T) {
	check := labValidator(t)
	// RFC 8032 section 7.1, tests 1 and 2. Only A goes to the helper.
	for _, v := range []struct{ key, msg, sig string }{
		{"d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a", "",
			"e5564300c360ac729086e2cc806e828a84877f1eb8e5d974d873e065224901555fb8821590a33bacc61e39701cf9b46bd25bf5f0595bbe24655141438e7a100b"},
		{"3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c", "72",
			"92a009a9f0d4cab8720e820b5f642540a2b27b5416503f8fb3762223ebdb69da085ac1e43e15996e458f3613d0f11d8c387b2eaeb4302aeeb00d291612bb0c00"},
	} {
		key := must(hex.DecodeString(v.key))
		msg := must(hex.DecodeString(v.msg))
		sig := must(hex.DecodeString(v.sig))
		if err := check.Validate(key); err != nil {
			t.Fatalf("RFC public key: %v", err)
		}
		if !verify(publicKey(key), msg, sig) {
			t.Fatal("RFC signature rejected")
		}
		sig[63] ^= 1
		if verify(publicKey(key), msg, sig) {
			t.Fatal("modified signature accepted")
		}
	}
	for i := 0; i < 8; i++ {
		key, _, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := check.Validate(key); err != nil {
			t.Fatalf("unsigned fresh key: %v", err)
		}
	}
	for name, encoded := range map[string]string{
		"identity":      "01" + strings.Repeat("00", 31),
		"order 2":       "ec" + strings.Repeat("ff", 30) + "7f",
		"order 4":       strings.Repeat("00", 32),
		"off curve":     "02" + strings.Repeat("00", 31),
		"negative zero": "01" + strings.Repeat("00", 30) + "80",
		"unreduced":     "ee" + strings.Repeat("ff", 30) + "7f",
		// libsodium 1.0.22, test/default/core_ed25519.c, not_main_subgroup_p.
		// This rejection represents the extra local restriction.
		"outside main subgroup": "95" + strings.Repeat("99", 31),
	} {
		t.Run(name, func(t *testing.T) {
			if err := check.Validate(must(hex.DecodeString(encoded))); err != ErrKey {
				t.Fatalf("expected a negative point verdict, got %v", err)
			}
		})
	}
}

func TestSodiumLabHistory(t *testing.T) {
	f := genesis()
	check := labValidator(t)
	t.Setenv("PATH", privateLabDir(t))
	for i, c := range f.chain {
		key := rootKey
		if i == 2 {
			key = northKey
		}
		r := must(ParseRecord(c.Record))
		raw, sig, err := r.Sign(t.Context(), public(key), check, func(_ context.Context, kind string, raw []byte) ([]byte, error) {
			if kind != r.Kind || !bytes.Equal(raw, c.Record) {
				t.Fatal("unexpected signing request")
			}
			return ed25519.Sign(syntheticKey(key), raw), nil
		})
		if err != nil || !bytes.Equal(raw, c.Record) || !bytes.Equal(sig, c.Signature) {
			t.Fatalf("changed signed bytes at %d: %v", i, err)
		}
	}
	a := must(f.inspect(t).VerifyAdmin(t.Context(), public(rootKey), check))
	s := must(a.VerifyWriters(t.Context(), f.rosters))
	if s.Head().Sequence != 3 || s.Head().Frozen || s.Head().PolicyID != f.id(1) || s.Head().DataID != f.id(2) {
		t.Fatal("wrong signed A1/P1/D1 state")
	}
	if fp, ok := s.WriterFingerprint(f.id(2)); !ok || fp != hash(public(northKey)) {
		t.Fatal("missing or incorrect data signer")
	}
	f.rosters[f.policy] = append(f.rosters[f.policy], Writer{Member: hash([]byte("other")), Key: make([]byte, 32)})
	if s, err := a.VerifyWriters(t.Context(), f.rosters); s != nil || err != ErrKey {
		t.Fatal("accepted unused small-order key")
	}
	f = genesis()
	f.chain[2].Signature[0] ^= 1
	a = must(f.inspect(t).VerifyAdmin(t.Context(), public(rootKey), check))
	if s, err := a.VerifyWriters(t.Context(), f.rosters); s != nil || err != ErrSignature {
		t.Fatal("point validation replaced signature verification")
	}
}

func TestSodiumLabPin(t *testing.T) {
	path, pin := labInputs(t)
	image := must(pinnedLabImage(path, pin))
	dir := privateLabDir(t)
	copyPath := filepath.Join(dir, "check")
	key := public(rootKey)
	validator := func(path string, pin [sha256.Size]byte) PointValidator {
		return SodiumLabValidator(t.Context(), path, pin, 2*time.Second)
	}
	fail := func(v PointValidator) {
		t.Helper()
		if err := v.Validate(key); err != ErrCapability {
			t.Fatalf("wanted capability failure, got %v", err)
		}
	}
	v := validator(copyPath, pin)
	fail(v) // missing
	fail(validator(filepath.Base(path), pin))
	fail(validator(path, [sha256.Size]byte{}))
	wrong := pin
	wrong[5] ^= 1
	fail(validator(path, wrong))
	if err := os.WriteFile(copyPath, image, 0500); err != nil {
		t.Fatal(err)
	}
	if err := v.Validate(key); err != nil {
		t.Fatal(err)
	}
	if err := v.Validate(key); err != nil {
		t.Fatal("failed repeated check", err)
	}
	marker := filepath.Join(dir, ".git")
	if err := os.WriteFile(marker, []byte("gitdir: elsewhere"), 0600); err != nil {
		t.Fatal(err)
	}
	fail(v)
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "alias")
	if err := os.Link(copyPath, alias); err != nil {
		t.Fatal(err)
	}
	fail(v)
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	fail(v)
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(copyPath, 0700); err != nil {
		t.Fatal(err)
	}
	fail(v)
	if err := os.Remove(copyPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, copyPath); err != nil {
		t.Fatal(err)
	}
	fail(v)
	if err := os.Remove(copyPath); err != nil {
		t.Fatal(err)
	}
	image[len(image)-1] ^= 1
	if err := os.WriteFile(copyPath, image, 0500); err != nil {
		t.Fatal(err)
	}
	fail(v) // same length, changed bytes after a successful call
	if err := os.Remove(copyPath); err != nil {
		t.Fatal(err)
	}
	fail(v) // disappeared after the positive cache entry
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	fail(SodiumLabValidator(ctx, path, pin, time.Second))
	fail(SodiumLabValidator(t.Context(), path, pin, 0))
	fail(SodiumLabValidator(t.Context(), path, pin, time.Nanosecond))
}

func TestSodiumLabStdin(t *testing.T) {
	path, pin := labInputs(t)
	exe := filepath.Join(privateLabDir(t), "check")
	if err := os.WriteFile(exe, must(pinnedLabImage(path, pin)), 0500); err != nil {
		t.Fatal(err)
	}
	key := public(rootKey)
	for _, input := range [][]byte{nil, key[:31], append(bytes.Clone(key), '\n'), bytes.Repeat(key, 2)} {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		cmd := exec.CommandContext(ctx, exe)
		cmd.Dir = "/"
		cmd.Env = []string{}
		cmd.Stdin = bytes.NewReader(input)
		var out, diagnostic labReply
		cmd.Stdout, cmd.Stderr = &out, &diagnostic
		err := cmd.Run()
		cancel()
		var status *exec.ExitError
		if !errors.As(err, &status) || status.ExitCode() != 2 || out.value != 0 || diagnostic.value != 0 {
			t.Fatalf("wrong result for %d input bytes", len(input))
		}
	}
}

func TestSodiumLabBatch(t *testing.T) {
	path, pin := labInputs(t)
	ctx := t.Context()
	exe := filepath.Join(privateLabDir(t), "check")
	if err := os.WriteFile(exe, must(pinnedLabImage(path, pin)), 0500); err != nil {
		t.Fatal(err)
	}
	audit := NewPointAudit(exe, pin, 5*time.Second)
	a, b := publicKey(public(rootKey)), publicKey(public(northKey))
	if err := audit.Validate(ctx, []publicKey{a, b, {}}); err != ErrKey || len(audit.points.accepted) != 0 {
		t.Fatal("partially cached invalid batch", err)
	}
	if err := audit.Validate(ctx, []publicKey{a, a, b}); err != nil || len(audit.points.accepted) != 2 {
		t.Fatal("batch", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := audit.Validator(cancelled)(a); err != ErrCapability {
		t.Fatal("cached cancellation ignored", err)
	}
	if err := audit.Validator(ctx)(b); err != nil {
		t.Fatal("borrowed a cancelled context", err)
	}
	if err := os.Chmod(exe, 0700); err != nil {
		t.Fatal(err)
	}
	if err := audit.Validate(ctx, []publicKey{a, b}); err != ErrCapability {
		t.Fatal("cache bypassed pin", err)
	}
	if err := audit.Validator(ctx)(a); err != ErrCapability {
		t.Fatal("single cache bypassed pin", err)
	}
}
