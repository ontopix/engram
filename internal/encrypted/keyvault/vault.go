package keyvault

import (
	"bytes"
	"context"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"fmt"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
)

// Public contains only the capabilities present for this role. Compare these
// values with independent pins before relying on an opened or restored vault.
type Public struct {
	Role, Recipient       string
	Writer, Administrator ed25519.PublicKey
}

// Keys belongs to the caller of Open. Never log or serialize private fields.
type Keys struct {
	Public                Public
	Identity              []byte             `json:"-" yaml:"-"`
	Writer, Administrator ed25519.PrivateKey `json:"-" yaml:"-"`
}

func (Keys) Format(f fmt.State, _ rune) { fmt.Fprint(f, "[private keys]") }

// Destroy clears the owned secret buffers on a best-effort basis. Safe to
// repeat. Callers must also clear their own copies and the borrowed master.
func (k *Keys) Destroy() {
	if k != nil {
		clear(k.Identity)
		clear(k.Writer)
		clear(k.Administrator)
		*k = Keys{}
	}
}

// One fixed-size encrypted record for all roles. The canonical hybrid age
// identity has no trailing newline. Absent signing seeds are zero padding.
const (
	memberRole   = 1
	ownerRole    = 2
	recoveryRole = 3

	identitySize = 77
	writerAt     = 1 + identitySize
	adminAt      = writerAt + ed25519.SeedSize
	recordSize   = adminAt + ed25519.SeedSize
	imageSize    = recordSize + overhead
)

func material(record []byte, recipient string) (*Keys, error) {
	writer, admin := record[writerAt:adminAt], record[adminAt:]
	zero := make([]byte, ed25519.SeedSize)
	hasWriter := subtle.ConstantTimeCompare(writer, zero) == 0
	hasAdmin := subtle.ConstantTimeCompare(admin, zero) == 0
	var role string
	switch {
	case record[0] == memberRole && hasWriter && !hasAdmin:
		role = "member"
	case record[0] == ownerRole && hasWriter && hasAdmin:
		role = "owner"
	case record[0] == recoveryRole && !hasWriter && !hasAdmin:
		role = "recovery"
	default:
		return nil, unavailable
	}
	k := &Keys{Public: Public{Role: role, Recipient: recipient}, Identity: bytes.Clone(record[1:writerAt])}
	if hasWriter {
		k.Writer = ed25519.NewKeyFromSeed(writer)
		k.Public.Writer = k.Writer.Public().(ed25519.PublicKey)
	}
	if hasAdmin {
		k.Administrator = ed25519.NewKeyFromSeed(admin)
		k.Public.Administrator = k.Administrator.Public().(ed25519.PublicKey)
		if k.Public.Administrator.Equal(k.Public.Writer) {
			k.Destroy()
			return nil, unavailable
		}
	}
	return k, nil
}

func prepare(ctx context.Context, master []byte, age *ageprovider.Provider) (cipher.AEAD, error) {
	if ctx == nil || ctx.Err() != nil || age == nil {
		return nil, unavailable
	}
	return aead(master)
}

// Create generates independent keys for member, owner or recovery. It accepts
// an empty private directory or a new direct child of a private directory.
func Create(ctx context.Context, dir string, master []byte, age *ageprovider.Provider, role string) (Public, error) {
	gcm, err := prepare(ctx, master, age)
	if err != nil {
		return Public{}, unavailable
	}
	record := make([]byte, recordSize)
	defer clear(record)
	switch role {
	case "member":
		record[0] = memberRole
		rand.Read(record[writerAt:adminAt])
	case "owner":
		record[0] = ownerRole
		rand.Read(record[writerAt:])
	case "recovery":
		record[0] = recoveryRole
	default:
		return Public{}, unavailable
	}
	identity, recipient, err := age.Generate(ctx)
	defer clear(identity)
	if err != nil || len(identity) != identitySize || ctx.Err() != nil {
		return Public{}, unavailable
	}
	copy(record[1:writerAt], identity)
	k, err := material(record, recipient)
	if err != nil {
		return Public{}, unavailable
	}
	defer k.Destroy()
	image := gcm.Seal(nil, nil, record, []byte(identityAAD))
	if publish(ctx, dir, image) != nil {
		return Public{}, unavailable
	}
	return k.Public, nil
}

func decode(ctx context.Context, gcm cipher.AEAD, age *ageprovider.Provider, image []byte) (*Keys, error) {
	if len(image) != imageSize || ctx.Err() != nil {
		return nil, unavailable
	}
	record, err := gcm.Open(nil, nil, image, []byte(identityAAD))
	if err != nil {
		return nil, unavailable
	}
	defer clear(record)
	recipient, err := age.Recipient(ctx, record[1:writerAt])
	if err != nil || ctx.Err() != nil {
		return nil, unavailable
	}
	return material(record, recipient)
}

func load(ctx context.Context, dir string, master []byte, age *ageprovider.Provider) (*Keys, []byte, error) {
	gcm, err := prepare(ctx, master, age)
	if err != nil {
		return nil, nil, unavailable
	}
	image, err := readImage(ctx, dir)
	if err != nil {
		return nil, nil, unavailable
	}
	k, err := decode(ctx, gcm, age, image)
	if err != nil {
		return nil, nil, unavailable
	}
	return k, image, nil
}

// Open authenticates the vault and derives all public keys from its secrets.
// Call Destroy on the returned keys as soon as the operation is complete.
func Open(ctx context.Context, dir string, master []byte, age *ageprovider.Provider) (*Keys, error) {
	k, _, err := load(ctx, dir, master, age)
	return k, err
}

// Backup returns the original authenticated ciphertext for private export.
func Backup(ctx context.Context, dir string, master []byte, age *ageprovider.Provider) ([]byte, error) {
	k, image, err := load(ctx, dir, master, age)
	k.Destroy()
	return image, err
}

// Restore validates the entire backup before installing the same ciphertext
// under Create's directory rules. The original master is required.
func Restore(ctx context.Context, dir string, master []byte, age *ageprovider.Provider, backup []byte) (Public, error) {
	gcm, err := prepare(ctx, master, age)
	if err != nil || len(backup) != imageSize {
		return Public{}, unavailable
	}
	image := bytes.Clone(backup)
	k, err := decode(ctx, gcm, age, image)
	if err != nil {
		return Public{}, unavailable
	}
	defer k.Destroy()
	if publish(ctx, dir, image) != nil {
		return Public{}, unavailable
	}
	return k.Public, nil
}
