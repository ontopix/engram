//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package localbare

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/gitraw"
)

// Inspect each actual transfer independently of its outcome. No base
// objects are supplied to this disposable pack reader.
type tap struct {
	outergit.Transport
	t     *testing.T
	packs []string
}

func (w *tap) CompareAndSwap(ctx context.Context, u outergit.Update, input io.Reader) (outergit.LocalResult, error) {
	data, err := io.ReadAll(input)
	must(w.t, err)
	reader := fixture(w.t, u.Format)
	reader.git(w.t, string(data), "unpack-objects", "-q")
	all := reader.git(w.t, "", "cat-file", "--batch-all-objects", "--batch")
	assertClean(w.t, all)
	if u.Kind == outergit.Authorize {
		assertClean(w.t, all, "opaque-directory-", "opaque-ring-", "opaque-data-")
	}
	w.packs = append(w.packs, all)
	return w.Transport.CompareAndSwap(ctx, u, bytes.NewReader(data))
}

func TestRejectedTransferInventory(t *testing.T) {
	s := fixture(t, gitraw.SHA256)
	c := s.client(t)
	w := &tap{Transport: c.Transport, t: t}
	c.Transport = w
	g := pair(t, c, start(t, c))
	var winner outergit.Evidence
	loser, err := c.Advance(t.Context(), g.Tip, func(ctx context.Context, _ outergit.Update) error {
		var err error
		winner, err = s.client(t).Advance(ctx, g.Tip, allow, envelope(outergit.Data, "winner"))
		return err
	}, envelope(outergit.Authorize, "loser"))
	if !errors.Is(err, outergit.ErrUncertain) || loser.Dispatch != outergit.TransferPossible || !loser.Local.Closed || loser.Local.CASAttempted || !winner.ExactReadback {
		t.Fatal("late competing child", err)
	}
	if len(w.packs) != 3 || !strings.Contains(w.packs[2], loser.Tip) || !strings.Contains(w.packs[1], g.Intermediate) || !strings.Contains(w.packs[1], g.Tip) {
		t.Fatal("incomplete pack evidence")
	}
	assertClean(t, s.git(t, "", "cat-file", "--batch-all-objects", "--batch"), loser.Tip)
}

func (s store) pack(t *testing.T, tip, base string, extra ...string) []byte {
	t.Helper()
	args := []string{"rev-list", "--objects", "--no-object-names", tip}
	if base != "" {
		args = append(args, "^"+base)
	}
	ids := s.git(t, "", args...)
	for _, id := range extra {
		ids += id + "\n"
	}
	return []byte(s.git(t, ids, "pack-objects", "--stdout", "--window=0", "--no-reuse-delta", "--no-progress"))
}

func reject(t *testing.T, s store, u outergit.Update, data []byte, want error) {
	t.Helper()
	before := s.git(t, "", "cat-file", "--batch-all-objects", "--batch")
	local, err := s.CompareAndSwap(t.Context(), u, bytes.NewReader(data))
	if err == nil || want != nil && !errors.Is(err, want) || local.CASAttempted || !local.Closed {
		t.Fatalf("rejection: %v, want %v, local %+v", err, want, local)
	}
	if got := s.git(t, "", "cat-file", "--batch-all-objects", "--batch"); got != before {
		t.Fatal("rejected input escaped quarantine")
	}
}

type blockingInput struct{}

func (blockingInput) Read([]byte) (int, error) { panic("must not enter an uninterruptible reader") }

func TestMalformedAndExtraPackObjects(t *testing.T) {
	source := fixture(t, gitraw.SHA1)
	a := start(t, source.client(t))
	pack := source.pack(t, a.Tip, "")
	s := fixture(t, gitraw.SHA1)
	for name, mutate := range map[string]func([]byte) []byte{
		"truncated": func(p []byte) []byte { return p[:len(p)-1] },
		"trailing":  func(p []byte) []byte { return append(p, 0) },
		"checksum":  func(p []byte) []byte { p[len(p)-1] ^= 1; return p },
		"overrun":   func(p []byte) []byte { p[12] ^= 1; return p },
		"delta":     func(p []byte) []byte { p[12] = 0x70; return p },
		"version":   func(p []byte) []byte { p[7] = 3; return p },
		"zero":      func(p []byte) []byte { binary.BigEndian.PutUint32(p[8:], 0); return p },
	} {
		t.Run(name, func(t *testing.T) { reject(t, s, a.Update, mutate(bytes.Clone(pack)), outergit.ErrInvalid) })
	}
	excess := bytes.Clone(pack)
	binary.BigEndian.PutUint32(excess[8:], maxObjects+1)
	reject(t, s, a.Update, excess, outergit.ErrLimit)
	bomb := bytes.Clone(pack)
	copy(bomb[12:], []byte{0xbf, 0xff, 0xff, 0xff, 0x7f})
	reject(t, s, a.Update, bomb, outergit.ErrLimit)
	extra := strings.TrimSpace(source.git(t, "opaque-extra", "hash-object", "-w", "--stdin"))
	reject(t, s, a.Update, source.pack(t, a.Tip, "", extra), outergit.ErrInvalid)
	wrong := a.Update
	wrong.Tip = extra
	reject(t, s, wrong, pack, outergit.ErrInvalid)
	wrong = a.Update
	wrong.Kind = outergit.Data
	reject(t, s, wrong, pack, outergit.ErrInvalid)
	if local, err := s.CompareAndSwap(t.Context(), a.Update, blockingInput{}); !errors.Is(err, outergit.ErrUnavailable) || local.CASAttempted {
		t.Fatal("unbounded input", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if local, err := s.CompareAndSwap(ctx, a.Update, bytes.NewReader(pack)); !errors.Is(err, context.Canceled) || local.CASAttempted {
		t.Fatal("cancelled handoff", err)
	}
	if ad, err := s.Advertise(t.Context(), s.binding); err != nil || !ad.VerifiedEmpty {
		t.Fatal("failed attempt occupied destination", err)
	}
}

func TestUpdateShapeAndExactIncrement(t *testing.T) {
	source := fixture(t, gitraw.SHA256)
	c := source.client(t)
	a := start(t, c)
	g := pair(t, c, a)
	s := fixture(t, c.Format)
	dst := s.client(t)
	start(t, dst)
	pack := source.pack(t, g.Tip, a.Tip)
	bad := g.Update
	bad.Intermediate = ""
	reject(t, s, bad, pack, outergit.ErrInvalid)
	bad.Tip = g.Intermediate
	reject(t, s, bad, source.pack(t, g.Intermediate, a.Tip), outergit.ErrInvalid)
	bad = g.Update
	bad.Intermediate = a.Tip
	reject(t, s, bad, pack, outergit.ErrInvalid)
	reject(t, s, g.Update, source.pack(t, g.Tip, g.Intermediate), outergit.ErrInvalid)
	reject(t, s, g.Update, source.pack(t, g.Tip, ""), outergit.ErrInvalid)
	if got := s.git(t, "", "rev-parse", c.Ref); got != a.Tip+"\n" {
		t.Fatal("partial pair published")
	}
	pair(t, dst, a)
	d, err := c.Advance(t.Context(), g.Tip, allow, envelope(outergit.Data, "D2"))
	must(t, err)
	next, err := c.Advance(t.Context(), d.Tip, allow, envelope(outergit.Data, "D3"))
	must(t, err)
	bad = next.Update
	bad.Expected = g.Tip
	reject(t, s, bad, source.pack(t, next.Tip, g.Tip), outergit.ErrInvalid)
	bad.Intermediate = d.Tip
	bad.Kind = outergit.Policy
	reject(t, s, bad, source.pack(t, next.Tip, g.Tip), outergit.ErrInvalid)
	if tip, err := dst.Observe(t.Context(), a.Tip); err != nil || tip != g.Tip {
		t.Fatal("ordinary multi-child advance", err)
	}
}
