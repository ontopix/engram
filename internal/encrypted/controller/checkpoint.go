//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/ontopix/engram/internal/encrypted/bundle"
)

// Pin records observation, including an inaccessible successor. Checked is
// independent and can only advance with a verified or confirmed publication.
// Both live inside the same authenticated home, never in the transport.
type checkedPrefix struct {
	Outer, Digest string
	Proof         bundle.Proof
	Chapters      map[string]string
}

func chapterDigest(ch []chapter) string {
	data, err := json.Marshal(ch)
	if err != nil {
		return ""
	}
	defer clear(data)
	return hash(data)
}

func verifiedPrefix(p publication, v *bundle.Verified, rs rings) *checkedPrefix {
	cp := &checkedPrefix{Outer: p.id, Digest: p.digest, Proof: v.Receipt(), Chapters: make(map[string]string)}
	for scope, r := range rs {
		cp.Chapters[scope] = chapterDigest(r.History)
	}
	return cp
}

// A newly wrapped ring must prove exactly the same chapter inventory
// through the checkpoint. A changed layout may require cold verification.
// The signed chain, including the payload hashes, is always checked first.
func (cp *checkedPrefix) overlaps(h history, rs rings, at int) bool {
	if cp == nil || at < 0 || at >= len(h) || len(rs) == 0 || rs[""] == nil {
		return false
	}
	i := h.index(cp.Outer)
	if i < 0 || i > at || cp.Digest != h[i].digest || cp.Proof.Source != h[i].binding() || len(cp.Proof.Operations) != i+1 {
		return false
	}
	for scope, r := range rs {
		n := i + 1 - (len(h) - len(r.History))
		if n <= 0 {
			continue
		}
		want := cp.Chapters[scope]
		if want == "" || chapterDigest(r.History[:n]) != want {
			return false
		}
	}
	return true
}

func (s *session) resume(ctx context.Context, h history, rs rings, at int) (int, *bundle.Verified, *image) {
	cp := s.state.Checked
	if !cp.overlaps(h, rs, at) || !s.bound(ctx) {
		return 0, nil, nil
	}
	i := h.index(cp.Outer)
	v, err := s.codec.Resume(ctx, s.state.Root, cp.Proof, h[i].binding())
	if err != nil {
		return 0, nil, nil
	}
	m, err := materialize(ctx, v)
	if err != nil || !slices.Equal(writers(m.keys), h[i].Roots) || len(m.keys.Scopes()) != len(h[i].boxes) {
		return 0, nil, nil
	}
	for scope, r := range rs {
		start := len(h) - len(r.History)
		if start == i+1 && slices.Contains(m.keys.Scopes(), scope) {
			return 0, nil, nil
		}
		if i == len(h)-1 && !slices.Equal(r.Members, members(m.keys.Effective(scope))) {
			return 0, nil, nil
		}
	}
	return i + 1, v, m
}
