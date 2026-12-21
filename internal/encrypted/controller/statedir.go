package controller

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// StateDirectory returns the private local state directory of the clone at
// root, creating it (mode 0700) under base, the user state directory. The
// name is the SHA-256 of the clone's physical absolute path. The root itself
// need not exist yet, as for a clone destination, but its parent must.
// Nothing in the directory is key material: it is sealed under a key derived
// from the private key, and losing it costs a fresh clone at most.
func StateDirectory(base, root string) (string, error) {
	if base == "" || root == "" {
		return "", ErrConflict
	}
	abs, err := physical(root)
	if err != nil {
		return "", ErrConflict
	}
	if err = os.MkdirAll(base, 0o700); err != nil {
		return "", capHome
	}
	if base, err = filepath.EvalSymlinks(base); err != nil {
		return "", capHome
	}
	encrypted := filepath.Join(base, "encrypted")
	sum := sha256.Sum256([]byte(abs))
	dir := filepath.Join(encrypted, hex.EncodeToString(sum[:]))
	for _, d := range []string{encrypted, dir} {
		if err = os.Mkdir(d, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", capHome
		}
		// An existing directory keeps its mode: the store refuses one that
		// is not private rather than this function widening or narrowing it.
	}
	return dir, nil
}

// physical resolves root to an absolute path without symbolic links. A
// missing final component is resolved through its parent.
func physical(root string) (string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if p, err := filepath.EvalSymlinks(abs); err == nil {
		return p, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(abs)), nil
}

// RemoveState deletes the local state directory of a clone that no longer
// exists, such as a destination whose clone failed before installation.
func RemoveState(dir string) error {
	if dir == "" || filepath.Base(filepath.Dir(dir)) != "encrypted" {
		return ErrConflict
	}
	return os.RemoveAll(dir)
}
