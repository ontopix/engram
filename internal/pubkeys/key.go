// Package pubkeys parses public key pairs and resolves additive directory
// declarations in an in-memory snapshot. It grants no publishing authority.
package pubkeys

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
)

const (
	header       = "engram-pubkey-v1 "
	recipientLen = 1959
	separator    = len(header) + recipientLen
	lineLen      = separator + 1 + 2*ed25519.PublicKeySize + 1
	ageHRP       = "age1pq"
	alphabet     = "qpzry9x8gf2tvdw0s3jn54khce6mua7l"
)

var errKey = errors.New("pubkeys: invalid public key declaration")

// Key pairs a hybrid age recipient with a signing public key.
type Key struct {
	Recipient string
	Signing   ed25519.PublicKey
}

// Parse accepts only the exact ASCII line produced by Bytes, including LF.
// The native provider must validate both keys before use.
func Parse(data []byte) (Key, error) {
	if len(data) != lineLen {
		return Key{}, errKey
	}
	k := Key{
		Recipient: string(data[len(header):separator]),
		Signing:   make(ed25519.PublicKey, ed25519.PublicKeySize),
	}
	// A byte comparison enforces the header, separators, lowercase hex
	// and final LF without trimming or normalizing the input.
	if _, err := hex.Decode(k.Signing, data[separator+1:lineLen-1]); err != nil || !bytes.Equal(data, k.Bytes()) {
		return Key{}, errKey
	}
	return k, nil
}

// Bytes returns a fresh canonical line, or nil for an invalid Key.
func (k Key) Bytes() []byte {
	var zero [ed25519.PublicKeySize]byte
	if len(k.Signing) != len(zero) || bytes.Equal(k.Signing, zero[:]) || !validRecipient(k.Recipient) {
		return nil
	}
	b := make([]byte, 0, lineLen)
	b = append(b, header...)
	b = append(b, k.Recipient...)
	b = append(b, ' ')
	b = hex.AppendEncode(b, k.Signing)
	return append(b, '\n')
}

// Fingerprint hashes the entire declaration including LF. An invalid Key
// has no fingerprint and returns the empty string.
func (k Key) Fingerprint() string {
	b := k.Bytes()
	if b == nil {
		return ""
	}
	return fingerprint(b)
}

func fingerprint(line []byte) string {
	sum := sha256.Sum256(line)
	return hex.EncodeToString(sum[:])
}

// age v1.4 hybrid recipients use long Bech32 with HRP "age1pq". The
// separator is the second '1'. This checks the encoding only.
func validRecipient(s string) bool {
	if len(s) != recipientLen || !strings.HasPrefix(s, ageHRP+"1") {
		return false
	}

	// Bech32 polymod over the expanded HRP, data and six checksum words.
	check := uint32(1)
	for i := range len(ageHRP) {
		check = bech32Step(check, ageHRP[i]>>5)
	}
	check = bech32Step(check, 0)
	for i := range len(ageHRP) {
		check = bech32Step(check, ageHRP[i]&31)
	}
	for i := len(ageHRP) + 1; i < len(s); i++ {
		v := strings.IndexByte(alphabet, s[i])
		// 1216 bytes occupy 1946 five-bit words with two zero pad bits.
		if v < 0 || i == len(s)-7 && v&3 != 0 {
			return false
		}
		check = bech32Step(check, byte(v))
	}
	return check == 1
}

func bech32Step(check uint32, value byte) uint32 {
	top := check >> 25
	check = (check&0x1ffffff)<<5 ^ uint32(value)
	for i, g := range [...]uint32{0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3} {
		if top&(1<<i) != 0 {
			check ^= g
		}
	}
	return check
}
