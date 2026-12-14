//go:build ed25519lab

package wire

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"debug/macho"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

const (
	labRoot     = "/private/tmp"
	maxLabImage = 1 << 20
)

// SodiumLabValidator adapts the separately built tools/ed25519check helper.
// Synthetic macOS experiment only. In addition to draft.2, libsodium 1.0.22
// requires A to belong to the main subgroup. It never checks signature R.
//
// The laboratory controller supplies a canonical absolute path and an
// independently trusted executable SHA-256. Neither comes from the repository,
// PATH or a sidecar. Bind ctx to the audit and use a per-key timeout <= 5 s.
// No check or execution occurs until the returned validator is called.
func SodiumLabValidator(ctx context.Context, helper string, pin [sha256.Size]byte, timeout time.Duration) PointValidator {
	return func(key [ed25519.PublicKeySize]byte) error {
		if ctx == nil || ctx.Err() != nil || timeout <= 0 || timeout > 5*time.Second || pin == [sha256.Size]byte{} {
			return ErrCapability
		}
		call, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		image, err := pinnedLabImage(helper, pin)
		if err != nil || call.Err() != nil {
			return ErrCapability
		}

		// Never exec the source path after checking it. Run the exact hashed
		// bytes from a new, owner-only directory outside the checkout.
		dir, err := os.MkdirTemp(labRoot, "engram-point-*")
		if err != nil {
			return ErrCapability
		}
		defer os.Remove(dir)
		name := filepath.Join(dir, "check")
		f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0500)
		if err != nil {
			return ErrCapability
		}
		defer os.Remove(name)
		n, writeErr := f.Write(image)
		if f.Close() != nil || writeErr != nil || n != len(image) {
			return ErrCapability
		}
		return runLabPoint(call, name, key)
	}
}

// Restrict the source to a private, direct child of the system temporary
// directory. Check each call, including after a previously successful check.
func pinnedLabImage(path string, pin [sha256.Size]byte) ([]byte, error) {
	parent := filepath.Dir(path)
	if filepath.Clean(path) != path || filepath.Dir(parent) != labRoot {
		return nil, ErrCapability
	}
	dir, err := os.Lstat(parent)
	if err != nil || dir.Mode() != os.ModeDir|0700 || !labOwned(dir) {
		return nil, ErrCapability
	}
	src, err := os.Lstat(path)
	if err != nil || src.Mode() != 0500 || !labOwned(src) || src.Size() <= 0 || src.Size() > maxLabImage {
		return nil, ErrCapability
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, ErrCapability
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(src, info) || info.Mode() != src.Mode() {
		return nil, ErrCapability
	}
	image, err := io.ReadAll(io.LimitReader(f, maxLabImage+1))
	if err != nil || int64(len(image)) != src.Size() || sha256.Sum256(image) != pin {
		return nil, ErrCapability
	}

	// Only inspect a pinned image. Exclude interpreters and dynamically
	// resolved libsodium builds from this experiment.
	binary, err := macho.NewFile(bytes.NewReader(image))
	if err != nil || binary.Type != macho.TypeExec {
		return nil, ErrCapability
	}
	libs, err := binary.ImportedLibraries()
	if err != nil || len(libs) != 1 || libs[0] != "/usr/lib/libSystem.B.dylib" {
		return nil, ErrCapability
	}
	return image, nil
}

func labOwned(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}

// labReply holds exactly one ASCII verdict on stdout. Any stderr, trailing
// byte or malformed result breaks the protocol without retaining diagnostics.
type labReply struct {
	stderr bool
	value  byte
}

func (w *labReply) Write(p []byte) (int, error) {
	if w.stderr || w.value != 0 || len(p) != 1 || (p[0] != '0' && p[0] != '1') {
		return 0, ErrCapability
	}
	w.value = p[0]
	return 1, nil
}

func runLabPoint(ctx context.Context, path string, key [ed25519.PublicKeySize]byte) error {
	var reply labReply
	cmd := exec.CommandContext(ctx, path)
	cmd.Dir = "/"
	cmd.Env = []string{}
	cmd.Stdin = bytes.NewReader(key[:])
	cmd.Stdout = &reply
	cmd.Stderr = &labReply{stderr: true}
	cmd.WaitDelay = 100 * time.Millisecond
	if err := cmd.Run(); err != nil || ctx.Err() != nil {
		return ErrCapability
	}
	switch reply.value {
	case '1':
		return nil
	case '0':
		return ErrKey
	default:
		return ErrCapability
	}
}
