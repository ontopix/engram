package keyvault

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"strings"
	"testing"
)

func testMaster(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, 32)
	rand.Read(key)
	t.Cleanup(func() { clear(key) })
	return key
}

func TestJournal(t *testing.T) {
	master := testMaster(t)
	wantMaster := bytes.Clone(master)
	defer clear(wantMaster)
	const purpose = "channel-A/journal/42"
	for _, size := range []int{0, 1, 142, 8 << 20} {
		data := bytes.Repeat([]byte{0xac}, size)
		a, err := Seal(master, purpose, data)
		if err != nil || len(a) != size+28 {
			t.Fatal("seal length", size)
		}
		b, err := Seal(master, purpose, data)
		if err != nil || bytes.Equal(a[:12], b[:12]) {
			t.Fatal("nonce reuse")
		}
		plain, err := Unseal(master, purpose, a)
		if err != nil || !bytes.Equal(plain, data) {
			t.Fatal("journal mismatch")
		}
		clear(plain)
		// Check the envelope with the explicit-nonce standard library API.
		block, err := aes.NewCipher(wantMaster)
		if err != nil {
			t.Fatal("AES")
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			t.Fatal("GCM")
		}
		plain, err = gcm.Open(nil, a[:12], a[12:], []byte(journalAAD+purpose))
		if err != nil || !bytes.Equal(plain, data) {
			t.Fatal("unexpected AES-256-GCM framing")
		}
		clear(plain)
	}
	if !bytes.Equal(master, wantMaster) {
		t.Fatal("mutated borrowed master")
	}
}

func TestJournalRejects(t *testing.T) {
	master := testMaster(t)
	const purpose = "scope"
	image, err := Seal(master, purpose, []byte("synthetic image"))
	if err != nil {
		t.Fatal(err)
	}
	reject := func(key []byte, context string, data []byte) {
		t.Helper()
		if got, err := Unseal(key, context, data); got != nil || err != unavailable {
			t.Fatal("unexpected plaintext or diagnostic")
		}
	}
	for _, key := range [][]byte{nil, master[:16], master[:24], master[:31], make([]byte, 32), make([]byte, 33)} {
		if got, err := Seal(key, purpose, nil); got != nil || err != unavailable {
			t.Fatal("invalid master")
		}
		reject(key, purpose, image)
	}
	for _, p := range []string{"", "\t ", strings.Repeat("x", 4097)} {
		if got, err := Seal(master, p, nil); got != nil || err != unavailable {
			t.Fatal("invalid purpose")
		}
		reject(master, p, image)
	}
	if _, err := Seal(master, strings.Repeat("x", 4096), nil); err != nil {
		t.Fatal("maximum purpose")
	}
	reject(testMaster(t), purpose, image)
	reject(master, purpose+" ", image)
	reject(master, purpose+"\x00", image)
	reject(master, purpose, append(bytes.Clone(image), 0))
	for i := range image {
		reject(master, purpose, image[:i])
		tampered := bytes.Clone(image)
		tampered[i] ^= 1
		reject(master, purpose, tampered)
	}
	if got, err := Seal(master, purpose, make([]byte, (8<<20)+1)); got != nil || err != unavailable {
		t.Fatal("oversize journal")
	}
	reject(master, purpose, make([]byte, (8<<20)+29))
	gcm, err := aead(master)
	if err != nil {
		t.Fatal(err)
	}
	vault := gcm.Seal(nil, nil, make([]byte, recordSize), []byte(identityAAD))
	reject(master, identityAAD, vault)
}
