//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package githubgit

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ontopix/engram/internal/encrypted/outergit"
)

// OpenOperation owns one command's SSH control socket or HTTPS pool.
// The caller must defer close even on cancellation.
func OpenOperation(ctx context.Context, url string, b outergit.Binding, create bool) (outergit.Transport, func(), error) {
	if strings.HasPrefix(url, httpsPrefix) {
		t, err := open(ctx, url, b, create, "")
		if err != nil {
			return nil, nil, err
		}
		t.web.pool.DisableKeepAlives = false
		return t, t.web.close, nil
	}
	m, err := newControl()
	if err != nil {
		return nil, nil, err
	}
	t, err := open(ctx, url, b, create, m.path)
	if err != nil {
		m.close()
		return nil, nil, err
	}
	t.begin = m.begin
	return t, m.close, nil
}

type control struct {
	mu           sync.Mutex
	dir, path    string
	root, socket os.FileInfo
	closed       bool
}

func newControl() (*control, error) {
	dir, err := os.MkdirTemp(tempRoot(), "engram-ssh-")
	if err != nil {
		return nil, outergit.ErrUnavailable
	}
	root, err := os.Lstat(dir)
	if err != nil || !root.IsDir() || root.Mode().Perm() != 0700 || !owned(root) {
		_ = os.Remove(dir)
		return nil, outergit.ErrUnavailable
	}
	return &control{dir: dir, path: filepath.Join(dir, "master"), root: root}, nil
}

func owned(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}

// An idle master can expire between exchanges. Only a command that
// started with a vacant socket path may establish a new identity there.
func (m *control) inspect(created bool) error {
	d, err := os.Lstat(m.dir)
	if err != nil || !os.SameFile(d, m.root) || !d.IsDir() || d.Mode().Perm() != 0700 || !owned(d) {
		return outergit.ErrChanged
	}
	s, err := os.Lstat(m.path)
	if os.IsNotExist(err) {
		m.socket = nil
		return nil
	}
	if err != nil || s.Mode().Type() != os.ModeSocket || !owned(s) ||
		m.socket == nil && !created || m.socket != nil && !os.SameFile(s, m.socket) {
		return outergit.ErrChanged
	}
	m.socket = s
	return nil
}

func (m *control) begin() (func() error, error) {
	if !m.mu.TryLock() {
		return nil, outergit.ErrBlocked
	}
	if m.closed || m.inspect(false) != nil {
		m.mu.Unlock()
		return nil, outergit.ErrChanged
	}
	return func() error {
		defer m.mu.Unlock()
		return m.inspect(true)
	}, nil
}

func (m *control) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	if m.inspect(false) != nil {
		return
	}
	if m.socket != nil {
		// Local control request only. Bound cleanup separately from the
		// operation lifetime. OpenSSH's idle timer also covers a crashed CLI.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "/usr/bin/ssh", "-F", "/dev/null", "-S", m.path, "-O", "exit", "git@github.com")
		cmd.Dir, cmd.Env = "/", []string{"LC_ALL=C"}
		_ = cmd.Run()
		if m.inspect(false) != nil {
			return
		}
		if m.socket != nil {
			_ = os.Remove(m.path)
		}
	}
	_ = os.Remove(m.dir)
}
