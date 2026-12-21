//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/keyfile"
	"github.com/ontopix/engram/internal/encrypted/keyvault"
	"github.com/ontopix/engram/internal/encrypted/securestate"
	"github.com/ontopix/engram/internal/pubkeys"
)

func provider(ctx context.Context) (*ageprovider.Provider, error) {
	age, err := ageprovider.Open(ctx, os.Getenv("ENGRAM_AGE_DIR"))
	if err != nil {
		return nil, capAge
	}
	return age, nil
}

func material(k *keyvault.Keys) *keyfile.Material {
	return &keyfile.Material{Identity: append([]byte(nil), k.Identity...), WriterSeed: k.WriterSeed()}
}

// NewKey generates a member key with the native age provider. The caller
// owns the returned material and writes it to a private key file.
func NewKey(ctx context.Context) (*keyfile.Material, pubkeys.Key, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	age, err := provider(ctx)
	if err != nil {
		return nil, pubkeys.Key{}, err
	}
	keys, err := keyvault.NewMember(ctx, age)
	if err != nil {
		return nil, pubkeys.Key{}, ErrCapability
	}
	defer keys.Destroy()
	return material(keys), public(keys.Public), nil
}

// PublicKey derives the public key file of a private key.
func PublicKey(ctx context.Context, m *keyfile.Material) (pubkeys.Key, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	age, err := provider(ctx)
	if err != nil {
		return pubkeys.Key{}, err
	}
	keys, err := credential{key: m}.open(ctx, age)
	if err != nil {
		return pubkeys.Key{}, err
	}
	defer keys.Destroy()
	return public(keys.Public), nil
}

// Imported reports what ImportHome carried over from a 1.0.0-rc.13 home.
type Imported struct {
	Key   pubkeys.Key
	Root  string // the clone whose state moved, empty when the home had none
	State string // the new state directory of that clone
}

// ImportHome opens a home created by 1.0.0-rc.13 with its unlock key and
// returns the member key it holds, for the caller to write to a key file.
// The home's sealed checkpoint, if any, is sealed again under the key's
// derived state key into the state directory of the clone it names. The
// home itself is only read. Outer caches are not carried: they rebuild.
func ImportHome(ctx context.Context, home string, master []byte, stateBase string) (*keyfile.Material, Imported, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if len(master) != 32 {
		return nil, Imported{}, ErrTrust
	}
	old, err := securestate.Open(ctx, home)
	if err != nil {
		return nil, Imported{}, capHome
	}
	defer old.Close()
	age, err := provider(ctx)
	if err != nil {
		return nil, Imported{}, err
	}
	keys, err := keyvault.Open(ctx, filepath.Join(home, "identity"), master, age)
	if err != nil {
		return nil, Imported{}, ErrTrust
	}
	defer keys.Destroy()
	if keys.Public.Role != "member" {
		return nil, Imported{}, ErrTrust
	}
	m := material(keys)
	out := Imported{Key: public(keys.Public)}
	src := session{master: master, store: old, keys: keys}
	if err = src.load(); err != nil {
		m.Destroy()
		return nil, Imported{}, err
	}
	if src.old == nil {
		return m, out, nil
	}
	if src.state.Root == "" {
		m.Destroy()
		return nil, Imported{}, ErrConflict
	}
	dir, err := StateDirectory(stateBase, src.state.Root)
	if err != nil {
		m.Destroy()
		return nil, Imported{}, err
	}
	next, err := securestate.Open(ctx, dir)
	if err != nil {
		m.Destroy()
		return nil, Imported{}, capHome
	}
	defer next.Close()
	if b, err := next.Read(stateName); err != nil || b != nil {
		m.Destroy()
		return nil, Imported{}, ErrConflict
	}
	derived, err := keyfile.StateKey(*m)
	if err != nil {
		m.Destroy()
		return nil, Imported{}, ErrTrust
	}
	defer clear(derived)
	// The imported member has no installation binding: its state is
	// sealed under the plain member purpose from now on.
	unbound := *keys
	unbound.StateBinding = [32]byte{}
	dst := session{master: derived, store: next, keys: &unbound, state: src.state}
	if dst.save() != nil {
		m.Destroy()
		return nil, Imported{}, ErrPending
	}
	out.Root, out.State = src.state.Root, dir
	return m, out, nil
}
