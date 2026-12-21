package bundle

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/gitraw"
)

func TestHistoryStorageLimits(t *testing.T) {
	l := ScopedLimits()
	space := uint64(3 * l.ExpandedBytes)
	ctx := WithHistoryStorage(t.Context(), space, 2<<30, bytesView)
	got := HistoryCapacity(ctx, l)
	if got.Objects <= l.Objects || got.Bytes != int64(space) {
		t.Fatal("history capacity", got)
	}
	strict := l
	strict.ExpandedBytes--
	if HistoryCapacity(ctx, strict).Bytes != strict.ExpandedBytes || HistoryCapacity(t.Context(), l).Objects != l.Objects {
		t.Fatal("explicit or lab limit weakened")
	}
	s := storage(ctx, l)
	s.budget = HistoryBudget{Objects: 2, Bytes: historyWindow + 2}
	all := make(objects)
	seg := segment{store: s}
	put := func(c string, data []byte) error {
		id, err := gitraw.ParseOID(gitraw.SHA1, strings.Repeat(c, 40))
		check(t, err)
		obj := gitraw.Object{OID: id, Type: gitraw.TypeBlob, Data: data}
		all[id] = obj
		return seg.add(all, obj)
	}
	check(t, put("a", make([]byte, historyWindow)))
	b := []byte("OK")
	check(t, put("b", b))
	check(t, seg.flush(all))
	clear(b)
	check(t, put("b", []byte("OK")))
	if put("b", []byte("no")) != ErrHistory || put("c", nil) != ErrLimit {
		t.Fatal("collision or count")
	}
	s.budget.Objects++
	if put("d", []byte("d")) != ErrLimit {
		t.Fatal("total bytes")
	}
}

func bytesView(b []byte) ([]byte, error) { return bytes.Clone(b), nil }

func TestRefuseChangedHistoryPage(t *testing.T) {
	id, err := gitraw.ParseOID(gitraw.SHA1, strings.Repeat("a", 40))
	check(t, err)
	all := objects{id: {OID: id, Type: gitraw.TypeBlob, Data: []byte("Y")}}
	for _, result := range []error{ErrCapability, nil} {
		s := &historyStorage{mapData: func([]byte) ([]byte, error) { return []byte("N"), result }, stored: make(objects)}
		seg := segment{store: s, ids: []gitraw.OID{id}, size: 1}
		if err := seg.flush(all); err == nil || len(s.stored) != 0 || string(all[id].Data) != "Y" {
			t.Fatal("accepted bad view")
		}
	}
}

func TestOnlyReuseExactLocalDatabase(t *testing.T) {
	for _, format := range []gitraw.ObjectFormat{gitraw.SHA1, gitraw.SHA256} {
		t.Run(string(format), func(t *testing.T) {
			c, f := codec(t), setup(t, format)
			c.Limits = ScopedLimits()
			ctx := WithHistoryStorage(t.Context(), 1<<30, 2<<30, bytesView)
			tip := f.head(t)
			out, err := c.Export(ctx, f.root, gitraw.OID{}, tip)
			check(t, err)
			one := roundTrip(t, c, out, nil)
			proof := one.Receipt()
			actual, err := c.Resume(ctx, f.root, proof, sourceBinding)
			check(t, err)
			prior := storage(ctx, c.Limits).local
			if prior == nil || !actual.objects.confirmedLocal(ctx, f.root) {
				t.Fatal("missing local evidence")
			}
			_, err = c.Resume(ctx, f.root, proof, sourceBinding)
			check(t, err)
			if storage(ctx, c.Limits).local != prior {
				t.Fatal("missed identical database")
			}
			if actual.objects.confirmedLocal(context.Background(), f.root) {
				t.Fatal("evidence escaped invocation")
			}
			bad := proof
			bad.Inventory = strings.Repeat("a", 64)
			if v, err := c.Resume(ctx, f.root, bad, sourceBinding); err == nil || v != nil {
				t.Fatal("ignored sealed inventory")
			}
			dir := filepath.Join(f.root, ".git", "objects")
			if err := os.WriteFile(filepath.Join(dir, "info", "alternates"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			if actual.objects.confirmedLocal(ctx, f.root) {
				t.Fatal("accepted ambiguous directory")
			}
			check(t, os.Remove(filepath.Join(dir, "info", "alternates")))
			path := filepath.Join(dir, tip.String()[:2], tip.String()[2:])
			raw, err := os.ReadFile(path)
			check(t, err)
			st, err := os.Stat(path)
			check(t, err)
			raw[len(raw)/2] ^= 1
			check(t, os.Chmod(path, 0600))
			check(t, os.WriteFile(path, raw, 0600))
			check(t, os.Chtimes(path, st.ModTime(), st.ModTime()))
			if actual.objects.confirmedLocal(ctx, f.root) {
				t.Fatal("timestamp-only check")
			}
			if v, err := c.Resume(ctx, f.root, proof, sourceBinding); err == nil || v != nil {
				t.Fatal("accepted damaged local history")
			}
		})
	}
}
