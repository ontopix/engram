package bundle

import (
	"bytes"
	"context"
	"math"

	"github.com/ontopix/engram/internal/gitraw"
)

// HistoryBudget describes an operation's complete, locally reconstructed
// closure. Never pass it to the wire parser, which limits each packet
// independently. Individual snapshots retain their own read/byte bounds.
type HistoryBudget struct {
	Objects int
	Bytes   int64
}

type historyKey struct{}
type historyStorage struct {
	local   *localImage
	budget  HistoryBudget
	mapData func([]byte) ([]byte, error)
	stored  objects
	used    int64
}

const historyWindow = 8 << 20

// WithHistoryStorage attaches an exclusively owned, synchronous workspace
// to one invocation. mapData must keep the bytes immutable and privately
// readable until the invocation releases all its readers. No worker, result
// or checkpoint may retain mapped storage after this scope.
func WithHistoryStorage(ctx context.Context, scratch, memory uint64, mapData func([]byte) ([]byte, error)) context.Context {
	if mapData == nil || memory == 0 || scratch == 0 {
		return ctx
	}
	// Budget 1 KiB of index space per distinct Git object across the
	// concurrent maps. The host can impose a smaller memory limit.
	l := ScopedLimits()
	n := min(memory/8/1024, scratch/1024)
	budget := HistoryBudget{
		Objects: max(l.Objects, int(min(n, uint64(math.MaxInt/1024)))),
		Bytes:   max(l.ExpandedBytes, int64(min(scratch, uint64(math.MaxInt64/8)))),
	}
	return context.WithValue(ctx, historyKey{}, &historyStorage{budget: budget, mapData: mapData, stored: make(objects)})
}

// Explicit custom limits and the older lab profile always take precedence.
func storage(ctx context.Context, l Limits) *historyStorage {
	if ctx == nil || l != ScopedLimits() {
		return nil
	}
	s, _ := ctx.Value(historyKey{}).(*historyStorage)
	return s
}

func HistoryCapacity(ctx context.Context, l Limits) HistoryBudget {
	if s := storage(ctx, l); s != nil {
		return s.budget
	}
	return HistoryBudget{l.Objects, l.ExpandedBytes}
}

func commitCapacity(ctx context.Context, l Limits) int {
	if s := storage(ctx, l); s != nil {
		return s.budget.Objects
	}
	return l.Commits
}

// Retain a small initial working set on the heap. Seal subsequent objects
// into independent, immutable segments. An ID hit only deduplicates bytes
// that the caller has independently acquired and compared in this pass.
type segment struct {
	store *historyStorage
	ids   []gitraw.OID
	size  int
}

func (p *segment) add(all objects, obj gitraw.Object) error {
	s := p.store
	if s == nil {
		return nil
	}
	if prior, ok := s.stored[obj.OID]; ok {
		if !same(obj, prior) {
			return ErrHistory
		}
		all[obj.OID] = prior
		return nil
	}
	n := len(obj.Data)
	if len(s.stored)+len(p.ids) >= s.budget.Objects || int64(n) > s.budget.Bytes-s.used {
		return ErrLimit
	}
	s.used += int64(n)
	if s.used <= historyWindow || n == 0 {
		s.stored[obj.OID] = obj
		return nil
	}
	if p.size+n > historyWindow {
		if err := p.flush(all); err != nil {
			return err
		}
	}
	p.ids = append(p.ids, obj.OID)
	p.size += n
	return nil
}

func (p *segment) flush(all objects) error {
	if p.size == 0 {
		return nil
	}
	plain := make([]byte, 0, p.size)
	for _, id := range p.ids {
		plain = append(plain, all[id].Data...)
	}
	defer clear(plain)
	view, err := p.store.mapData(plain)
	if err != nil {
		return err
	}
	if !bytes.Equal(plain, view) {
		return ErrHistory
	}
	for _, id := range p.ids {
		obj := all[id]
		n := len(obj.Data)
		obj.Data = view[:n:n]
		all[id], p.store.stored[id] = obj, obj
		view = view[n:]
	}
	p.ids = p.ids[:0]
	p.size = 0
	return nil
}
