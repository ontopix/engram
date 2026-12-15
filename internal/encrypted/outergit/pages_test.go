package outergit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/ontopix/engram/internal/gitraw"
)

// Force multiple bounded responses and fail inside the middle one.
type pagePeer struct {
	Transport
	b               Binding
	line            []Entry
	wrong           string
	queries, probes int
}

func (p *pagePeer) Advertise(_ context.Context, b Binding) (Advertisement, error) {
	p.probes++
	i := len(p.line) - 1
	if p.wrong == "moved" && p.probes > 1 {
		i--
	}
	return Advertisement{Binding: b, Refs: p.line[i].ID + "\t" + b.Ref + "\n"}, nil
}
func (p *pagePeer) FetchScoped(context.Context, Binding, *ScopedBase) (string, io.ReadCloser, error) {
	return "", nil, ErrLimit
}
func (p *pagePeer) ScopedPage(_ context.Context, b Binding, q Page) ([]byte, error) {
	if q.Depth > 64 {
		return nil, ErrLimit
	}
	p.queries++
	end := len(p.line) - q.Offset
	if b != p.b || q.Cursor != p.line[end-1].ID || end != len(p.line) && p.line[end].ID != q.Shallow {
		return nil, ErrChanged
	}
	set := make(objectSet)
	start := max(0, end-q.Depth)
	for _, e := range p.line[start:end] {
		if _, err := set.build(b.Format, e.Parent, e.Envelope); err != nil {
			return nil, err
		}
	}
	if p.queries == 2 {
		switch p.wrong {
		case "extra":
			set.put(b.Format, gitraw.TypeBlob, []byte("undeclared"))
		case "missing":
			delete(set, q.Cursor)
		case "interrupt":
			return nil, ErrUnavailable
		case "wrong cursor":
			delete(set, p.line[start].ID)
		}
	}
	data, _ := (&ScopedBase{b, history{objects: set}}).Frames()
	if p.wrong == "altered" && p.queries == 2 {
		data[len(data)-2] ^= 1
	}
	return data, nil
}
func TestScopedWindowBeyondCapacity(t *testing.T) {
	for _, format := range []gitraw.ObjectFormat{gitraw.SHA1, gitraw.SHA256} {
		b := Binding{Format: format, Ref: "refs/heads/main", Destination: [32]byte{1}}
		p := &pagePeer{b: b}
		parent := ""
		for i := 0; i < 1025; i++ {
			e := scopedEnvelope(fmt.Sprintf("packet-%05d", i))
			id, err := CommitID(format, parent, e)
			if err != nil {
				t.Fatal(err)
			}
			p.line = append(p.line, Entry{id, parent, e})
			parent = id
		}
		ctx := t.Context()
		checked := 0
		c := Client{Binding: b, Transport: p, Verify: func(_ context.Context, _ Binding, line []Entry) error {
			checked++
			if p.wrong == "bad signature" {
				return ErrInvalid
			}
			if line[len(line)-1].ID != parent {
				return ErrInvalid
			}
			return nil
		}}
		got, err := c.ObserveScoped(ctx, p.line[0].ID, nil)
		if err != nil || !got.Matches(p.line) || checked != 1 || p.queries != 17 {
			t.Fatal("full walk", err, p.queries)
		}
		e := p.line[921]
		previous, err := tipBase(b, e)
		if err != nil {
			t.Fatal(err)
		}
		sealed := previous.TipFrames()
		previous, err = RestoreTip(ctx, b, e.ID, sealed)
		if err != nil {
			t.Fatal(err)
		}
		p.queries = 0
		got, err = c.ObserveScoped(ctx, e.ID, previous)
		if err != nil || p.queries != 2 || !got.Matches(p.line[921:]) || got.Tip() != parent {
			t.Fatal("paged increment", err)
		}
		for _, failure := range []string{"extra", "missing", "wrong cursor", "interrupt", "altered", "moved", "bad signature", "wrong floor", "scratch"} {
			p.probes, p.queries, p.wrong = 0, 0, failure
			call, floor := ctx, e.ID
			if failure == "wrong floor" {
				floor = p.line[0].ID
			}
			if failure == "scratch" {
				call = WithPageStorage(ctx, func([]Entry) error { return ErrLimit })
			}
			rejected, err := c.ObserveScoped(call, floor, previous)
			if err == nil || rejected != nil || previous.Tip() != e.ID || failure == "scratch" && !errors.Is(err, ErrLimit) {
				t.Fatal("partial acceptance", failure, err)
			}
		}
	}
}
