//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package wire

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	maxLabImage  = 1 << 20
	maxLabPoints = 1024 // Room for a bounded walk and repeated writer rosters.
)

// SodiumLabValidator adapts the separately built tools/ed25519check helper.
// libsodium 1.0.22 requires main subgroup membership for each supplied point.
// The caller supplies A and, for the strict intersection, R separately.
//
// Bind one validator to one audit. Supply a physical absolute path and an
// independently trusted executable SHA-256, never PATH or repository inputs.
// No check or execution occurs until the returned validator is called.
func SodiumLabValidator(ctx context.Context, helper string, pin [sha256.Size]byte, timeout time.Duration) PointValidator {
	return NewPointAudit(helper, pin, timeout).Validator(ctx)
}

// PointAudit shares positive point checks within one audit. A new validator
// borrows the current call context, never a previous operation's deadline.
type PointAudit struct {
	helper  string
	pin     [sha256.Size]byte
	timeout time.Duration
	points  labPoints
}

func NewPointAudit(helper string, pin [sha256.Size]byte, timeout time.Duration) *PointAudit {
	return &PointAudit{helper, pin, timeout, labPoints{accepted: make(map[publicKey]bool)}}
}

func (a *PointAudit) Validator(ctx context.Context) PointValidator {
	return func(key publicKey) error { return a.Validate(ctx, []publicKey{key}) }
}

// Validate primes the same bounded cache used by the single-point API.
// No point is recorded until the complete batch has a clean positive reply.
func (a *PointAudit) Validate(ctx context.Context, keys []publicKey) error {
	if ctx == nil || ctx.Err() != nil || a.timeout <= 0 || a.timeout > 5*time.Second || a.pin == [sha256.Size]byte{} || len(keys) == 0 || len(keys) > maxLabPoints {
		return ErrCapability
	}
	call, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	image, err := pinnedLabImage(a.helper, a.pin)
	if err != nil || call.Err() != nil {
		return ErrCapability
	}
	if len(keys) == 1 {
		return a.points.check(keys[0], func() error {
			return runLabImage(call, filepath.Dir(a.helper), image, keys)
		})
	}
	seen := make(map[publicKey]bool)
	missing := make([]publicKey, 0, len(keys))
	a.points.mu.Lock()
	for _, key := range keys {
		if !seen[key] && !a.points.accepted[key] {
			seen[key] = true
			missing = append(missing, key)
		}
	}
	a.points.mu.Unlock()
	if len(missing) > 0 {
		if err := runLabImage(call, filepath.Dir(a.helper), image, missing); err != nil {
			return err
		}
		if call.Err() != nil {
			return ErrCapability
		}
		a.points.mu.Lock()
		for _, key := range missing {
			if len(a.points.accepted) < maxLabPoints {
				a.points.accepted[key] = true
			}
		}
		a.points.mu.Unlock()
	}
	return nil
}

// Cache only successful point checks. Neither signatures nor authority are
// cached. Concurrent misses may run independently, without blocking a caller
// behind a different point's process or sharing a deadline.
type labPoints struct {
	mu       sync.Mutex
	accepted map[publicKey]bool
}

func (p *labPoints) check(key publicKey, run func() error) error {
	p.mu.Lock()
	known := p.accepted[key]
	p.mu.Unlock()
	if known {
		return nil
	}
	if err := run(); err != nil {
		return err
	}
	p.mu.Lock()
	if len(p.accepted) < maxLabPoints {
		p.accepted[key] = true
	}
	p.mu.Unlock()
	return nil
}

// Never reopen the source path for execution. The managed directory also
// provides private scratch space, independent of TMPDIR and the checkout.
func runLabImage(ctx context.Context, parent string, image []byte, keys []publicKey) error {
	dir, err := os.MkdirTemp(parent, ".engram-point-*")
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
	if len(keys) == 1 {
		return runLabPoint(ctx, name, keys[0])
	}
	input := binary.BigEndian.AppendUint16(nil, uint16(len(keys)))
	for _, key := range keys {
		input = append(input, key[:]...)
	}
	err = runLab(ctx, name, input, "--batch")
	if err != errSingleOnly {
		return err
	}
	// Older pinned helpers reject the option. Check every point against
	// the same private image under the original batch deadline.
	for _, key := range keys {
		if err = runLabPoint(ctx, name, key); err != nil {
			return err
		}
	}
	return nil
}

// Walk from the filesystem root. Reject symlinks, untrusted writable
// ancestors, worktree gitfiles and markers of bare or linked Git storage.
func labDirectory(dir string) bool {
	if !filepath.IsAbs(dir) || dir == "/" || filepath.Clean(dir) != dir {
		return false
	}
	uid := uint32(os.Geteuid())
	path := "/"
	for _, part := range strings.Split(dir, "/") {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || strings.EqualFold(part, ".git") {
			return false
		}
		stat := info.Sys().(*syscall.Stat_t)
		if stat.Uid != 0 && stat.Uid != uid || info.Mode().Perm()&0022 != 0 && info.Mode()&os.ModeSticky == 0 {
			return false
		}
		if path == dir && (stat.Uid != uid || info.Mode() != os.ModeDir|0700) {
			return false
		}
		for _, name := range []string{".git", "HEAD", "objects", "refs"} {
			if _, err := os.Lstat(filepath.Join(path, name)); !os.IsNotExist(err) {
				return false
			}
		}
	}
	return true
}

func labExecutable(info os.FileInfo) bool {
	stat := info.Sys().(*syscall.Stat_t)
	return stat.Uid == uint32(os.Geteuid()) && stat.Nlink == 1 && info.Mode() == 0500 &&
		info.Size() > 0 && info.Size() <= maxLabImage
}

func pinnedLabImage(path string, pin [sha256.Size]byte) ([]byte, error) {
	if filepath.Clean(path) != path || !labDirectory(filepath.Dir(path)) {
		return nil, ErrCapability
	}
	src, err := os.Lstat(path)
	if err != nil || !labExecutable(src) {
		return nil, ErrCapability
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, ErrCapability
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(src, info) || !labExecutable(info) || info.Size() != src.Size() {
		return nil, ErrCapability
	}
	image := make([]byte, src.Size()+1)
	n, err := io.ReadFull(f, image)
	if err != io.ErrUnexpectedEOF || int64(n) != src.Size() || sha256.Sum256(image[:n]) != pin {
		return nil, ErrCapability
	}
	// Parse only independently pinned bytes.
	if !nativeLabImage(image[:n]) {
		return nil, ErrCapability
	}
	return image[:n], nil
}

// labReply holds exactly one ASCII verdict on stdout. Any stderr, trailing
// byte or malformed result breaks the protocol without retaining diagnostics.
type labReply struct {
	stderr  bool
	value   byte
	invalid bool
}

func (w *labReply) Write(p []byte) (int, error) {
	if w.stderr || w.value != 0 || len(p) != 1 || (p[0] != '0' && p[0] != '1') {
		w.invalid = true
		return 0, ErrCapability
	}
	w.value = p[0]
	return 1, nil
}

func runLabPoint(ctx context.Context, path string, key [ed25519.PublicKeySize]byte) error {
	return runLab(ctx, path, key[:])
}

var errSingleOnly = errors.New("batch protocol unsupported")

func runLab(ctx context.Context, path string, input []byte, args ...string) error {
	var reply, diagnostic labReply
	diagnostic.stderr = true
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = "/"
	cmd.Env = []string{}
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stdout = &reply
	cmd.Stderr = &diagnostic
	cmd.WaitDelay = 100 * time.Millisecond
	err := cmd.Run()
	if ctx.Err() != nil || diagnostic.invalid || reply.invalid {
		return ErrCapability
	}
	if err != nil {
		var status *exec.ExitError
		if len(args) > 0 && reply.value == 0 && errors.As(err, &status) && status.ExitCode() == 2 {
			return errSingleOnly
		}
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
