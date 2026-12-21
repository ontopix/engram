package outergit

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/gitraw"
)

var privateMarkers = []string{
	"fixture/path.md", "fixture body", "\x00\xffbinary fixture", "fixture-schema@v1",
	"fixture author", "fixture message", "0102030405060708090a0102030405060708090a",
	errPrivate.Error(),
}

func containsMarker(objects objectSet, markers ...string) bool {
	for _, o := range objects {
		for _, marker := range markers {
			if bytes.Contains(o.Data, []byte(marker)) {
				return true
			}
		}
	}
	return false
}

func TestPackInventoryAndSeparation(t *testing.T) {
	_, control := fixture(t, gitraw.SHA1)
	control.must(t, strings.Join(privateMarkers, "\n"), "hash-object", "-w", "--stdin")
	plain := control.all(t)
	for _, marker := range privateMarkers {
		if !containsMarker(plain, marker) {
			t.Fatal("scanner missed positive control")
		}
	}
	for _, format := range []gitraw.ObjectFormat{gitraw.SHA1, gitraw.SHA256} {
		t.Run(string(format), func(t *testing.T) {
			c, r := fixture(t, format)
			proposed := controls("one")
			a := create(t, c)
			if a.Expected != "" || !a.ExactReadback || a.PairAttempted() || a.Kind != Authorize {
				t.Fatal("unexpected authorization evidence")
			}
			first := r.inventory(t, 0)
			if len(first) != 4 || len(r.all(t)) != 4 ||
				containsMarker(first, string(proposed["keys.age"]), string(proposed["access.age"]), "package-one") {
				t.Fatal("authorization carried unrelated objects")
			}
			if got := r.must(t, "", "ls-tree", "-r", "--name-only", a.Tip); got != "record\nsignature\n" {
				t.Fatal("unexpected authorization paths")
			}
			p, d := pair(t, c, a.Tip)
			var intent Update
			start, err := c.Advance(t.Context(), a.Tip, func(_ context.Context, u Update) error {
				intent = u
				return nil
			}, p, d)
			if err != nil || len(r.packs) != 2 || intent != start.Update || !start.PairAttempted() || !start.ExactReadback {
				t.Fatalf("P1/D1 failed: %v", err)
			}
			if got := r.must(t, "", "ls-tree", "-r", "--name-only", start.Intermediate); got != "access.age\nkeys.age\nrecord\nsignature\n" {
				t.Fatal("unexpected policy paths")
			}
			if got := r.must(t, "", "ls-tree", "-r", "--name-only", start.Tip); got != "parts/00000000\nrecord\nsignature\n" {
				t.Fatal("unexpected data paths")
			}
			if s := r.inventory(t, 1); len(s) != 12 || s[start.Intermediate].Type != gitraw.TypeCommit || s[start.Tip].Type != gitraw.TypeCommit {
				t.Fatal("the pair must travel together")
			}
			next, err := c.Advance(t.Context(), start.Tip, allow, data(start.Tip, "two"))
			if err != nil || next.PairAttempted() || !next.ExactReadback || len(r.inventory(t, 2)) != 6 {
				t.Fatalf("single data child: %v", err)
			}
			a2, err := c.Advance(t.Context(), next.Tip, allow, signed(Authorize, next.Tip, controls("two")))
			if err != nil {
				t.Fatal(err)
			}
			s := r.inventory(t, 3)
			if len(s) != 4 || containsMarker(s, "directory-", "ring-", "package-") {
				t.Fatal("history or proposed material in A2")
			}
			p2, err := c.Advance(t.Context(), a2.Tip, allow, signed(Policy, a2.Tip, controls("two")))
			if err != nil || p2.PairAttempted() || len(r.inventory(t, 4)) != 6 {
				t.Fatalf("single policy child: %v", err)
			}
			if tip, err := c.Observe(t.Context(), a.Tip); err != nil || tip != p2.Tip {
				t.Fatalf("verified inclusion: %v", err)
			}
			all := r.all(t)
			if len(all) != 32 || containsMarker(all, privateMarkers...) {
				t.Fatal("unexpected receiver contents")
			}
			for i := range r.packs {
				for id := range r.inventory(t, i) {
					if _, ok := all[id]; !ok {
						t.Fatal("duplicate transmission or object missing")
					}
					delete(all, id)
				}
			}
			if len(all) != 0 {
				t.Fatal("unaccounted receiver objects")
			}
			if got := r.must(t, "", "for-each-ref", "--format=%(refname)"); got != c.Ref+"\n" {
				t.Fatal("extra refs")
			}
		})
	}
}

func requireFailure(t *testing.T, e Evidence, err, want error) {
	t.Helper()
	if !errors.Is(err, want) || strings.Contains(err.Error(), errPrivate.Error()) || e.ExactReadback {
		t.Fatalf("failure = %v, want %v", err, want)
	}
	if errors.Is(err, ErrUncertain) {
		if e.Dispatch != TransferPossible {
			t.Fatal("missing possible disclosure")
		}
	} else if e.Dispatch != BeforeHandoff || e.Local.CASAttempted {
		t.Fatal("unexpected handoff")
	}
}

func TestRejectInvalidAdvances(t *testing.T) {
	c, r := fixture(t, gitraw.SHA1)
	ctx := t.Context()
	a := create(t, c)
	p, d := pair(t, c, a.Tip)
	e, err := c.Create(ctx, signed(Authorize, "", controls("one")), allow)
	requireFailure(t, e, err, ErrChanged)
	for _, invalid := range [][]Envelope{{}, {p}, {d}, {d, p}, {p, p}, {p, d, d}, {signed(Authorize, a.Tip, controls("other"))}} {
		e, err := c.Advance(ctx, a.Tip, allow, invalid...)
		requireFailure(t, e, err, ErrInvalid)
	}
	for _, base := range []string{"", strings.Repeat("0", 40), a.Tip[:12], strings.ToUpper(a.Tip), a.Tip + "^"} {
		e, err := c.Advance(ctx, base, allow, p, d)
		requireFailure(t, e, err, ErrInvalid)
	}
	e, err = c.Advance(ctx, a.Tip, nil, p, d)
	requireFailure(t, e, err, ErrInvalid)
	e, err = c.Advance(ctx, a.Tip, func(context.Context, Update) error { return errPrivate }, p, d)
	requireFailure(t, e, err, ErrBlocked)
	if e.PairAttempted() || e.Intermediate == "" {
		t.Fatal("structural pair mistaken for a dispatched operation")
	}
	e, err = c.Advance(ctx, a.Tip, allow, signed(Policy, a.Tip, controls("substituted")), d)
	requireFailure(t, e, err, ErrUnverified)
	bad := data(a.Tip, "wrong-parent")
	e, err = c.Advance(ctx, a.Tip, allow, p, bad)
	requireFailure(t, e, err, ErrUnverified)
	wrongRole := d
	wrongRole.Signature = ed25519.Sign(syntheticSigner(Policy), d.Record)
	e, err = c.Advance(ctx, a.Tip, allow, p, wrongRole)
	requireFailure(t, e, err, ErrUnverified)
	if len(r.packs) != 1 || len(r.all(t)) != 4 {
		t.Fatal("blocked policy left staging")
	}
	g, err := c.Advance(ctx, a.Tip, allow, p, d)
	if err != nil {
		t.Fatal(err)
	}
	e, err = c.Advance(ctx, a.Tip, allow, p, d)
	requireFailure(t, e, err, ErrChanged)
	e, err = c.Advance(ctx, g.Tip, allow, p, d)
	requireFailure(t, e, err, ErrInvalid)
	e, err = c.Advance(ctx, g.Tip, allow, signed(Policy, g.Tip, controls("two")))
	requireFailure(t, e, err, ErrInvalid)
	a2, err := c.Advance(ctx, g.Tip, allow, signed(Authorize, g.Tip, controls("two")))
	if err != nil {
		t.Fatal(err)
	}
	e, err = c.Advance(ctx, a2.Tip, allow, data(a2.Tip, "two"))
	requireFailure(t, e, err, ErrInvalid)
	e, err = c.Advance(ctx, a2.Tip, allow, signed(Policy, a2.Tip, controls("one")))
	requireFailure(t, e, err, ErrUnverified)
	if len(r.packs) != 3 {
		t.Fatal("unexpected retries")
	}
}

func TestLostAcknowledgmentAndReconciliation(t *testing.T) {
	c, r := fixture(t, gitraw.SHA256)
	ctx := t.Context()
	r.afterUpdate = func(Update) error { return errPrivate }
	a, err := c.Create(ctx, signed(Authorize, "", controls("one")), allow)
	requireFailure(t, a, err, ErrUncertain)
	if !a.Local.Closed || !a.Local.CASAttempted || len(r.packs) != 1 || len(r.all(t)) != 4 {
		t.Fatal("lost A acknowledgment must not release policy")
	}
	if got, err := c.Observe(ctx, a.Tip); err != nil || got != a.Tip {
		t.Fatalf("A reconciliation: %v", err)
	}
	p, d := pair(t, c, a.Tip)
	u, err := c.Advance(ctx, a.Tip, allow, p, d)
	requireFailure(t, u, err, ErrUncertain)
	if !u.Local.Closed || !u.PairAttempted() || len(r.packs) != 2 {
		t.Fatal("lost pair evidence or automatic retry")
	}
	// A new controller can observe inclusion, but that cannot create evidence
	// that a single conditional operation was originally attempted.
	reopened := Client{c.Binding, r, verifyFixture}
	if got, err := reopened.Observe(ctx, u.Tip); err != nil || got != u.Tip || u.ExactReadback || len(r.packs) != 2 {
		t.Fatalf("pair reconciliation: %v", err)
	}
}

func TestRejectedReleaseRetainsObjectsAndExposure(t *testing.T) {
	c, r := fixture(t, gitraw.SHA1)
	ctx := t.Context()
	a := create(t, c)
	p, d := pair(t, c, a.Tip)
	marker := filepath.Join(t.TempDir(), "synthetic-exposure")
	before := func(_ context.Context, u Update) error {
		if u.Kind != Policy || u.Expected != a.Tip || u.Intermediate == "" {
			t.Fatal("missing intent fields")
		}
		f, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, writeErr := f.WriteString(u.Tip)
		return errors.Join(writeErr, f.Sync(), f.Close())
	}
	r.afterPack = func(u Update) error {
		saved, err := os.ReadFile(marker)
		if err != nil || string(saved) != u.Tip {
			t.Fatal("exposure marker was late")
		}
		return errPrivate
	}
	u, err := c.Advance(ctx, a.Tip, before, p, d)
	requireFailure(t, u, err, ErrUncertain)
	if !u.Local.Closed || u.PairAttempted() || len(r.packs) != 2 {
		t.Fatal("rejection before CAS is not non-delivery")
	}
	s := r.inventory(t, 1)
	if len(s) != 12 || containsMarker(s, privateMarkers...) || !containsMarker(s, "ring-one") || len(r.all(t)) != 16 {
		t.Fatal("unexpected rejected pack contents")
	}
	saved, err := os.ReadFile(marker)
	if err != nil || string(saved) != u.Tip {
		t.Fatal("exposure lost on reopen")
	}
	if got, err := c.Observe(ctx, a.Tip); err != nil || got != a.Tip {
		t.Fatalf("unchanged parent: %v", err)
	}
	if _, err := c.Observe(ctx, u.Tip); !errors.Is(err, ErrChanged) {
		t.Fatal("dangling candidate treated as included")
	}
}

func TestCancellationBeforeAndAfterHandoff(t *testing.T) {
	c, r := fixture(t, gitraw.SHA1)
	a := signed(Authorize, "", controls("one"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	e, err := c.Create(ctx, a, allow)
	requireFailure(t, e, err, context.Canceled)
	ctx, cancel = context.WithCancel(t.Context())
	e, err = c.Create(ctx, a, func(context.Context, Update) error { cancel(); return nil })
	requireFailure(t, e, err, context.Canceled)
	if len(r.packs) != 0 {
		t.Fatal("dispatch after cancellation")
	}
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	r.afterPack = func(Update) error { cancel(); return nil }
	e, err = c.Create(ctx, a, allow)
	requireFailure(t, e, err, ErrUncertain)
	if !errors.Is(err, context.Canceled) || e.Local.CASAttempted || len(r.packs) != 1 || len(r.inventory(t, 0)) != 4 {
		t.Fatal("missed cancellation after delivery")
	}
	// A dangling object alone suffices to make the destination non-empty.
	e, err = c.Create(t.Context(), a, allow)
	requireFailure(t, e, err, ErrChanged)
}
