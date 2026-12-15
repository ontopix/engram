package outergit

import (
	"bytes"
	"context"
	"errors"
	"slices"

	"github.com/ontopix/engram/internal/gitraw"
)

// Page starts at Cursor and walks at most Depth direct parents. Shallow
// names the oldest commit already received. Tip must stay advertised
// throughout a walk. Offset is the number of newer commits already read.
type Page struct {
	Tip, Cursor, Shallow string
	Offset, Depth        int
}

type scopedPager interface {
	ScopedPage(context.Context, Binding, Page) ([]byte, error)
}

type pageStorage struct{}

// WithPageStorage lets a controller move framed ciphertext to private
// scratch for the duration of a command. This grants no authority.

func WithPageStorage(ctx context.Context, retain func([]Entry) error) context.Context {
	return context.WithValue(ctx, pageStorage{}, retain)
}

// A page may end at a missing parent. No other edge can be missing. Each
// page includes the complete trees of its commits, including repeated
// references. Use raw parent bytes, never the remote's shallow declaration,
// to select the next page. A changed ref invalidates the whole observation.
func (c Client) paged(ctx context.Context, tr scopedPager, floor string, have *ScopedBase, depth int) (*ScopedBase, error) {
	tip, err := c.advertise(ctx)
	if err != nil {
		return nil, err
	}
	if tip == "" || tip == have.Tip() || depth < 1 || depth > maxCommits {
		return nil, ErrChanged
	}
	q := Page{Tip: tip, Cursor: tip, Depth: depth}
	seen := map[string]bool{}
	var pages [][]Entry
	var head *ScopedBase
	for q.Cursor != "" {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		raw, err := tr.ScopedPage(ctx, c.Binding, q)
		var line []Entry
		if err == nil {
			line, err = pageEntries(ctx, c.Format, raw, q)
		}
		if errors.Is(err, ErrLimit) && q.Depth > 1 {
			q.Depth /= 2
			continue
		}
		if err != nil {
			return nil, err
		}
		if head == nil {
			head, err = tipBase(c.Binding, line[len(line)-1])
			if err != nil {
				return nil, err
			}
		}
		found := false
		for i := len(line) - 1; i >= 0; i-- {
			e := line[i]
			if seen[e.ID] || !IsScoped(e.Envelope) {
				return nil, ErrInvalid
			}
			seen[e.ID] = true
			if have != nil && e.ID == have.Tip() {
				prev := have.line[len(have.line)-1]
				if e.Parent != prev.Parent || !sameEnvelope(e.Envelope, prev.Envelope) {
					return nil, ErrInvalid
				}
				line = line[i+1:]
				found = true
				break
			}
		}
		if len(line) > 0 {
			if keep, ok := ctx.Value(pageStorage{}).(func([]Entry) error); ok {
				if err = keep(line); err != nil {
					return nil, err
				}
			}
			pages = append(pages, line)
		}
		if found {
			break
		}
		q.Offset += len(line)
		q.Cursor, q.Shallow = line[0].Parent, line[0].ID
		if q.Cursor == "" && have != nil {
			return nil, ErrChanged
		}
	}
	if head == nil {
		return nil, ErrInvalid
	}
	var line []Entry
	if have != nil {
		line = slices.Clip(have.line)
	}
	for _, page := range slices.Backward(pages) {
		line = append(line, page...)
	}
	head.line = line
	return c.acceptScoped(ctx, floor, head)
}

func pageEntries(ctx context.Context, f gitraw.ObjectFormat, raw []byte, q Page) ([]Entry, error) {
	objects, err := readObjects(ctx, f, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	id := q.Cursor
	for i := 0; i < q.Depth; i++ {
		o := objects[id]
		if o.Type != gitraw.TypeCommit {
			return nil, ErrInvalid
		}
		commit, err := gitraw.ParseCommit(f, o.Data)
		if err != nil || len(commit.Parents) > 1 {
			return nil, ErrInvalid
		}
		if len(commit.Parents) == 0 {
			id = ""
			break
		}
		id = commit.Parents[0].String()
	}
	return objects.walk(ctx, f, q.Cursor, id)
}

func (c Client) acceptScoped(ctx context.Context, floor string, next *ScopedBase) (*ScopedBase, error) {
	if !next.contains(floor) {
		return nil, ErrChanged
	}
	if err := c.verify(ctx, next.line); err != nil {
		return nil, err
	}
	if err := c.compare(ctx, next.Tip()); err != nil {
		return nil, err
	}
	return next, nil
}

func tipBase(b Binding, e Entry) (*ScopedBase, error) {
	if !IsScoped(e.Envelope) {
		return nil, ErrInvalid
	}
	objects := make(objectSet)
	id, err := objects.build(b.Format, e.Parent, e.Envelope)
	if err != nil || id != e.ID {
		return nil, ErrInvalid
	}
	return &ScopedBase{b, history{[]Entry{e}, objects}}, nil
}

// TipFrames serializes only the current publication. Its parent is
// authenticated by the private receipt, not inferred from a shallow ref.
func (p *ScopedBase) TipFrames() []byte {
	if p == nil || len(p.line) == 0 {
		return nil
	}
	single, err := tipBase(p.binding, p.line[len(p.line)-1])
	if err != nil {
		return nil
	}
	raw, _ := single.Frames()
	return raw
}

// RestoreTip requires an independently authenticated tip and sealed
// bytes from the same observation. This is not a cold-clone entry point.
func RestoreTip(ctx context.Context, b Binding, tip string, raw []byte) (*ScopedBase, error) {
	if !validID(b.Format, tip) || len(raw) > maxFrames {
		return nil, ErrInvalid
	}
	objects, err := readObjects(ctx, b.Format, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	o := objects[tip]
	if o.Type != gitraw.TypeCommit {
		return nil, ErrInvalid
	}
	commit, err := gitraw.ParseCommit(b.Format, o.Data)
	if err != nil || len(commit.Parents) > 1 {
		return nil, ErrInvalid
	}
	stop := ""
	if len(commit.Parents) > 0 {
		stop = commit.Parents[0].String()
	}
	line, err := objects.walk(ctx, b.Format, tip, stop)
	if err != nil || len(line) != 1 || !IsScoped(line[0].Envelope) {
		return nil, ErrInvalid
	}
	return &ScopedBase{b, history{line, objects}}, nil
}

// ValidateChild enforces the exact new closure independently of the size
// of earlier pages. Only the authenticated parent can supply shared objects.
func (p *ScopedBase) ValidateChild(ctx context.Context, u Update, frames []byte) error {
	if !p.BoundTo(u.Binding) || p.Tip() != u.Expected || u.Kind != Data || u.Intermediate != "" || !validID(u.Format, u.Tip) {
		return ErrInvalid
	}
	added, err := readObjects(ctx, u.Format, bytes.NewReader(frames))
	if err != nil {
		return err
	}
	n, err := extendScoped(ctx, u.Binding, p, u.Tip, added)
	if err != nil {
		return err
	}
	last := n.line[len(n.line)-1]
	if last.Parent != u.Expected || !IsScoped(last.Envelope) {
		return ErrInvalid
	}
	return ctx.Err()
}
