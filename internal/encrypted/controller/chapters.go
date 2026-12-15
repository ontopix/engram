//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"slices"

	"github.com/ontopix/engram/internal/encrypted/keyvault"
)

// At a boundary, carry the preceding window once in an authenticated
// sidecar. A fresh key for that sidecar travels only in the new grant.
// Links run backwards and cannot open a future window after revocation.
const windowSize = 32

type link struct {
	Number, Box int
	Key         []byte
}
type window struct {
	History []chapter
	Earlier *link `json:",omitempty"`
}

func (r *ring) purpose(l *link) string {
	raw, _ := json.Marshal([]any{r.Channel, r.Scope, l.Number, l.Box})
	return "engram-scoped/v1/previous-window/" + hash(raw)
}

// Active is the only window that may be forwarded inline. History can
// also contain older chapters temporarily expanded during cold audits.
func (r *ring) active() window {
	ch := r.History
	if r.Earlier != nil {
		ch = ch[r.Earlier.Number-ch[0].Number:]
	}
	return window{ch, r.Earlier}
}

// An authenticated prefix commits to the page link as well as every
// inline section. Changing an old key requires a new authenticated link.
func (r *ring) through(n int) string {
	if n <= 0 || n > len(r.History) {
		return ""
	}
	ch := r.History[:n]
	for _, l := range r.links {
		if l.Number <= ch[n-1].Number {
			i := l.Number - ch[0].Number
			if i < 0 || i >= n {
				return ""
			}
			raw, err := json.Marshal(window{ch[i:], l})
			if err != nil {
				return ""
			}
			defer clear(raw)
			return hash(raw)
		}
	}
	return chapterDigest(ch)
}

func (r *ring) appendChapter(ch chapter, previous *ring) ([]byte, error) {
	if len(ch.Sections) == 0 {
		return nil, ErrTrust
	}
	if previous == nil {
		r.History = []chapter{ch}
		return nil, nil
	}
	if previous.Scope != r.Scope || previous.Channel != r.Channel || len(previous.History) == 0 || previous.History[len(previous.History)-1].Number != ch.Number-1 {
		return nil, ErrTrust
	}
	w := previous.active()
	r.History = append(slices.Clip(w.History), ch)
	r.Earlier = w.Earlier
	if r.Earlier != nil {
		r.links = []*link{r.Earlier}
	}
	if len(r.History) <= windowSize {
		raw, err := json.Marshal(r.History)
		if err != nil {
			return nil, ErrTrust
		}
		size := len(raw)
		clear(raw)
		if size <= 1<<20 {
			return nil, nil
		}
	}
	raw, err := json.Marshal(w)
	if err != nil {
		return nil, ErrTrust
	}
	defer clear(raw)
	l := &link{ch.Number, ch.Sections[0].Box, make([]byte, 32)}
	rand.Read(l.Key)
	r.History = []chapter{ch}
	r.Earlier = l
	r.links = []*link{l}
	data, err := keyvault.Seal(l.Key, r.purpose(l), raw)
	if err != nil {
		return nil, ErrLimit
	}
	return data, nil
}

// Resolve at most the windows needed back to the sealed prefix. A cold
// reader verifies all preceding windows. No page is accepted on its own.
func (r *ring) expand(ctx context.Context, h history) error {
	if len(h) == 0 || len(r.History) == 0 {
		return ErrTrust
	}
	first := h[0].Number
	end := h.last().Number
	if first < 1 || end < first || end-first != len(h)-1 {
		return ErrTrust
	}
	w := window{r.History, r.Earlier}
	var pages [][]chapter
	var total int
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(w.History) == 0 || len(w.History) > end {
			return ErrTrust
		}
		start := end - len(w.History) + 1
		for j, ch := range w.History {
			if ch.Number != start+j || len(ch.Sections) == 0 {
				return ErrTrust
			}
		}
		pages = append(pages, w.History)
		total += len(w.History)
		l := w.Earlier
		if l == nil {
			if r.Scope == "" && start != 1 {
				return ErrTrust
			}
			break
		}
		if l.Number != start || start <= 1 || len(l.Key) != 32 || l.Box < 0 || l.Box >= maxBoxes || l.Box != w.History[0].Sections[0].Box {
			return ErrTrust
		}
		r.links = append(r.links, l)
		if start <= first && first > 1 {
			break
		}
		if start < first || start-first >= len(h) || l.Box >= len(h[start-first].boxes) {
			return ErrTrust
		}
		sealed := h[start-first].boxes[l.Box].archive
		plain, err := keyvault.Unseal(l.Key, r.purpose(l), sealed)
		if err != nil {
			return ErrTrust
		}
		var prior window
		ok := canonical(plain, &prior)
		clear(plain)
		if !ok {
			return ErrTrust
		}
		end = start - 1
		w = prior
	}
	if len(pages) > 1 {
		r.History = make([]chapter, 0, total)
		for _, page := range slices.Backward(pages) {
			r.History = append(r.History, page...)
		}
	}
	return nil
}
