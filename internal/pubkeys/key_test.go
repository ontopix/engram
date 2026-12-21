package pubkeys

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	_ "embed"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
)

// The recipient came from the pinned age-keygen v1.4.0 -pq. Only public
// material is retained. The Ed25519 test key uses an all-zero seed.
//
//go:embed testdata/native.pub
var nativeLine string

func TestNativeDeclaration(t *testing.T) {
	line := []byte(nativeLine)
	key, err := Parse(line)
	if err != nil {
		t.Fatal(err)
	}
	signing := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)).Public().(ed25519.PublicKey)
	if len(line) != 2042 || len(key.Recipient) != 1959 || !key.Signing.Equal(signing) || !bytes.Equal(key.Bytes(), line) {
		t.Fatal("incorrect native declaration round trip")
	}
	const want = "3636ae7f48bfb0411cc8639efbe49032ce75dd9d6bcdeafdef7817d27b214660"
	if key.Fingerprint() != want {
		t.Fatal("fingerprint must cover the entire line including LF")
	}
	clear(line)
	clear(key.Bytes())
	if key.Fingerprint() != want {
		t.Fatal("key aliases input or output buffer")
	}
}

// Build textual test cases from synthetic binary payloads. These are never
// used as encryption keys. Recompute the checksum even for invalid padding.
func syntheticRecipient(n uint32, padding byte) string {
	var payload [1216]byte
	binary.BigEndian.PutUint32(payload[:], n)
	encoder := base32.NewEncoding(alphabet).WithPadding(base32.NoPadding)
	words := []byte(encoder.EncodeToString(payload[:]))
	words[len(words)-1] = alphabet[padding]
	check := uint32(1)
	for _, b := range []byte("age1pq") {
		check = bech32Step(check, b>>5)
	}
	check = bech32Step(check, 0)
	for _, b := range []byte("age1pq") {
		check = bech32Step(check, b&31)
	}
	for _, b := range words {
		check = bech32Step(check, byte(strings.IndexByte(alphabet, b)))
	}
	for range 6 {
		check = bech32Step(check, 0)
	}
	check ^= 1
	for i := 5; i >= 0; i-- {
		words = append(words, alphabet[(check>>(i*5))&31])
	}
	return "age1pq1" + string(words)
}

func sample(n uint32) Key {
	seed := sha256.Sum256(fmt.Appendf(nil, "synthetic public key %d", n))
	return Key{Recipient: syntheticRecipient(n, 0), Signing: ed25519.NewKeyFromSeed(seed[:]).Public().(ed25519.PublicKey)}
}

func TestStrictLine(t *testing.T) {
	k := sample(1)
	line := func(recipient, signing string) string { return "engram-pubkey-v1 " + recipient + " " + signing + "\n" }
	r, s := k.Recipient, hex.EncodeToString(k.Signing)
	valid := line(r, s)
	if _, err := Parse([]byte(valid)); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"empty":               "",
		"old version":         strings.Replace(valid, "v1", "v0", 1),
		"BOM":                 "\ufeff" + valid,
		"newline missing":     strings.TrimSuffix(valid, "\n"),
		"CRLF":                strings.TrimSuffix(valid, "\n") + "\r\n",
		"two lines":           valid + valid,
		"leading space":       " " + valid,
		"trailing space":      strings.TrimSuffix(valid, "\n") + " \n",
		"double space":        strings.Replace(valid, " ", "  ", 1),
		"first separator":     strings.Replace(valid, " ", "\t", 1),
		"second separator":    strings.Replace(valid, r+" ", r+"\t", 1),
		"NUL terminator":      strings.TrimSuffix(valid, "\n") + "\x00",
		"quoted key":          line(r, "\""+s+"\""),
		"role":                strings.TrimSuffix(valid, "\n") + " writer\n",
		"wrong hrp":           line("age1zz1"+r[7:], s),
		"uppercase recipient": line(strings.ToUpper(r), s),
		"invalid alphabet":    line(r[:9]+"b"+r[10:], s),
		"non-ASCII":           line(r[:9]+"á"+r[11:], s),
		"short recipient":     line(r[:len(r)-1], s),
		"long recipient":      line(r+"q", s),
		"checksum":            line(r[:7]+"p"+r[8:], s),
		"zero signing":        line(r, strings.Repeat("0", 64)),
		"uppercase signing":   line(r, strings.ToUpper(s)),
		"short signing":       line(r, s[1:]),
		"long signing":        line(r, s+"a"),
		"non-hex signing":     line(r, "g"+s[1:]),
		"padding bit 0":       line(syntheticRecipient(1, 1), s),
		"padding bit 1":       line(syntheticRecipient(1, 2), s),
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := Parse([]byte(text)); err == nil || got.Recipient != "" || got.Signing != nil {
				t.Fatal("accepted malformed declaration or returned partial key")
			}
		})
	}
}

func TestInvalidKeyHasNoEncoding(t *testing.T) {
	k := sample(1)
	for _, bad := range []Key{{}, {Recipient: k.Recipient, Signing: k.Signing[1:]}, {Recipient: k.Recipient, Signing: make([]byte, 32)}, {Recipient: "age1", Signing: k.Signing}} {
		if bad.Bytes() != nil || bad.Fingerprint() != "" {
			t.Fatal("invalid key acquired a declaration or fingerprint")
		}
	}
}
