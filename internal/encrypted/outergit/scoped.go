package outergit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sync"
)

// ScopedBase is a framed observation for one binding. It must come
// from ObserveScoped or from an independently authenticated local receipt.
// A paged base retains only the tip's objects for packing. A restored
// checkpoint also omits its predecessors from the in-memory line.
// It grants no permission to publish.
type ScopedBase struct {
	binding Binding
	history
}

func (p *ScopedBase) Tip() string {
	if p == nil || len(p.line) == 0 {
		return ""
	}
	return p.line[len(p.line)-1].ID
}

func (p *ScopedBase) Has(id string) bool {
	if p == nil {
		return false
	}
	_, ok := p.objects[id]
	return ok
}

// Entries lends read-only bytes to the controller's verifier.
func (p *ScopedBase) Entries() []Entry       { return p.line }
func (p *ScopedBase) BoundTo(b Binding) bool { return p != nil && p.binding == b && p.Tip() != "" }

// Frames returns the same object protocol used by Transport.Objects.
func (p *ScopedBase) Frames() ([]byte, int) {
	var buf bytes.Buffer
	for _, id := range slices.Sorted(maps.Keys(p.objects)) {
		obj := p.objects[id]
		fmt.Fprintf(&buf, "%s %s %d\n", id, obj.Type, len(obj.Data))
		buf.Write(obj.Data)
		buf.WriteByte('\n')
	}
	return buf.Bytes(), len(p.objects)
}

const MaxScopedFrames = maxFrames

// RestoreScoped validates a sealed cache's Git framing and exact closure.
// The caller must authenticate the bytes, binding, rules, signer and tip.
func RestoreScoped(ctx context.Context, b Binding, tip string, frames []byte) (*ScopedBase, error) {
	if !validID(b.Format, tip) || len(frames) > maxFrames {
		return nil, ErrInvalid
	}
	objects, err := readObjects(ctx, b.Format, bytes.NewReader(frames))
	if err != nil {
		return nil, err
	}
	line, err := objects.walk(ctx, b.Format, tip, "")
	if err != nil {
		return nil, err
	}
	if !IsScoped(line[0].Envelope) {
		return nil, ErrInvalid
	}
	if err = checkLine(line); err != nil {
		return nil, err
	}
	return &ScopedBase{b, history{line, objects}}, nil
}

// A scoped fetch observes the sole ref and selects precisely the objects
// missing from have. Equality returns a nil stream. The caller verifies
// ancestry, framing, completeness, signatures and stability before use.
type scopedFetcher interface {
	FetchScoped(context.Context, Binding, *ScopedBase) (string, io.ReadCloser, error)
}

type scopedWriter interface {
	CompareScoped(context.Context, Update, io.Reader, *ScopedBase) (LocalResult, error)
}

// A readyScopedWriter verifies the exact advertised parent on the updating
// connection before asking the controller for the pack. release is a single
// synchronous call. The service must still enforce the conditional update.
type readyScopedWriter interface {
	CompareScopedReady(context.Context, Update, *ScopedBase, func(context.Context) (io.Reader, error)) (LocalResult, error)
}

func (c Client) ObserveScoped(caller context.Context, floor string, have *ScopedBase) (*ScopedBase, error) {
	ctx, cancel := context.WithTimeout(caller, operationTimeout)
	defer cancel()
	if !c.valid() || !validID(c.Format, floor) || have != nil && !have.BoundTo(c.Binding) {
		return nil, ErrInvalid
	}
	tr, ok := c.Transport.(scopedFetcher)
	if !ok {
		h, err := c.read(ctx, floor, false, nil)
		if err != nil {
			return nil, err
		}
		if !IsScoped(h.line[0].Envelope) {
			return nil, ErrInvalid
		}
		return &ScopedBase{c.Binding, h}, nil
	}
	tip, stream, err := tr.FetchScoped(ctx, c.Binding, have)
	if pages, ok := c.Transport.(scopedPager); ok && errors.Is(err, ErrLimit) {
		if stream != nil {
			_ = stream.Close()
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Each page has its own transport deadline. The caller still bounds
		// the entire acquisition and can cancel between or during pages.
		return c.paged(caller, pages, floor, have, 128)
	}
	if err != nil {
		return nil, err
	}
	if !validID(c.Format, tip) || (stream == nil) != (tip == have.Tip()) {
		if stream != nil {
			_ = stream.Close()
		}
		return nil, ErrInvalid
	}
	if stream == nil {
		if !have.contains(floor) {
			return nil, ErrChanged
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return have, nil
	}
	closeStream := sync.OnceValue(stream.Close)
	stop := context.AfterFunc(ctx, func() { _ = closeStream() })
	added, err := readObjects(ctx, c.Format, stream)
	stop()
	closed := closeStream()
	if err != nil {
		return nil, err
	}
	if closed != nil {
		return nil, ErrUnavailable
	}
	next, err := extendScoped(ctx, c.Binding, have, tip, added)
	if err != nil {
		return nil, err
	}
	return c.acceptScoped(ctx, floor, next)

}

func (p *ScopedBase) contains(id string) bool {
	for _, e := range p.line {
		if e.ID == id {
			return true
		}
	}
	return false
}

// A suffix must lead directly back to the exact known commit. A shared
// blob can come from the old closure. No extra new object may come along.
func extendScoped(ctx context.Context, b Binding, have *ScopedBase, tip string, added objectSet) (*ScopedBase, error) {
	if have == nil {
		line, err := added.walk(ctx, b.Format, tip, "")
		if err != nil {
			return nil, err
		}
		if !IsScoped(line[0].Envelope) {
			return nil, ErrInvalid
		}
		return &ScopedBase{b, history{line, added}}, nil
	}
	for id := range added {
		if have.Has(id) {
			return nil, ErrInvalid
		}
	}
	path, err := added.ancestry(ctx, b.Format, tip, have.Tip())
	if err != nil {
		return nil, err
	}

	all := maps.Clone(have.objects)
	maps.Copy(all, added)
	suffix, err := all.entriesAfter(ctx, path, nil, have.objects)
	if err != nil {
		return nil, err
	}
	line := append(slices.Clip(have.line), suffix...)
	return &ScopedBase{b, history{line, all}}, nil
}

type scopedUpdate struct{ base, next *ScopedBase }

// PublishScoped reuses the already observed base only for local staging.
// Compare the ref again before Prepare and use the service CAS. Read-back
// fetches from the old base, never from the locally constructed candidate.
func (c Client) PublishScoped(ctx context.Context, base *ScopedBase, e Envelope, prepare Prepare) (Evidence, *ScopedBase, error) {
	if !IsScoped(e) || base != nil && !base.BoundTo(c.Binding) {
		return Evidence{Dispatch: BeforeHandoff}, nil, ErrInvalid
	}
	state := &scopedUpdate{base: base}
	ev, err := c.publish(ctx, base.Tip(), prepare, []Envelope{e}, state)
	if err != nil {
		return ev, nil, err
	}
	return ev, state.next, nil
}

// CheckScoped detects an obsolete parent before expensive local preparation.
func (c Client) CheckScoped(ctx context.Context, base *ScopedBase) error {
	if !c.valid() || !base.BoundTo(c.Binding) {
		return ErrInvalid
	}
	return c.compare(ctx, base.Tip())
}

func sameEnvelope(a, b Envelope) bool {
	return a.Kind == b.Kind && bytes.Equal(a.Record, b.Record) && bytes.Equal(a.Signature, b.Signature) && maps.EqualFunc(a.Payloads, b.Payloads, bytes.Equal)
}

// Matches compares actual bytes too, including for SHA-1 repositories.
func (p *ScopedBase) Matches(line []Entry) bool {
	if p == nil || len(line) < len(p.line) {
		return false
	}
	for i, e := range p.line {
		if e.ID != line[i].ID || e.Parent != line[i].Parent || !sameEnvelope(e.Envelope, line[i].Envelope) {
			return false
		}
	}
	return true
}
