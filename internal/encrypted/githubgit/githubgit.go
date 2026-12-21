// Package githubgit implements the experimental SHA-1 outer Git transport
// for a dedicated GitHub repository. The controller supplies independent
// destination, creation and wire authority. See README.md for assumptions.
package githubgit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/gitraw"
)

const (
	timeout     = 60 * time.Second
	prefix      = "git@github.com:"
	httpsPrefix = "https://github.com/"
	zeroID      = "0000000000000000000000000000000000000000"
)

var (
	repository = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,37}[a-zA-Z0-9])?/[a-zA-Z0-9._-]{1,100}\.git$`)
	component  = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,240}$`)
)

// CanonicalRemote preserves the original signed repository identifier for
// both protocols. Only the exact transport prefix can differ between peers.
func CanonicalRemote(url string) (string, bool) {
	path, ok := strings.CutPrefix(url, prefix)
	if !ok {
		path, ok = strings.CutPrefix(url, httpsPrefix)
	}
	if !ok || !repository.MatchString(path) {
		return "", false
	}
	owner, name, _ := strings.Cut(strings.TrimSuffix(path, ".git"), "/")
	if strings.Contains(owner, "--") || strings.HasSuffix(name, ".") || strings.HasSuffix(strings.ToLower(name), ".git") {
		return "", false
	}
	return prefix + path, true
}

func validBinding(url string, b outergit.Binding) bool {
	canonical, ok := CanonicalRemote(url)
	if !ok || b.Format != gitraw.SHA1 || sha256.Sum256([]byte(canonical)) != b.Destination ||
		!strings.HasPrefix(b.Ref, "refs/heads/") || len(b.Ref) > 512 {
		return false
	}
	for part := range strings.SplitSeq(b.Ref, "/") {
		if !component.MatchString(part) || part[0] == '.' || strings.HasSuffix(part, ".") ||
			strings.HasSuffix(part, ".lock") || strings.Contains(part, "..") {
			return false
		}
	}
	return true
}

func validID(id string) bool {
	_, err := gitraw.ParseOID(gitraw.SHA1, id)
	return err == nil && id != zeroID
}

type service func(context.Context, string) (*exec.Cmd, error)

type transport struct {
	binding  outergit.Binding
	command  service
	web      *smartHTTP
	creation atomic.Bool
	// Only command-scoped transports use a private OpenSSH connection.
	begin func() (finish func() error, err error)
}

// Open pins exactly url, b and its SSH agent socket or HTTPS credential. It does
// no network I/O. Pass true only with fresh independent manual evidence
// that this exact repository is new, dedicated and completely empty.
// Use a separate handle with false for an established destination.
func Open(ctx context.Context, url string, b outergit.Binding, allowCreation bool) (outergit.Transport, error) {
	t, err := open(ctx, url, b, allowCreation, "")
	if err != nil {
		return nil, err
	}
	return t, nil
}

func open(ctx context.Context, url string, b outergit.Binding, allowCreation bool, control string) (*transport, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validBinding(url, b) {
		return nil, outergit.ErrInvalid
	}
	t := &transport{binding: b}
	var err error
	if strings.HasPrefix(url, httpsPrefix) {
		t.web, err = newHTTPS(url)
	} else {
		t.command, err = sshService(strings.TrimPrefix(url, prefix), control)
	}
	if err != nil {
		return nil, err
	}
	t.creation.Store(allowCreation)
	return t, nil
}

func (t *transport) Advertise(ctx context.Context, b outergit.Binding) (outergit.Advertisement, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if b != t.binding {
		return outergit.Advertisement{}, outergit.ErrChanged
	}
	tip, _, err := t.readRemote(ctx, readRequest{})
	if err != nil {
		return outergit.Advertisement{}, err
	}
	if tip != "" {
		return advertisement(b, tip), nil
	}
	if !t.creation.Load() {
		return outergit.Advertisement{}, outergit.ErrChanged
	}
	// A flush from upload-pack alone cannot establish absence. Require
	// the explicit all-zero capability advertisement from receive-pack.
	if err := t.writeRemote(ctx, nil); err != nil {
		return outergit.Advertisement{}, err
	}
	if !t.creation.Load() {
		return outergit.Advertisement{}, outergit.ErrChanged
	}
	return outergit.Advertisement{Binding: b, VerifiedEmpty: true}, nil
}

func advertisement(b outergit.Binding, tip string) outergit.Advertisement {
	return outergit.Advertisement{Binding: b, Refs: tip + "\t" + b.Ref + "\n"}
}

// A stream owns only bounded memory. No sender, subprocess, temporary
// repository or network handle survives the synchronous exchange.
type stream struct {
	mu  sync.Mutex
	ctx context.Context
	r   io.Reader
}

func (s *stream) Read(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.r == nil {
		return 0, io.ErrClosedPipe
	}
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	return s.r.Read(p[:min(len(p), 32<<10)])
}

func (s *stream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.r = nil
	return nil
}

func (t *transport) Objects(ctx context.Context, b outergit.Binding, tip string) (io.ReadCloser, error) {
	if b != t.binding {
		return nil, outergit.ErrChanged
	}
	if !validID(tip) {
		return nil, outergit.ErrInvalid
	}
	call, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	data, err := t.download(call, tip)
	if err != nil {
		return nil, err
	}
	return &stream{ctx: ctx, r: bytes.NewReader(data.frames)}, nil
}

func (t *transport) download(ctx context.Context, tip string) (*batch, error) {
	_, pack, err := t.readRemote(ctx, readRequest{want: tip})
	if err != nil {
		return nil, err
	}
	return decode(ctx, pack, tip)
}

// FetchScoped returns only the self-contained pack suffix. The outer
// client checks its closure against the pinned base before use.
func (t *transport) FetchScoped(ctx context.Context, b outergit.Binding, base *outergit.ScopedBase) (string, io.ReadCloser, error) {
	if b != t.binding || base != nil && !base.BoundTo(b) {
		return "", nil, outergit.ErrChanged
	}
	call, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tip, pack, err := t.readRemote(call, readRequest{scoped: true, have: base.Tip()})
	if err != nil {
		return "", nil, err
	}
	if tip == base.Tip() {
		return tip, nil, nil
	}
	data, err := unpack(call, pack, true)
	if err != nil {
		return "", nil, err
	}
	return tip, &stream{ctx: ctx, r: bytes.NewReader(data.frames)}, nil
}

func (t *transport) CompareAndSwap(ctx context.Context, u outergit.Update, input io.Reader) (outergit.LocalResult, error) {
	return t.compare(ctx, u, input, nil)
}

func (t *transport) CompareScoped(ctx context.Context, u outergit.Update, input io.Reader, prior *outergit.ScopedBase) (outergit.LocalResult, error) {
	if !prior.BoundTo(t.binding) || prior.Tip() != u.Expected || u.Kind != outergit.Data || u.Intermediate != "" {
		return outergit.LocalResult{Closed: true}, outergit.ErrInvalid
	}
	return t.compare(ctx, u, input, prior)
}

// CompareScopedReady requests the inspected pack only on an established
// branch whose complete write advertisement still matches the trusted base.
func (t *transport) CompareScopedReady(ctx context.Context, u outergit.Update, prior *outergit.ScopedBase, release func(context.Context) (io.Reader, error)) (outergit.LocalResult, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result := outergit.LocalResult{Closed: true}
	if release == nil || u.Binding != t.binding || !prior.BoundTo(t.binding) || prior.Tip() != u.Expected ||
		!validID(u.Tip) || !validID(u.Expected) || u.Intermediate != "" || u.Kind != outergit.Data {
		return result, outergit.ErrInvalid
	}
	p := publication{update: u, release: func(call context.Context) ([]byte, error) {
		input, err := release(call)
		if err != nil {
			return nil, outergit.ErrBlocked
		}
		return t.inspect(call, u, input, prior)
	}}
	err := t.writeRemote(ctx, &p)
	result.CASAttempted = p.attempted
	if err != nil && p.attempted {
		return result, outergit.ErrUncertain
	}
	if err == nil && p.moved {
		return result, outergit.ErrMoved
	}
	return result, err
}

func (t *transport) compare(ctx context.Context, u outergit.Update, input io.Reader, prior *outergit.ScopedBase) (outergit.LocalResult, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result := outergit.LocalResult{Closed: true}
	if u.Binding != t.binding {
		return result, outergit.ErrChanged
	}
	if !validID(u.Tip) || (u.Expected != "" && !validID(u.Expected)) ||
		(u.Intermediate != "" && !validID(u.Intermediate)) {
		return result, outergit.ErrInvalid
	}
	pack, err := t.inspect(ctx, u, input, prior)
	if err != nil {
		return result, err
	}
	if u.Expected == "" {
		ad, err := t.Advertise(ctx, u.Binding)
		if err != nil {
			return result, err
		}
		if !ad.VerifiedEmpty || !t.creation.CompareAndSwap(true, false) {
			return result, outergit.ErrChanged
		}
	}
	p := publication{update: u, pack: pack}
	err = t.writeRemote(ctx, &p)
	result.CASAttempted = p.attempted
	if err != nil && result.CASAttempted {
		return result, outergit.ErrUncertain
	}
	return result, err
}

func (t *transport) inspect(ctx context.Context, u outergit.Update, input io.Reader, prior *outergit.ScopedBase) ([]byte, error) {
	// Only the synchronous, bounded handoff made by outergit.Client is
	// supported. Never block cancellation on an arbitrary caller's Read.
	r, ok := input.(*bytes.Reader)
	if !ok || r == nil {
		return nil, outergit.ErrUnavailable
	}
	if r.Len() > maxPack {
		return nil, outergit.ErrLimit
	}
	if u.Expected == "" && !t.creation.Load() {
		return nil, outergit.ErrChanged
	}
	pack := make([]byte, r.Len())
	if _, err := io.ReadFull(&stream{ctx: ctx, r: r}, pack); err != nil {
		return nil, failure(ctx, outergit.ErrInvalid)
	}
	increment, err := unpack(ctx, pack, false)
	if err != nil {
		return nil, err
	}
	if prior != nil {
		if err := prior.ValidateChild(ctx, u, increment.frames); err != nil {
			return nil, err
		}
	} else {
		base := &batch{}
		if u.Expected != "" {
			base, err = t.download(ctx, u.Expected)
			if err != nil {
				return nil, err
			}
		}
		if err := validate(ctx, u, base, increment); err != nil {
			return nil, err
		}
	}
	return pack, nil
}

func failure(ctx context.Context, fallback outergit.Failure) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fallback
}
