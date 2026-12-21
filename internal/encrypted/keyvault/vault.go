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
	Public Public
	// StateBinding is nonzero only for a member restored with its authenticated
	// transport checkpoint. Opening the identity alone grants no operation.
	StateBinding          [32]byte           `json:"-" yaml:"-"`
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
// identity has no trailing newline. The final field holds an owner seed,
// a bound member's journal binding or zero padding, as marked by byte 0.
const (
	memberRole   = 1
	boundMember  = 0x80 | memberRole // member with an installation-specific state binding
	ownerRole    = 2
	recoveryRole = 3

	identitySize = 77
	writerAt     = 1 + identitySize
	adminAt      = writerAt + ed25519.SeedSize
	recordSize   = adminAt + ed25519.SeedSize
	imageSize    = recordSize + overhead
)

func material(record []byte, recipient string) (*Keys, error) {
	writer, last := record[writerAt:adminAt], record[adminAt:]
	zero := make([]byte, ed25519.SeedSize)
	hasWriter := subtle.ConstantTimeCompare(writer, zero) == 0
	hasLast := subtle.ConstantTimeCompare(last, zero) == 0
	var role string
	switch {
	case record[0] == memberRole && hasWriter && !hasLast:
		role = "member"
	case record[0] == boundMember && hasWriter && hasLast:
		role = "member"
	case record[0] == ownerRole && hasWriter && hasLast:
		role = "owner"
	case record[0] == recoveryRole && !hasWriter && !hasLast:
		role = "recovery"
	default:
		return nil, unavailable
	}
	k := &Keys{Public: Public{Role: role, Recipient: recipient}, Identity: bytes.Clone(record[1:writerAt])}
	if record[0] == boundMember {
		copy(k.StateBinding[:], last)
	}
	if hasWriter {
		k.Writer = ed25519.NewKeyFromSeed(writer)
		k.Public.Writer = k.Writer.Public().(ed25519.PublicKey)
	}
	if role == "owner" {
		k.Administrator = ed25519.NewKeyFromSeed(last)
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
	defer k.Destroy()
	if err != nil || k.StateBinding != ([32]byte{}) {
		return nil, unavailable
	}
	return image, nil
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
	if k.StateBinding != ([32]byte{}) || publish(ctx, dir, image) != nil {
		return Public{}, unavailable
	}
	return k.Public, nil
}

// Member builds the keys of a member identity from its two private
// components, as held by a private key file. The recipient is derived by
// native age, exactly as Open derives it from a sealed vault record.
func Member(ctx context.Context, age *ageprovider.Provider, identity, writerSeed []byte) (*Keys, error) {
	if ctx == nil || ctx.Err() != nil || age == nil || len(identity) != identitySize || len(writerSeed) != ed25519.SeedSize {
		return nil, unavailable
	}
	zero := make([]byte, ed25519.SeedSize)
	if subtle.ConstantTimeCompare(writerSeed, zero) == 1 {
		return nil, unavailable
	}
	record := make([]byte, recordSize)
	defer clear(record)
	record[0] = memberRole
	copy(record[1:writerAt], identity)
	copy(record[writerAt:adminAt], writerSeed)
	recipient, err := age.Recipient(ctx, record[1:writerAt])
	if err != nil || ctx.Err() != nil {
		return nil, unavailable
	}
	return material(record, recipient)
}

// WriterSeed returns a copy of the member's Ed25519 signing seed for
// serialization into a private key file. The caller clears it.
func (k *Keys) WriterSeed() []byte {
	if k == nil || len(k.Writer) != ed25519.PrivateKeySize {
		return nil
	}
	return bytes.Clone(k.Writer.Seed())
}

// NewMember generates the independent keys of a new member without sealing
// them anywhere. The caller serializes them into a private key file.
func NewMember(ctx context.Context, age *ageprovider.Provider) (*Keys, error) {
	if ctx == nil || ctx.Err() != nil || age == nil {
		return nil, unavailable
	}
	record := make([]byte, recordSize)
	defer clear(record)
	record[0] = memberRole
	rand.Read(record[writerAt:adminAt])
	identity, recipient, err := age.Generate(ctx)
	defer clear(identity)
	if err != nil || len(identity) != identitySize || ctx.Err() != nil {
		return nil, unavailable
	}
	copy(record[1:writerAt], identity)
	return material(record, recipient)
}
