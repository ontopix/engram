//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package securestate

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func home(t *testing.T) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if os.Chmod(path, 0700) != nil {
		t.Fatal("cannot make private home")
	}
	return path
}

func acquire(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func expect(t *testing.T, s *Store, name string, want []byte) {
	t.Helper()
	got, err := s.Read(name)
	if err != nil || (got == nil) != (want == nil) || !bytes.Equal(got, want) {
		t.Fatalf("unexpected state, read error %v", err)
	}
}

func TestStore(t *testing.T) {
	dir := home(t)
	s := acquire(t, dir)
	if s.Root() != dir {
		t.Fatal("wrong root")
	}
	const name = "state-1.bin"
	expect(t, s, name, nil)
	first, next := []byte{0, 0xff, 1}, []byte("second")
	if err := s.Replace(name, nil, first); err != nil {
		t.Fatal(err)
	}
	expect(t, s, name, first)
	if err := s.Replace(name, nil, next); !errors.Is(err, ErrConflict) {
		t.Fatal("replaced existing state on create")
	}
	if err := s.Replace(name, []byte("stale"), next); !errors.Is(err, ErrConflict) {
		t.Fatal("stale CAS succeeded")
	}
	expect(t, s, name, first)
	if err := s.Replace(name, first, next); err != nil {
		t.Fatal(err)
	}
	expect(t, s, name, next)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	expect(t, acquire(t, dir), name, next)
}
