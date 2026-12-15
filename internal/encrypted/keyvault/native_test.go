//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package keyvault

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
)

func native(t *testing.T) *ageprovider.Provider {
	t.Helper()
	path := os.Getenv("ENGRAM_TEST_AGE_DIR")
	if path == "" {
		t.Skip("set ENGRAM_TEST_AGE_DIR to the verified age directory")
	}
	p, err := ageprovider.Open(t.Context(), path)
	must(t, err)
	return p
}

func checkSigning(t *testing.T, pub ed25519.PublicKey, key ed25519.PrivateKey, present bool) {
	t.Helper()
	if !present {
		if pub != nil || key != nil {
			t.Fatal("unexpected signing capability")
		}
		return
	}
	msg := []byte("synthetic signing check")
	if len(key) != ed25519.PrivateKeySize || len(pub) != ed25519.PublicKeySize ||
		!ed25519.Verify(pub, msg, ed25519.Sign(key, msg)) {
		t.Fatal("invalid signing key")
	}
}

func TestNativeRolesAndRecovery(t *testing.T) {
	p := native(t)
	ctx := t.Context()
	seen := map[string]bool{}
	for _, role := range []string{"member", "owner", "recovery"} {
		t.Run(role, func(t *testing.T) {
			master := testMaster(t)
			dir := filepath.Join(temp(t), "vault")
			pub, err := Create(ctx, dir, master, p, role)
			must(t, err)
			if pub.Role != role || !strings.HasPrefix(pub.Recipient, "age1pq1") || seen[pub.Recipient] {
				t.Fatal("invalid or reused recipient")
			}
			seen[pub.Recipient] = true
			k, err := Open(ctx, dir, master, p)
			must(t, err)
			defer k.Destroy()
			if !reflect.DeepEqual(k.Public, pub) || (role == "owner" && pub.Writer.Equal(pub.Administrator)) {
				t.Fatal("unexpected public keys")
			}
			checkSigning(t, pub.Writer, k.Writer, role != "recovery")
			checkSigning(t, pub.Administrator, k.Administrator, role == "owner")
			encoded, err := json.Marshal(k)
			must(t, err)
			if bytes.Contains(encoded, []byte(`"Identity"`)) || fmt.Sprintf("%#v", k) != "[private keys]" {
				t.Fatal("keys exposed in diagnostics")
			}
			image, err := Backup(ctx, dir, master, p)
			must(t, err)
			raw, err := os.ReadFile(filepath.Join(dir, current))
			must(t, err)
			if !bytes.Equal(raw, image) || len(image) != imageSize || bytes.Contains(raw, master) ||
				bytes.Contains(raw, k.Identity) || k.Writer != nil && bytes.Contains(raw, k.Writer[:32]) ||
				k.Administrator != nil && bytes.Contains(raw, k.Administrator[:32]) {
				t.Fatal("backup or storage exposed secrets or changed the image")
			}
			if got, err := Unseal(master, identityAAD, image); err != unavailable || got != nil {
				t.Fatal("journal API opened an identity")
			}
			target := temp(t)
			restored, err := Restore(ctx, target, master, p, image)
			must(t, err)
			if !reflect.DeepEqual(restored, pub) {
				t.Fatal("changed public keys on restore")
			}
			copyImage, err := os.ReadFile(filepath.Join(target, current))
			must(t, err)
			if !bytes.Equal(image, copyImage) {
				t.Fatal("restore changed ciphertext")
			}
			other, err := Open(ctx, target, master, p)
			must(t, err)
			defer other.Destroy()
			if !reflect.DeepEqual(k, other) {
				t.Fatal("changed private keys on restore")
			}
			msg := []byte("synthetic challenge")
			packet, err := p.Encrypt(ctx, ageprovider.SingleControl, []string{pub.Recipient}, io.NopCloser(bytes.NewReader(msg)))
			must(t, err)
			plain, err := p.Decrypt(ctx, ageprovider.SingleControl, 1, other.Identity, io.NopCloser(bytes.NewReader(packet)))
			must(t, err)
			defer clear(plain)
			if !bytes.Equal(plain, msg) {
				t.Fatal("restored hybrid decryption failed")
			}
			buffers := [][]byte{k.Identity, k.Writer, k.Administrator}
			k.Destroy()
			k.Destroy()
			for _, buf := range buffers {
				if !bytes.Equal(buf, make([]byte, len(buf))) {
					t.Fatal("retained key bytes")
				}
			}
		})
	}
}

func TestNativeRejections(t *testing.T) {
	p := native(t)
	ctx := t.Context()
	master, wrong := testMaster(t), testMaster(t)
	dir := temp(t)
	reject := func(pub Public, err error) {
		t.Helper()
		if err != unavailable || !reflect.DeepEqual(pub, Public{}) {
			t.Fatal("unexpected public result or diagnostic")
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	reject(Create(canceled, dir, master, p, "owner"))
	reject(Create(ctx, dir, master, p, "Owner"))
	reject(Create(ctx, dir, master[:31], p, "member"))
	reject(Create(ctx, dir, master, nil, "member"))
	reject(Create(ctx, dir, master, &ageprovider.Provider{}, "recovery"))
	_, err := Create(ctx, dir, master, p, "owner")
	must(t, err)
	image, err := Backup(ctx, dir, master, p)
	must(t, err)
	reject(Create(ctx, dir, master, p, "member"))
	reject(Restore(ctx, dir, master, p, image))
	if got, err := Open(ctx, dir, wrong, p); err != unavailable || got != nil {
		t.Fatal("opened with wrong master")
	}
	if got, err := Backup(ctx, dir, wrong, p); err != unavailable || got != nil {
		t.Fatal("unauthenticated backup")
	}
	if got, err := Open(ctx, dir, master, &ageprovider.Provider{}); err != unavailable || got != nil {
		t.Fatal("opened without native validation")
	}
	check, err := Backup(ctx, dir, master, p)
	if err != nil || !bytes.Equal(image, check) {
		t.Fatal("failed requests changed the original")
	}
	target := filepath.Join(temp(t), "absent")
	reject(Restore(ctx, target, wrong, p, image))
	reject(Restore(ctx, target, master, p, image[1:]))
	reject(Restore(ctx, target, master, p, append(bytes.Clone(image), 0)))
	journal, err := Seal(master, identityAAD, make([]byte, recordSize))
	must(t, err)
	reject(Restore(ctx, target, master, p, journal))
	gcm, err := aead(master)
	must(t, err)
	for _, corrupt := range []func([]byte){
		func(b []byte) { b[0] = 0xff },
		func(b []byte) { b[0] = 1 },
		func(b []byte) { b[0] = 3 },
		func(b []byte) { b[writerAt-1] ^= 1 },
		func(b []byte) { clear(b[writerAt:adminAt]) },
		func(b []byte) { clear(b[adminAt:]) },
		func(b []byte) { copy(b[adminAt:], b[writerAt:adminAt]) },
	} {
		record, err := gcm.Open(nil, nil, image, []byte(identityAAD))
		must(t, err)
		corrupt(record)
		bad := gcm.Seal(nil, nil, record, []byte(identityAAD))
		clear(record)
		reject(Restore(ctx, target, master, p, bad))
	}
	image[len(image)-1] ^= 1
	reject(Restore(ctx, target, master, p, image))
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatal("invalid restore touched the target")
	}
	must(t, os.WriteFile(filepath.Join(dir, current), image, 0600))
	if got, err := Open(ctx, dir, master, p); err != unavailable || got != nil {
		t.Fatal("opened tampered identity")
	}
	if got, err := Backup(ctx, dir, master, p); err != unavailable || got != nil {
		t.Fatal("exported tampered identity")
	}
}
