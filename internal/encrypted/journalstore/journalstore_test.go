//go:build darwin && arm64 && !ios

package journalstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
)

var privateFailure = errors.New("sensitive provider detail")

// This synthetic owner survives discarding every local store and journal.
type owner struct {
	mu            sync.Mutex
	current       seal
	lost          bool
	onLoad        func()
	before, after func() error
}

func (a *owner) Load(ctx context.Context) (seal, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.onLoad != nil {
		a.onLoad()
	}
	if a.lost || ctx.Err() != nil {
		return seal{}, privateFailure
	}
	return a.current, nil
}

func (a *owner) CompareAndSwap(ctx context.Context, old, next seal) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lost || ctx.Err() != nil || old != a.current || next.Generation != old.Generation+1 ||
		a.before != nil && a.before() != nil {
		return privateFailure
	}
	a.current = next
	if a.after != nil {
		return a.after()
	}
	return nil
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func denied(t *testing.T, err error) {
	t.Helper()
	if err != unavailable {
		t.Fatal("expected a closed failure without private diagnostics")
	}
}

func privateDir(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	dir := filepath.Join(root, "journal")
	must(t, os.Mkdir(dir, 0700))
	return dir
}

func openData(t *testing.T, dir string, a *owner) datajournal.Store {
	t.Helper()
	s, _, err := Data(dir, a)
	must(t, err)
	return s
}

func blocked(t *testing.T, dir string, a *owner) {
	t.Helper()
	s, reader, err := Data(dir, a)
	denied(t, err)
	if s != nil || reader != nil {
		t.Fatal("returned capabilities on failed open")
	}
}

func key(n uint64, b []byte) seal { return seal{Generation: n, Digest: sha256.Sum256(b)} }

func swap(ctx context.Context, s datajournal.Store, old seal, b []byte) error {
	return s.CompareAndSwap(ctx, datajournal.Seal(old), datajournal.Seal(key(old.Generation+1, b)), b)
}

func TestImmutableImages(t *testing.T) {
	dir, ctx := privateDir(t), t.Context()
	a, err := Admin(dir)
	must(t, err)
	first, other := []byte("first"), []byte("other")
	k := key(1, first)
	must(t, a.Put(ctx, k, first))
	first[0] = 'x'
	must(t, a.Put(ctx, k, []byte("first")))
	must(t, a.Put(ctx, key(1, other), other))
	denied(t, a.Put(ctx, k, other))
	denied(t, a.Put(ctx, key(0, other), other))
	denied(t, a.Put(ctx, key(2, nil), nil))
	_, err = a.Get(ctx, key(2, other))
	denied(t, err)
	got, err := a.Get(ctx, k)
	must(t, err)
	got[0] = 'z'
	reopened, err := Admin(dir)
	must(t, err)
	got, err = reopened.Get(ctx, k)
	must(t, err)
	if string(got) != "first" {
		t.Fatal("aliased or replaced immutable image")
	}
	blocked(t, dir, &owner{current: k})
}

func TestDataCASAndAnchor(t *testing.T) {
	dir, ctx, a := privateDir(t), t.Context(), new(owner)
	s, reader, err := Data(dir, a)
	must(t, err)
	initial, err := s.Load(ctx)
	must(t, err)
	if initial != nil {
		t.Fatal("nonempty virgin store")
	}
	b := []byte("first")
	first := key(1, b)
	for _, invalid := range []seal{key(0, b), key(2, b), key(1, nil), {Generation: 1}} {
		denied(t, s.CompareAndSwap(ctx, datajournal.Seal{}, datajournal.Seal(invalid), b))
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	denied(t, swap(canceled, s, seal{}, b))
	denied(t, swap(ctx, s, seal{}, nil))
	must(t, swap(ctx, s, seal{}, b))
	b[0] = 'x'
	denied(t, swap(ctx, s, seal{}, b))
	denied(t, swap(ctx, s, key(1, b), b))
	raw, err := s.Load(ctx)
	must(t, err)
	raw[0] = 'z'
	raw, err = openData(t, dir, a).Load(ctx)
	must(t, err)
	got, err := reader.Load(ctx)
	must(t, err)
	if string(raw) != "first" || seal(got) != first {
		t.Fatal("unexpected data or external seal")
	}
	_, err = Admin(dir)
	denied(t, err)
	a.lost = true
	_, err = reader.Load(ctx)
	denied(t, err)
	_, err = s.Load(ctx)
	denied(t, err)
	denied(t, swap(ctx, s, first, b))
	blocked(t, dir, a)
	blocked(t, privateDir(t), nil)
	_, _, err = Data(dir, nil)
	denied(t, err)
	a.lost = false
	must(t, swap(ctx, s, first, b))
	for _, v := range []any{s, reader} {
		if strings.Contains(fmt.Sprintf("%+v %#v", v, v), dir) {
			t.Fatal("private path escaped")
		}
	}
	for _, malformed := range []seal{{}, first, {Generation: 2}, {Digest: first.Digest}} {
		blocked(t, dir, &owner{current: malformed})
	}
}

func TestCompetingDataWriters(t *testing.T) {
	dir, ctx, a := privateDir(t), t.Context(), new(owner)
	start := make(chan struct{})
	winners := make(chan []byte, 12)
	var wg sync.WaitGroup
	for i := range cap(winners) {
		s := openData(t, dir, a)
		wg.Go(func() {
			<-start
			b := []byte{byte(i)}
			if swap(ctx, s, seal{}, b) == nil {
				winners <- b
			}
		})
	}
	close(start)
	wg.Wait()
	if len(winners) != 1 {
		t.Fatal("expected exactly one successful writer")
	}
	raw, err := openData(t, dir, a).Load(ctx)
	must(t, err)
	if !bytes.Equal(raw, <-winners) || a.current != key(1, raw) {
		t.Fatal("winner missing after restart")
	}
}

func hash(label string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(label))) }

func checkpoint() evidence.Checkpoint {
	b := evidence.Binding{Channel: hash("channel")[:32], Root: hash("root"), Destination: hash("endpoint"),
		Ref: "refs/heads/outer", Inner: "sha1", Outer: "sha256"}
	return evidence.Checkpoint{Binding: b, Sequence: 3, Commit: hash("D1 commit"), Record: hash("D1"),
		Policy: hash("P1"), Revision: 1, Epoch: 1, Tip: hash("base")[:40]}
}

func TestAdminLostReplyAndRestore(t *testing.T) {
	dir, ctx, a := privateDir(t), t.Context(), new(owner)
	base := adminjournal.Baseline{
		Floor: checkpoint(), Audit: hash("audit"), Retired: []access.Retirement{}, Spent: []string{}, Discarded: []string{},
		Active: adminjournal.Policy{Epochs: []string{hash("epoch")}, Recovery: hash("custodian"), Expires: 1000,
			Members: []adminjournal.Member{{Recipient: hash("recipient"), Writer: hash("writer")}}},
	}
	open := func() adminjournal.Journal {
		img, err := Admin(dir)
		must(t, err)
		return adminjournal.Journal{Images: img, Anchor: a, Binding: base.Floor.Binding, Branch: "refs/heads/local",
			Now: func(context.Context) (int64, error) { return 100, nil }}
	}
	j := open()
	state, err := j.Create(ctx, base, func(context.Context, adminjournal.State, adminjournal.Baseline) error { return nil })
	must(t, err)
	prior := a.current
	// A complete losing candidate can coexist with the eventual winner.
	// Only the external CAS can select either image.
	verify := func(context.Context, adminjournal.State, adminjournal.Freeze) error { return nil }
	a.before = func() error { return privateFailure }
	loser := adminjournal.Freeze{ID: hash("lost")[:32], Scope: hash("other scope"), Parent: state.Floor}
	if _, err := j.Freeze(ctx, state.Generation, loser, verify); err != adminjournal.ErrStorage {
		t.Fatal("administrative CAS failure allowed success")
	}
	a.before = nil
	if got, err := open().Read(ctx); err != nil || got.Frozen() || got.Generation != prior.Generation {
		t.Fatal("unanchored candidate became authoritative")
	}
	freeze := adminjournal.Freeze{ID: hash("freeze")[:32], Scope: hash("scope"), Parent: state.Floor}
	a.after = func() error { return privateFailure }
	_, err = j.Freeze(ctx, state.Generation, freeze, verify)
	if err != adminjournal.ErrStorage {
		t.Fatal("lost CAS reply allowed success")
	}
	a.after = nil
	state, err = open().Read(ctx)
	must(t, err)
	if !state.Frozen() || len(state.Stops) != 1 || state.Stops[0].Freeze != freeze {
		t.Fatal("lost anchored freeze")
	}
	a.lost = true
	if _, err := open().Read(ctx); err == nil {
		t.Fatal("read without anchor")
	}
	a.lost = false
	// Neither the previous image nor the intact losing image at the same
	// generation may substitute for the missing, externally sealed one.
	must(t, os.Rename(filepath.Join(dir, nameOf(a.current)), dir+"-saved"))
	if _, err := open().Read(ctx); err == nil || a.current == prior {
		t.Fatal("restored journal lost freeze")
	}
}
