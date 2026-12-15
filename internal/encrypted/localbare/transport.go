//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package localbare

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/ontopix/engram/internal/encrypted/checkout/host"
	"github.com/ontopix/engram/internal/encrypted/outergit"
)

func (s store) access(ctx context.Context, b outergit.Binding, use func(*os.File, catalog) error) error {
	if s.binding != b || s.pin == (Identity{}) {
		return outergit.ErrChanged
	}
	lock, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()
	state, err := s.inspect(ctx, lock, nil)
	if err != nil {
		return err
	}
	if state.tip == "" && len(state.files) != 0 {
		return outergit.ErrChanged
	}
	if err := use(lock, state); err != nil {
		return err
	}
	return ctx.Err()
}

func advertisement(b outergit.Binding, tip string) outergit.Advertisement {
	a := outergit.Advertisement{Binding: b, VerifiedEmpty: tip == ""}
	if tip != "" {
		a.Refs = tip + "\t" + b.Ref + "\n"
	}
	return a
}

func (s store) Advertise(ctx context.Context, b outergit.Binding) (outergit.Advertisement, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// outergit.Client consults the advertisement before preparing its
	// pack with a separate Git lookup. Refuse a shadow executable first.
	if !host.TrustedGit() {
		return outergit.Advertisement{}, failure(ctx, outergit.ErrUnavailable)
	}
	var a outergit.Advertisement
	err := s.access(ctx, b, func(_ *os.File, state catalog) error {
		a = advertisement(b, state.tip)
		return nil
	})
	if err != nil {
		return outergit.Advertisement{}, err
	}
	return a, nil
}

// No file, lock, subprocess or background reader lives past Objects.
// A single Read performs at most one bounded in-memory copy.
type stream struct {
	mu  sync.Mutex
	ctx context.Context
	r   *bytes.Reader
}

func (s *stream) Read(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.r == nil {
		return 0, io.ErrClosedPipe
	}
	return (cancelReader{s.ctx, s.r}).Read(p)
}

func (s *stream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.r = nil
	return nil
}

func (s store) Objects(ctx context.Context, b outergit.Binding, tip string) (io.ReadCloser, error) {
	call, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var out *batch
	err := s.access(call, b, func(lock *os.File, state catalog) error {
		if tip == "" || tip != state.tip {
			return outergit.ErrChanged
		}
		var err error
		out, err = state.closure(call, s.repo(), b.Format)
		if err != nil {
			return err
		}
		return s.recheck(call, lock, tip, nil)
	})
	if err != nil {
		return nil, err
	}
	return &stream{ctx: ctx, r: bytes.NewReader(out.Bytes())}, nil
}

func (s store) recheck(ctx context.Context, lock *os.File, tip string, incoming os.FileInfo) error {
	after, err := s.inspect(ctx, lock, incoming)
	if err != nil {
		return err
	}
	if after.tip != tip || tip == "" && len(after.files) != 0 {
		return outergit.ErrChanged
	}
	return nil
}

// An immutable projection lets outergit's own reader enforce exact object
// identities, closure, canonical trees/commits, line shape and logical
// budgets on the combined candidate. No wire or authority decision occurs
// here. Include EVERY quarantined object, even if it is unreachable.
type candidate struct {
	binding outergit.Binding
	tip     string
	frames  []byte
}

func (c candidate) Advertise(ctx context.Context, b outergit.Binding) (outergit.Advertisement, error) {
	if b != c.binding {
		return outergit.Advertisement{}, outergit.ErrChanged
	}
	return advertisement(b, c.tip), ctx.Err()
}

func (c candidate) Objects(ctx context.Context, b outergit.Binding, tip string) (io.ReadCloser, error) {
	if b != c.binding || tip != c.tip {
		return nil, outergit.ErrChanged
	}
	return &stream{ctx: ctx, r: bytes.NewReader(c.frames)}, ctx.Err()
}

func (candidate) CompareAndSwap(context.Context, outergit.Update, io.Reader) (outergit.LocalResult, error) {
	return outergit.LocalResult{Closed: true}, outergit.ErrUnavailable
}

func validate(ctx context.Context, u outergit.Update, frames []byte) error {
	client := outergit.Client{
		Binding:   u.Binding,
		Transport: candidate{u.Binding, u.Tip, frames},
		Verify: func(_ context.Context, _ outergit.Binding, line []outergit.Entry) error {
			last := line[len(line)-1]
			switch {
			case outergit.IsScoped(last.Envelope):
				if u.Intermediate == "" && u.Kind == outergit.Data && last.Parent == u.Expected {
					return nil
				}
			case u.Expected == "":
				if len(line) == 1 && u.Intermediate == "" && u.Kind == outergit.Authorize {
					return nil
				}
			case u.Intermediate != "":
				if len(line) == 3 && u.Kind == outergit.Policy && line[0].ID == u.Expected && line[1].ID == u.Intermediate {
					return nil
				}
			case len(line) > 3 && last.Parent == u.Expected && last.Kind == u.Kind:
				return nil
			}
			return outergit.ErrInvalid
		},
	}
	_, err := client.Observe(ctx, u.Tip)
	if errors.Is(err, outergit.ErrUnverified) {
		return outergit.ErrInvalid
	}
	return err
}

func (s store) CompareAndSwap(ctx context.Context, u outergit.Update, input io.Reader) (outergit.LocalResult, error) {
	return s.compare(ctx, u, input, nil, nil)
}

func (s store) CompareScoped(ctx context.Context, u outergit.Update, input io.Reader, prior *outergit.ScopedBase) (outergit.LocalResult, error) {
	if !prior.BoundTo(s.binding) || prior.Tip() != u.Expected {
		return outergit.LocalResult{Closed: true}, outergit.ErrInvalid
	}
	return s.compare(ctx, u, input, prior, nil)
}

// CompareScopedReady checks the parent under the transport lock before
// recording a flight. A competing writer cannot pass this gate against
// the same parent. The release callback must not reenter this transport.
func (s store) CompareScopedReady(ctx context.Context, u outergit.Update, prior *outergit.ScopedBase, release func(context.Context) (io.Reader, error)) (outergit.LocalResult, error) {
	if release == nil || !prior.BoundTo(s.binding) || prior.Tip() != u.Expected || u.Kind != outergit.Data || u.Intermediate != "" {
		return outergit.LocalResult{Closed: true}, outergit.ErrInvalid
	}
	if !host.TrustedGit() {
		return outergit.LocalResult{Closed: true}, outergit.ErrUnavailable
	}
	return s.compare(ctx, u, nil, prior, release)
}

func (s store) compare(ctx context.Context, u outergit.Update, input io.Reader, prior *outergit.ScopedBase, release func(context.Context) (io.Reader, error)) (outergit.LocalResult, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result := outergit.LocalResult{Closed: true}
	err := s.access(ctx, u.Binding, func(lock *os.File, state catalog) error {
		if state.tip != u.Expected {
			if release != nil && state.tip != "" {
				return outergit.ErrMoved
			}
			return outergit.ErrChanged
		}
		if !validID(u.Format, u.Tip) || u.Intermediate != "" && !validID(u.Format, u.Intermediate) {
			return outergit.ErrInvalid
		}
		if release != nil {
			var err error
			input, err = release(ctx)
			if err != nil {
				return outergit.ErrBlocked
			}
			// The controller can block while checking the local checkout.
			// Verify the physical reservation and parent again before staging.
			if err = s.recheck(ctx, lock, u.Expected, nil); err != nil {
				return err
			}
		}
		// outergit hands off a bytes.Reader. Arbitrary io.Reader values
		// cannot guarantee synchronous cancellation and local closure.
		r, ok := input.(*bytes.Reader)
		if !ok || r == nil {
			return outergit.ErrUnavailable
		}
		if r.Len() > maxPack {
			return outergit.ErrLimit
		}
		data := make([]byte, r.Len())
		if _, err := io.ReadFull(cancelReader{ctx, r}, data); err != nil {
			return failure(ctx, outergit.ErrInvalid)
		}
		count, err := preflight(ctx, data, u.Format)
		if err != nil {
			return err
		}
		if (prior == nil || s.mode != persistent) && count > maxObjects-len(state.files) {
			return outergit.ErrLimit
		}
		if err := s.stage(ctx, lock, state, u, data, count, prior); err != nil {
			return err
		}
		// During creation the staged objects now occupy the database but
		// no branch exists yet. Never advertise this as an empty store.
		installed, err := s.inspect(ctx, lock, nil)
		if err != nil {
			return err
		}
		if installed.tip != u.Expected || len(installed.files) != len(state.files)+count {
			return outergit.ErrChanged
		}
		if err := updateRef(ctx, s.repo(), u, &result); err != nil {
			return err
		}
		return s.recheck(ctx, lock, u.Tip, nil)
	})
	return result, err
}

func (s store) stage(ctx context.Context, lock *os.File, base catalog, u outergit.Update, data []byte, count int, prior *outergit.ScopedBase) (err error) {
	// The no-overwrite links must stay on the destination filesystem.
	// Admit this exact quarantine only while holding the reservation lock.
	dir, err := os.MkdirTemp(s.dir, "engram-incoming-*")
	if err != nil {
		return outergit.ErrUnavailable
	}
	private, err := privateDir(dir)
	if err != nil {
		return err
	}
	defer func() {
		current, check := privateDir(dir)
		if check != nil || !os.SameFile(private, current) || os.RemoveAll(dir) != nil {
			err = outergit.ErrUnavailable
		}
	}()
	if err := initialize(ctx, dir, u.Format); err != nil {
		return err
	}
	if err := unpack(ctx, dir, bytes.NewReader(data)); err != nil {
		return err
	}
	var incoming catalog
	if err := incoming.inventory(ctx, dir, u.Format); err != nil {
		return err
	}
	if len(incoming.files) != count {
		return outergit.ErrInvalid
	}
	if (prior == nil || s.mode != persistent) && incoming.disk > maxDisk-base.disk {
		return outergit.ErrLimit
	}
	out := &batch{seen: make(map[string]bool)}
	if prior == nil {
		out, err = base.closure(ctx, s.repo(), u.Format)
		if err != nil {
			return err
		}
	} else if base.files[u.Expected] == nil {
		return outergit.ErrChanged
	}
	for id, info := range incoming.files {
		if base.files[id] != nil {
			return outergit.ErrInvalid
		}
		if _, _, err := out.appendFile(ctx, dir, id, info); err != nil {
			return err
		}
	}
	if prior != nil {
		err = prior.ValidateChild(ctx, u, out.Bytes())
	} else {
		err = validate(ctx, u, out.Bytes())
	}
	if err != nil {
		return err
	}
	if err := s.recheck(ctx, lock, u.Expected, private); err != nil {
		return err
	}
	// Link only independently checked objects, without overwriting any
	// destination. Remove the quarantine links before the ref operation.
	for id := range incoming.files {
		if err := ctx.Err(); err != nil {
			return err
		}
		src, dst := loosePath(dir, id), loosePath(s.repo(), id)
		if err := os.Mkdir(filepath.Dir(dst), 0700); err != nil {
			if !os.IsExist(err) {
				return outergit.ErrUnavailable
			}
			info, err := os.Lstat(filepath.Dir(dst))
			if err != nil || !info.IsDir() || !owned(info) {
				return outergit.ErrChanged
			}
		}
		if os.Link(src, dst) != nil || os.Remove(src) != nil {
			return outergit.ErrUnavailable
		}
	}
	return nil
}

// FetchScoped reads the tip and its missing closure under the same lock.
// The controller has already authenticated the base outside this store.
func (s store) FetchScoped(ctx context.Context, b outergit.Binding, base *outergit.ScopedBase) (string, io.ReadCloser, error) {
	if base != nil && !base.BoundTo(b) {
		return "", nil, outergit.ErrChanged
	}
	call, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var tip string
	var out *batch
	err := s.access(call, b, func(lock *os.File, state catalog) error {
		tip = state.tip
		if tip == "" {
			return outergit.ErrChanged
		}
		if base != nil {
			for _, e := range base.Entries() {
				if state.files[e.ID] == nil {
					return outergit.ErrChanged
				}
			}
		}
		if tip != base.Tip() {
			if base.Has(tip) {
				return outergit.ErrChanged
			}
			var err error
			out, err = state.after(call, s.repo(), b.Format, base)
			if err != nil {
				return err
			}
		}
		return s.recheck(call, lock, tip, nil)
	})
	if err != nil {
		return "", nil, err
	}
	if out == nil {
		return tip, nil, nil
	}
	return tip, &stream{ctx: ctx, r: bytes.NewReader(out.Bytes())}, nil
}

func (s store) ScopedPage(ctx context.Context, b outergit.Binding, q outergit.Page) ([]byte, error) {
	if s.mode != persistent || q.Depth < 1 || q.Depth > maxCommits || !validID(b.Format, q.Cursor) {
		return nil, outergit.ErrLimit
	}
	call, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var out *batch
	err := s.access(call, b, func(lock *os.File, state catalog) error {
		if q.Tip != state.tip || state.files[q.Cursor] == nil {
			return outergit.ErrChanged
		}
		state.tip = q.Cursor
		var err error
		out, err = state.window(call, s.repo(), b.Format, nil, q.Depth, true)
		if err != nil {
			return err
		}
		return s.recheck(call, lock, q.Tip, nil)
	})
	if err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
