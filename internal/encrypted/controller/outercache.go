//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"

	"github.com/ontopix/engram/internal/encrypted/keyvault"
	"github.com/ontopix/engram/internal/encrypted/outergit"
)

// This disposable cache is separate from the durable observation and
// inner audit receipts. It can never establish a pin or clear an obligation.
// Bump the domain whenever the scoped validation rules change.
const outerChunk = 8<<20 - 4

func (s *session) outerPurpose(i int) string {
	data, _ := json.Marshal(struct {
		Binding     outergit.Binding
		Anchor      signer
		Pin, Digest string
		Helper      [32]byte
	}{s.binding(), s.state.Anchor, s.state.Pin, s.state.Digest, s.helper})
	return fmt.Sprintf("%s/outer-2/%s/%d", s.statePurpose(), hash(data), i)
}

func outerName(i int) string { return fmt.Sprintf("scoped-outer-%02d.cache", i) }

// Each chunk authenticates the total length and exact position. A missing,
// stale or interrupted cache simply requires a cold observation from the
// existing floor. The cache contains outer ciphertext and public framing only.
func (s *session) restoreOuter(ctx context.Context) {
	if s.base != nil || s.store == nil || s.state.Pin == "" || s.state.Digest == "" || s.helper == [32]byte{} {
		return
	}
	var frames []byte
	total := 0
	for i := 0; i == 0 || len(frames) < total; i++ {
		if ctx.Err() != nil {
			return
		}
		b, err := s.store.Read(outerName(i))
		if err != nil || len(b) == 0 {
			return
		}
		plain, err := keyvault.Unseal(s.master, s.outerPurpose(i), b)
		if err != nil || len(plain) < 5 {
			return
		}
		n := int(binary.BigEndian.Uint32(plain))
		if i == 0 && n > 0 && n <= outergit.MaxScopedFrames {
			total = n
			frames = make([]byte, 0, total)
		}
		if n != total || len(plain)-4 != min(outerChunk, total-len(frames)) {
			return
		}
		frames = append(frames, plain[4:]...)
		clear(plain)
	}
	base, err := outergit.RestoreTip(ctx, s.binding(), s.state.Pin, frames)
	if err != nil {
		return
	}
	line, err := s.verifyAfter(ctx, s.binding(), base.Entries(), nil, true)
	if err != nil || line.last().digest != s.state.Digest {
		return
	}
	s.base, s.line, s.cached = base, line, s.state.Pin
}

func (s *session) cacheOuter(ctx context.Context) {
	if s.store == nil || s.base == nil || s.helper == [32]byte{} || s.base.Tip() != s.state.Pin || s.line.last().digest != s.state.Digest || s.cached == s.state.Pin || ctx.Err() != nil {
		return
	}
	raw := s.base.TipFrames()
	n := uint32(len(raw))
	for i := 0; len(raw) > 0; i++ {
		if ctx.Err() != nil {
			return
		}
		size := min(outerChunk, len(raw))
		plain := make([]byte, size+4)
		binary.BigEndian.PutUint32(plain, n)
		copy(plain[4:], raw[:size])
		sealed, err := keyvault.Seal(s.master, s.outerPurpose(i), plain)
		clear(plain)
		if err != nil {
			return
		}
		old, err := s.store.Read(outerName(i))
		if err != nil || s.store.Replace(outerName(i), old, sealed) != nil {
			return
		}
		raw = raw[size:]
	}
	s.cached = s.state.Pin
}
