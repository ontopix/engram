package keyvault

import (
	"bytes"
	"context"
	"crypto/rand"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
)

// CheckpointImage is only for inclusion in an authenticated checkpoint
// archive. Re-read the exact member and installation used to open state.
func CheckpointImage(ctx context.Context, dir string, master []byte, age *ageprovider.Provider, expected *Keys) ([]byte, error) {
	k, image, err := load(ctx, dir, master, age)
	defer k.Destroy()
	if err != nil || expected == nil || k.Public.Role != "member" || expected.Public.Role != "member" ||
		k.Public.Recipient != expected.Public.Recipient || !bytes.Equal(k.Public.Writer, expected.Public.Writer) ||
		k.StateBinding != expected.StateBinding {
		return nil, unavailable
	}
	return image, nil
}

// RestoreCheckpoint authenticates the archived member, then gives the
// controller a fresh binding to persist BEFORE this identity can be used.
// A crash can leave state without a vault. Never fall back to an unbound
// member. Even two installations of one archive have distinct bindings.
func RestoreCheckpoint(ctx context.Context, dir string, master []byte, age *ageprovider.Provider, image []byte,
	persist func(Public, [32]byte) error) error {
	gcm, err := prepare(ctx, master, age)
	if err != nil || persist == nil {
		return unavailable
	}
	k, err := decode(ctx, gcm, age, image)
	defer k.Destroy()
	if err != nil || k.Public.Role != "member" {
		return unavailable
	}
	var binding [32]byte
	rand.Read(binding[:])
	if binding == ([32]byte{}) {
		return unavailable
	}
	record := make([]byte, recordSize)
	defer clear(record)
	record[0] = boundMember
	copy(record[1:writerAt], k.Identity)
	seed := k.Writer.Seed()
	copy(record[writerAt:adminAt], seed)
	clear(seed)
	copy(record[adminAt:], binding[:])
	sealed := gcm.Seal(nil, nil, record, []byte(identityAAD))
	if ctx.Err() != nil || persist(k.Public, binding) != nil || ctx.Err() != nil {
		return unavailable
	}
	return publish(ctx, dir, sealed)
}
