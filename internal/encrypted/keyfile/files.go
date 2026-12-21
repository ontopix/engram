//go:build darwin || linux

package keyfile

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

func resolve(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// Read returns the bytes of the key file at path after the safety checks.
func Read(path string) ([]byte, error) {
	real, err := resolve(path)
	if err != nil {
		return nil, err
	}
	if InsideRepository(filepath.Dir(real)) {
		return nil, ErrInsideRepository
	}
	f, err := os.OpenFile(real, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !safe(info) {
		return nil, ErrUnsafeFile
	}
	data, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFileSize {
		return nil, ErrFormat
	}
	return data, nil
}

func safe(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Mode().Perm()&0o400 == 0 {
		return false
	}
	return st.Uid == uint32(os.Geteuid()) && st.Nlink == 1
}

// Write creates path exclusively with mode 0600. With replace, an existing
// file at path is atomically replaced and must itself pass the checks.
func Write(path string, data []byte, replace bool) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	dir := filepath.Dir(abs)
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if InsideRepository(realDir) {
		return ErrInsideRepository
	}
	target := filepath.Join(realDir, filepath.Base(abs))
	if replace {
		info, err := os.Lstat(target)
		if err != nil {
			return err
		}
		if !safe(info) {
			return ErrUnsafeFile
		}
	} else if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			return os.ErrExist
		}
		return err
	}
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return err
	}
	stage := filepath.Join(realDir, "."+filepath.Base(abs)+".engram-"+hex.EncodeToString(suffix))
	f, err := os.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			os.Remove(stage)
		}
	}()
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if replace {
		err = os.Rename(stage, target)
	} else {
		// Exclusive publication: a hard link fails if the target appeared.
		if err = os.Link(stage, target); err == nil {
			err = os.Remove(stage)
		}
	}
	if err != nil {
		return err
	}
	ok = true
	if d, err := os.Open(realDir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}
