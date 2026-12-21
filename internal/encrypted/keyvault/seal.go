// Package keyvault provides experimental local custody for encrypted identities
// and private journal images. The host owns the master key and all trust pins.
package keyvault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/subtle"
	"errors"
	"strings"
)

const (
	masterSize = 32
	overhead   = 12 + 16 // Prepending a random nonce and appending the GCM tag.
	maxJournal = 8 << 20
	maxPurpose = 4096

	// No caller-supplied journal purpose can select the identity domain.
	identityAAD = "engram/keyvault/1/identity"
	journalAAD  = "engram/keyvault/1/journal\x00"
)

// Collapse input, authentication, provider and filesystem failures alike.
var unavailable = errors.New("private key vault unavailable")

func aead(master []byte) (cipher.AEAD, error) {
	if len(master) != masterSize || subtle.ConstantTimeCompare(master, make([]byte, masterSize)) == 1 {
		return nil, unavailable
	}
	block, err := aes.NewCipher(master)
	if err != nil {
		return nil, unavailable
	}
	gcm, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, unavailable
	}
	return gcm, nil
}

func validPurpose(purpose string) bool {
	return len(purpose) <= maxPurpose && strings.TrimSpace(purpose) != ""
}

// Seal authenticates the exact nonblank purpose and encrypts up to 8 MiB.
// The host supplies 32 random master bytes and limits total encryptions
// across all purposes and identities under that key to at most 2^32.
func Seal(master []byte, purpose string, data []byte) ([]byte, error) {
	if len(data) > maxJournal || !validPurpose(purpose) {
		return nil, unavailable
	}
	gcm, err := aead(master)
	if err != nil {
		return nil, unavailable
	}
	return gcm.Seal(nil, nil, data, []byte(journalAAD+purpose)), nil
}

// Unseal releases a complete authenticated image. The caller must clear it
// after use and independently check freshness and authority.
func Unseal(master []byte, purpose string, data []byte) ([]byte, error) {
	if len(data) < overhead || len(data) > maxJournal+overhead || !validPurpose(purpose) {
		return nil, unavailable
	}
	gcm, err := aead(master)
	if err != nil {
		return nil, unavailable
	}
	plain, err := gcm.Open(nil, nil, data, []byte(journalAAD+purpose))
	if err != nil {
		return nil, unavailable
	}
	return plain, nil
}
