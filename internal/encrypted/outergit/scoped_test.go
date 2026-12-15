package outergit

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"testing"

	"github.com/ontopix/engram/internal/gitraw"
)

func scopedEnvelope(label string) Envelope {
	return Envelope{Kind: Data, Record: []byte(ScopedProfile + "\n" + label), Signature: bytes.Repeat([]byte{label[0]}, 64), Payloads: map[string][]byte{"parts/00000000": []byte("shared")}}
}

func TestScopedPrefixClosure(t *testing.T) {
	for _, format := range []gitraw.ObjectFormat{gitraw.SHA1, gitraw.SHA256} {
		t.Run(string(format), func(t *testing.T) {
			ctx := t.Context()
			b := Binding{Format: format, Ref: "refs/heads/main", Destination: [32]byte{1}}
			objects := make(objectSet)
			start, err := objects.build(format, "", scopedEnvelope("first"))
			if err != nil {
				t.Fatal(err)
			}
			first, err := extendScoped(ctx, b, nil, start, objects)
			if err != nil {
				t.Fatal(err)
			}
			frames, _ := first.Frames()
			base, err := RestoreScoped(ctx, b, start, frames)
			if err != nil || !base.Matches(first.Entries()) {
				t.Fatal("restore", err)
			}
			frames[len(frames)-2] ^= 1
			if _, err = RestoreScoped(ctx, b, start, frames); err == nil {
				t.Fatal("altered frames")
			}
			added := make(objectSet)
			next, err := added.build(format, start, scopedEnvelope("second"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = extendScoped(ctx, b, base, next, added); err == nil {
				t.Fatal("duplicated old blob")
			}
			for id := range objects {
				delete(added, id)
			}
			joined, err := extendScoped(ctx, b, base, next, added)
			if err != nil || !base.Matches(joined.line) || joined.Tip() != next || len(base.line) != 1 {
				t.Fatal("base or prefix changed", err)
			}
			bad := maps.Clone(added)
			if _, err = bad.put(format, gitraw.TypeBlob, []byte("unreferenced")); err != nil {
				t.Fatal(err)
			}
			if _, err = extendScoped(ctx, b, base, next, bad); err == nil {
				t.Fatal("unreachable suffix object")
			}
			delete(added, next)
			if _, err = extendScoped(ctx, b, base, next, added); err == nil {
				t.Fatal("missing suffix tip")
			}
			fork := make(objectSet)
			unrelated, err := fork.build(format, "", scopedEnvelope("unrelated"))
			if err != nil {
				t.Fatal(err)
			}
			for id := range objects {
				delete(fork, id)
			}
			if _, err = extendScoped(ctx, b, base, unrelated, fork); err == nil {
				t.Fatal("fork")
			}
		})
	}
}

type changedReadback struct {
	Transport
	old   *ScopedBase
	calls int
}

func (r *changedReadback) FetchScoped(ctx context.Context, b Binding, have *ScopedBase) (string, io.ReadCloser, error) {
	r.calls++
	if have != r.old {
		return "", nil, ErrInvalid
	}
	return have.Tip(), nil, nil
}

func TestScopedReadbackCannotUseCandidate(t *testing.T) {
	c, _ := fixture(t, gitraw.SHA1)
	c.Verify = func(context.Context, Binding, []Entry) error { return nil }
	prepare := func(context.Context, Update) error { return nil }
	_, base, err := c.PublishScoped(t.Context(), nil, scopedEnvelope("first"), prepare)
	if err != nil {
		t.Fatal(err)
	}
	stale := &changedReadback{Transport: c.Transport, old: base}
	c.Transport = stale
	ev, accepted, err := c.PublishScoped(t.Context(), base, scopedEnvelope("second"), prepare)
	if !errors.Is(err, ErrUncertain) || stale.calls != 1 || ev.Dispatch != TransferPossible || ev.ExactReadback || accepted != nil {
		t.Fatal("inexact readback", ev.Dispatch, err)
	}
}
