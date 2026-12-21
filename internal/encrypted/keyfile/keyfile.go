// Package keyfile reads and writes the private key file of an engram
// encrypted identity: the hybrid age identity and the Ed25519 signing seed,
// either in plaintext or sealed with a password. The file replaces the rc.13
// encrypted home and its separate 32-byte unlock key.
package keyfile

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	plainHeader  = "engram-privkey-v1"
	sealedHeader = "engram-privkey-v1-sealed"
	kdfName      = "pbkdf2-sha256"

	identitySize = 77
	identityHead = "AGE-SECRET-KEY-PQ-1"

	// DefaultIterations follows the current OWASP guidance for PBKDF2-SHA256.
	DefaultIterations = 600_000
	minIterations     = 100_000
	maxIterations     = 10_000_000
	saltSize          = 16
	nonceSize         = 12

	// MinPasswordLength applies to new passwords only. Existing files open
	// with whatever password sealed them.
	MinPasswordLength = 12

	maxFileSize = 4096
)

var (
	// ErrFormat means the bytes are not a valid private key file.
	ErrFormat = errors.New("private key file is malformed")
	// ErrPassword means the password did not open a sealed key file.
	ErrPassword = errors.New("private key password is incorrect")
	// ErrNeedPassword means the file is sealed and no password was supplied.
	ErrNeedPassword = errors.New("private key file is sealed and needs a password")
	// ErrWeakPassword means a new password is shorter than MinPasswordLength.
	ErrWeakPassword = fmt.Errorf("a new private key password needs at least %d characters", MinPasswordLength)
)

// Material holds the two private components. Callers clear it with Destroy.
type Material struct {
	Identity   []byte // canonical hybrid age identity, no line ending
	WriterSeed []byte // Ed25519 seed
}

func (m *Material) Destroy() {
	if m != nil {
		clear(m.Identity)
		clear(m.WriterSeed)
		*m = Material{}
	}
}

func (Material) Format(f fmt.State, _ rune) { fmt.Fprint(f, "[private key]") }

func validIdentity(id []byte) bool {
	if len(id) != identitySize || !bytes.HasPrefix(id, []byte(identityHead)) {
		return false
	}
	for _, c := range id[len(identityHead):] {
		if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

func (m Material) valid() bool {
	return validIdentity(m.Identity) && len(m.WriterSeed) == ed25519.SeedSize &&
		!bytes.Equal(m.WriterSeed, make([]byte, ed25519.SeedSize))
}

// Sealed reports whether data is in the password-protected form.
func Sealed(data []byte) bool { return bytes.HasPrefix(data, []byte(sealedHeader+"\n")) }

func encodePlain(m Material) []byte {
	var b bytes.Buffer
	b.WriteString(plainHeader)
	b.WriteByte(' ')
	b.Write(m.Identity)
	b.WriteByte(' ')
	b.WriteString(hex.EncodeToString(m.WriterSeed))
	b.WriteByte('\n')
	return b.Bytes()
}

func decodePlain(data []byte) (Material, error) {
	if len(data) == 0 || data[len(data)-1] != '\n' || bytes.Count(data, []byte{'\n'}) != 1 {
		return Material{}, ErrFormat
	}
	fields := strings.Split(string(data[:len(data)-1]), " ")
	if len(fields) != 3 || fields[0] != plainHeader || len(fields[2]) != 2*ed25519.SeedSize ||
		strings.ToLower(fields[2]) != fields[2] {
		return Material{}, ErrFormat
	}
	seed, err := hex.DecodeString(fields[2])
	if err != nil {
		return Material{}, ErrFormat
	}
	m := Material{Identity: []byte(fields[1]), WriterSeed: seed}
	if !m.valid() {
		m.Destroy()
		return Material{}, ErrFormat
	}
	return m, nil
}

func deriveKey(password, salt []byte, iterations int) ([]byte, error) {
	return pbkdf2.Key(sha256.New, string(password), salt, iterations, 32)
}

func gcm(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Encode serializes m. A nil password produces the plaintext form; any other
// password produces the sealed form and must satisfy MinPasswordLength.
func Encode(m Material, password []byte) ([]byte, error) {
	return encode(m, password, DefaultIterations)
}

func encode(m Material, password []byte, iterations int) ([]byte, error) {
	if !m.valid() {
		return nil, ErrFormat
	}
	plain := encodePlain(m)
	if password == nil {
		return plain, nil
	}
	defer clear(plain)
	if len([]rune(string(password))) < MinPasswordLength {
		return nil, ErrWeakPassword
	}
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	key, err := deriveKey(password, salt, iterations)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	aead, err := gcm(key)
	if err != nil {
		return nil, err
	}
	header := sealedHeader + "\n" + kdfName + " " + strconv.Itoa(iterations) + " " + base64.StdEncoding.EncodeToString(salt) + "\n"
	nonce := make([]byte, nonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	sealed := aead.Seal(nonce, nonce, plain, []byte(header))
	return []byte(header + base64.StdEncoding.EncodeToString(sealed) + "\n"), nil
}

// Decode parses either form. A sealed file needs a non-nil password.
func Decode(data, password []byte) (Material, error) {
	if len(data) > maxFileSize {
		return Material{}, ErrFormat
	}
	if !Sealed(data) {
		return decodePlain(data)
	}
	if password == nil {
		return Material{}, ErrNeedPassword
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) != 4 || lines[3] != "" {
		return Material{}, ErrFormat
	}
	kdf := strings.Split(lines[1], " ")
	if len(kdf) != 3 || kdf[0] != kdfName {
		return Material{}, ErrFormat
	}
	iterations, err := strconv.Atoi(kdf[1])
	if err != nil || strconv.Itoa(iterations) != kdf[1] || iterations < minIterations || iterations > maxIterations {
		return Material{}, ErrFormat
	}
	salt, err := base64.StdEncoding.Strict().DecodeString(kdf[2])
	if err != nil || len(salt) != saltSize || base64.StdEncoding.EncodeToString(salt) != kdf[2] {
		return Material{}, ErrFormat
	}
	sealed, err := base64.StdEncoding.Strict().DecodeString(lines[2])
	if err != nil || len(sealed) < nonceSize+16 || base64.StdEncoding.EncodeToString(sealed) != lines[2] {
		return Material{}, ErrFormat
	}
	key, err := deriveKey(password, salt, iterations)
	if err != nil {
		return Material{}, ErrFormat
	}
	defer clear(key)
	aead, err := gcm(key)
	if err != nil {
		return Material{}, ErrFormat
	}
	header := lines[0] + "\n" + lines[1] + "\n"
	plain, err := aead.Open(nil, sealed[:nonceSize], sealed[nonceSize:], []byte(header))
	if err != nil {
		return Material{}, ErrPassword
	}
	defer clear(plain)
	return decodePlain(plain)
}

// StateKey derives the 32-byte key that seals engram's local encrypted state
// for this identity. It replaces the rc.13 unlock key, so local state needs
// nothing beyond the private key file.
func StateKey(m Material) ([]byte, error) {
	if !m.valid() {
		return nil, ErrFormat
	}
	ikm := make([]byte, 0, len(m.WriterSeed)+len(m.Identity))
	ikm = append(append(ikm, m.WriterSeed...), m.Identity...)
	defer clear(ikm)
	return hkdf.Key(sha256.New, ikm, nil, "engram-scoped/v1/local-state", 32)
}
