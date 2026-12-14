package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/ontopix/engram/internal/advisorylock"
	"github.com/ontopix/engram/internal/fsatomic"
	"github.com/ontopix/engram/internal/hooks"
)

const stateFile = "controller.json"

func realDir(name string) (string, error) {
	if name == "" {
		return "", errors.New("directory is required")
	}
	info, err := os.Lstat(name)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("expected an existing real directory")
	}
	id, err := hooks.ResolveStoreIdentity(name)
	return id.Path, err
}

// Compare directory objects too, including on case-insensitive filesystems.
func overlap(a, b string) bool { return contains(a, b) || contains(b, a) }

func contains(root, child string) bool {
	dir, err := os.Stat(root)
	if err != nil {
		return true
	}
	for {
		current, err := os.Stat(child)
		if err != nil || os.SameFile(dir, current) {
			return true
		}
		if filepath.Dir(child) == child {
			return false
		}
		child = filepath.Dir(child)
	}
}

func privateHost(name string) (string, error) {
	host, err := realDir(name)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(host)
	if err != nil || info.Mode().Perm()&0077 != 0 {
		return "", errors.New("use a private controller directory (0700)")
	}
	for dir := host; ; dir = filepath.Dir(dir) {
		for _, marker := range []string{".git", ".engram/root.yaml"} {
			if _, err := os.Lstat(filepath.Join(dir, marker)); !errors.Is(err, fs.ErrNotExist) {
				return "", errors.New("host state must stay outside stores and repositories")
			}
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return host, nil
}

func lockHost(ctx context.Context, host string, first bool) (*advisorylock.Lock, error) {
	name := filepath.Join(host, "controller.lock")
	if first {
		entries, err := os.ReadDir(host)
		if err != nil {
			return nil, err
		}
		if len(entries) != 0 {
			return nil, errors.New("initialization requires a known-new empty directory, reconcile any existing state")
		}
		f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		if err = f.Close(); err != nil {
			return nil, err
		}
	}
	if info, err := os.Lstat(name); err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("missing or unsafe controller lock, reconcile first")
	}
	return advisorylock.Acquire(ctx, name, "routine-controller", 10*time.Second)
}

// A canonical encoding plus a checksum catches truncated, structurally
// incompatible and silently edited data. Authority relies on host isolation.
type sealed struct {
	Version int             `json:"version"`
	SHA256  string          `json:"sha256"`
	Data    json.RawMessage `json:"data"`
}

func encode(value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(sealed{1, digest(data), data})
	return append(b, '\n'), err
}

func loadFile(name string, value any) error {
	info, err := os.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return errors.New("unsafe controller file")
	}
	b, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	var s sealed
	if json.Unmarshal(b, &s) != nil || json.Unmarshal(s.Data, value) != nil {
		return errors.New("unreadable controller data, reconcile first")
	}
	canonical, err := encode(value)
	if err != nil || !bytes.Equal(b, canonical) {
		return errors.New("corrupt or incompatible controller data, reconcile first")
	}
	return nil
}

// The file and its containing directory must reach stable storage before
// authorizing another effect. On ambiguous failure, inspect before retrying.
func saveFile(name string, value any, exclusive bool) error {
	data, err := encode(value)
	if err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(name))
	if err != nil {
		return err
	}
	defer dir.Close()
	file, err := os.CreateTemp(dir.Name(), ".pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if exclusive {
		renamed, err := fsatomic.RenameNoReplace(file.Name(), name)
		if err != nil {
			return err
		}
		if !renamed {
			return fs.ErrExist
		}
	} else if err := os.Rename(file.Name(), name); err != nil {
		return err
	}
	return dir.Sync()
}

func receiptPath(host, key string) string {
	return filepath.Join(host, "delivery-"+key+".json")
}

// This separate, create-only object is the entire simulated destination.
// A lookup never creates an object, including after an ambiguous send.
type delivery struct {
	Key     string `json:"key"`
	Payload string `json:"payload_sha256"`
}

func (op *operation) receipt() delivery {
	return delivery{op.Key, fingerprint(op.Intent)}
}

func (op *operation) confirm(host string) error {
	var found delivery
	if err := loadFile(receiptPath(host, op.Key), &found); err != nil {
		return fmt.Errorf("delivery unconfirmed, reconcile without resending: %w", err)
	}
	if found != op.receipt() {
		return errors.New("conflicting destination receipt, reconcile without resending")
	}
	return nil
}
