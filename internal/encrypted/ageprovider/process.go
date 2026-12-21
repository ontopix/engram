package ageprovider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

const (
	version        = "v1.4.0"
	timeout        = 30 * time.Second
	maxDiagnostics = 4096
)

var slots = make(chan struct{}, 2)

// Provider uses a trusted controller-owned directory, never PATH or a
// repository setting. The zero value has no capabilities.
type Provider struct {
	dir string
}

// Open checks both executables without granting access to any identity.
func Open(ctx context.Context, dir string) (*Provider, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, ErrCapability
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	p := &Provider{dir: dir}
	for _, tool := range []binary{age, keygen} {
		out, err := p.run(ctx, tool, []string{"--version"}, nil, nil, 32, ErrCapability)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(out, []byte(version+"\n")) {
			return nil, ErrCapability
		}
	}
	return p, nil
}

// Keep the checked descriptor open through execution. No fallback to a
// different version, search path, platform, or user-selected digest.
func (tool binary) verified(path string) *os.File {
	before, err := os.Lstat(path)
	if err != nil || !managedExecutable(before) || before.Size() != tool.size || tool.size <= 0 {
		return nil
	}
	f, err := openExecutable(path)
	if err != nil {
		return nil
	}
	info, err := f.Stat()
	if err != nil || !os.SameFile(info, before) || !managedExecutable(info) || info.Size() != tool.size {
		f.Close()
		return nil
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, tool.size+1))
	if err != nil || n != tool.size || hex.EncodeToString(h.Sum(nil)) != tool.digest {
		f.Close()
		return nil
	}
	return f
}

func (p *Provider) run(ctx context.Context, tool binary, args []string, input io.Reader, keys []byte, limit int, rejection Error) ([]byte, error) {
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-ctx.Done():
		return nil, ErrCanceled
	}
	if ctx.Err() != nil {
		return nil, ErrCanceled
	}
	if p == nil || !safeHost(p.dir) {
		return nil, ErrCapability
	}
	path := filepath.Join(p.dir, tool.name)
	image := tool.verified(path)
	if image == nil {
		return nil, ErrCapability
	}
	defer image.Close()
	cmd := command(ctx, path, args...)
	bindExecutable(cmd, image, keys != nil)
	cmd.Stdin = input
	return invoke(ctx, cmd, keys, limit, rejection)
}

func command(ctx context.Context, path string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = "/"
	cmd.Env = []string{"GOTRACEBACK=none", "GOMAXPROCS=2", "GOMEMLIMIT=64MiB"}
	cmd.WaitDelay = time.Second
	isolate(cmd)
	return cmd
}

// invoke keeps stdout private even when age streams multiple successful
// chunks before rejecting the last one. Diagnostics are counted and dropped.
func invoke(ctx context.Context, cmd *exec.Cmd, keys []byte, limit int, rejection Error) ([]byte, error) {
	out := &capture{limit: limit}
	diag := &capture{limit: maxDiagnostics, discard: true}
	cmd.Stdout, cmd.Stderr = out, diag
	var r, w *os.File
	if keys != nil {
		var err error
		r, w, err = os.Pipe()
		if err != nil {
			return nil, ErrCapability
		}
		cmd.ExtraFiles = append([]*os.File{r}, cmd.ExtraFiles...)
	}
	if err := cmd.Start(); err != nil {
		if r != nil {
			r.Close()
			w.Close()
		}
		if ctx.Err() != nil {
			return nil, ErrCanceled
		}
		return nil, ErrCapability
	}
	var written chan error
	if r != nil {
		r.Close()
		// A full recipient list can exceed the kernel pipe capacity.
		written = make(chan error, 1)
		go func() {
			_, err := w.Write(keys)
			w.Close()
			written <- err
		}()
	}
	err := cmd.Wait()
	var writeErr error
	if written != nil {
		writeErr = <-written
	}
	if ctx.Err() != nil {
		err = ErrCanceled
	} else if out.overflow || diag.overflow {
		err = ErrLimit
	} else if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			err = rejection
		} else {
			err = ErrCapability
		}
	} else if writeErr != nil {
		err = ErrCapability
	}
	if err != nil {
		clear(out.data)
		return nil, err
	}
	return out.data, nil
}

type capture struct {
	data              []byte
	limit             int
	discard, overflow bool
}

func (c *capture) Write(b []byte) (int, error) {
	if len(b) > c.limit {
		c.overflow = true
		return 0, ErrLimit
	}
	if !c.discard {
		if len(c.data)+len(b) > cap(c.data) {
			want := max(2*cap(c.data), len(c.data)+len(b))
			next := make([]byte, len(c.data), min(len(c.data)+c.limit, want))
			copy(next, c.data)
			clear(c.data)
			c.data = next
		}
		c.data = append(c.data, b...)
	}
	c.limit -= len(b)
	return len(b), nil
}
