//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package clonejournal

import (
	"context"
	"testing"
)

func TestDispatchSamplesAfterPersistence(t *testing.T) {
	ctx := t.Context()
	for _, pair := range []bool{false, true} {
		j := fixture(t, true)
		var s State
		var err error
		if pair {
			s = prepared(t, j)
			if _, err := j.RecheckDispatch(ctx, s.Generation, true); err != ErrBlocked {
				t.Fatal("unexposed pair passed")
			}
			s, err = j.Expose(ctx, s.Generation, compare)
		} else {
			c, _ := intents(j.Pin)
			s, err = j.PrepareCreation(ctx, bootstrap(t, j).Generation, c)
		}
		must(t, err)
		_, err = j.RecheckDispatch(ctx, s.Generation, !pair)
		want(t, err, ErrBlocked)
		s, err = j.RecheckDispatch(ctx, s.Generation, pair)
		must(t, err)
		before := s
		boundary := s.Creation.Authorization.Deadline
		if pair {
			boundary = s.Exposure.Expires
		}
		j.Now = func(context.Context) (int64, error) {
			if j.Anchor.(*slot).seal.Generation == before.Generation {
				return 110, nil
			}
			return boundary, nil
		}
		_, err = j.RecheckDispatch(ctx, s.Generation, pair)
		want(t, err, ErrTime)
		after := read(t, j)
		if after.TimeFloor != boundary || after.Creation.Attempt != before.Creation.Attempt ||
			after.ExposedAt != before.ExposedAt || after.Exposure != before.Exposure {
			t.Fatal("deadline or exposure lost")
		}
		j.Now = func(context.Context) (int64, error) { return boundary - 1, nil }
		_, err = j.RecheckDispatch(ctx, after.Generation, pair)
		want(t, err, ErrTime)
	}
}
