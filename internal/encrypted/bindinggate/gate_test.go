//go:build darwin && arm64 && !ios

package bindinggate

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/localbare"
)

func TestExplicitAuthorityAndScope(t *testing.T) {
	ctx := t.Context()
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			f := newFixture(t, format)
			g, h := f.g, f.h
			before := snapshot(t, g.Pin.Path)
			h.deny = Enrollment
			denied(t, g.Bind(ctx, f.tip))
			h.deny = ""
			must(t, g.Bind(ctx, f.tip))
			denied(t, g.Bind(ctx, f.tip))
			for _, r := range []Request{
				f.request(Manual, Reuse), f.request(Manual, Refresh), f.request(Manual, Integrate),
				f.request(Manual, Publish), f.request(Manual, Synchronize),
				f.request(Automatic, Synchronize), f.request(Guarded, Publish), f.request(Guarded, Synchronize),
			} {
				denied(t, g.Preflight(ctx, r))
				h.deny = Issuance
				denied(t, g.Grant(ctx, r))
				denied(t, g.Preflight(ctx, r))
				h.deny = ""
				must(t, g.Grant(ctx, r))
				h.deny = Use
				denied(t, g.Preflight(ctx, r))
				h.deny = ""
				calls := h.checked
				must(t, g.Preflight(ctx, r))
				if h.last != (Check{g.Pin, Use, r}) || h.checked != calls+1 {
					t.Fatal("missing fresh checks")
				}
				h.failProvider = true
				if g.Preflight(ctx, r) != ErrCapability {
					t.Fatal("provider failure permitted")
				}
				h.failProvider = false
				cross := r
				cross.Mode = Automatic
				if cross.Mode == r.Mode {
					cross.Mode = Manual
				}
				denied(t, g.Preflight(ctx, cross))
				cross = r
				cross.Action = Refresh
				if cross.Action == r.Action {
					cross.Action = Integrate
				}
				denied(t, g.Preflight(ctx, cross))
				cross = r
				cross.Decision = hash("different")[:32]
				denied(t, g.Preflight(ctx, cross))
				cross = r
				cross.Expires++
				denied(t, g.Preflight(ctx, cross))
				h.deny = Revocation
				denied(t, g.Revoke(ctx, r.ID))
				must(t, g.Preflight(ctx, r))
				h.deny = ""
				must(t, g.Revoke(ctx, r.ID))
				denied(t, g.Preflight(ctx, r))
				denied(t, g.Grant(ctx, r))
			}
			if snapshot(t, g.Pin.Path) != before {
				t.Fatal("checkout changed")
			}
		})
	}
}

func TestRejectInvalidScopeAndMissingCapabilities(t *testing.T) {
	f := newFixture(t, "sha1")
	ctx := t.Context()
	g := f.g
	r := f.request(Automatic, Synchronize)
	denied(t, g.Grant(ctx, r))
	denied(t, g.Preflight(ctx, r))
	must(t, g.Bind(ctx, r.Tip))
	for _, edit := range []func(*Request){
		func(r *Request) { r.Mode = "plaintext" },
		func(r *Request) { r.Mode = "" },
		func(r *Request) { r.Action = "unknown" },
		func(r *Request) { r.Action = Publish },
		func(r *Request) { r.Mode = Guarded },
		func(r *Request) { r.Decision = hash("attempt")[:32] },
		func(r *Request) { r.Mode = Guarded; r.Action = Refresh; r.Decision = hash("attempt")[:32] },
		func(r *Request) { r.ID = strings.Repeat("0", 64) },
		func(r *Request) { r.Expires = 0 },
		func(r *Request) { r.Tip = "" }, func(r *Request) { r.Tip = hash("wrong")[:40] },
	} {
		bad := r
		edit(&bad)
		denied(t, g.Grant(ctx, bad))
	}
	must(t, g.Grant(ctx, r))
	for _, edit := range []func(*Gate){
		func(g *Gate) { g.Provider = nil }, func(g *Gate) { g.Host = nil },
		func(g *Gate) { g.Anchor = nil }, func(g *Gate) { g.Store = nil },
		func(g *Gate) { g.Host = (*host)(nil) },
		func(g *Gate) { g.Store = (*vault)(nil) },
		func(g *Gate) { g.Anchor = (*anchor)(nil) },
	} {
		bad := g
		edit(&bad)
		denied(t, bad.Preflight(ctx, r))
	}
	canceled, stop := context.WithCancel(ctx)
	stop()
	denied(t, g.Preflight(canceled, r))
}

func TestExactExternalBinding(t *testing.T) {
	f := newFixture(t, "sha256")
	r := f.enroll(t, Manual)
	for _, edit := range []func(*Pin){
		func(p *Pin) { p.Host = hash("another host") },
		func(p *Pin) { p.Alias = "renamed" },
		func(p *Pin) { p.Alias = "direct://location" },
		func(p *Pin) { p.Path += "/." },
		func(p *Pin) { p.Target.Checkout = hash("another checkout") },
		func(p *Pin) { p.Profile = "engram-encrypted-git/v1-draft.1" },
		func(p *Pin) { p.Profile = "plaintext" },
		func(p *Pin) { p.Target.Root = hash("replacement") },
		func(p *Pin) { p.Target.Channel = hash("replacement")[:32] },
		func(p *Pin) { p.Target.Outer = "sha1" },
		func(p *Pin) { p.Target.Inner = "sha1" },
		func(p *Pin) { p.Target.Branch = "refs/heads/sibling" },
		func(p *Pin) { p.Target.Ref = "refs/heads/sibling" },
		func(p *Pin) { p.Target.Destination = hash("new") },
		func(p *Pin) { p.Identity = localbare.Identity{1} },
	} {
		g := f.g
		edit(&g.Pin)
		denied(t, g.Preflight(t.Context(), r))
	}
	original := f.h.routes[0]
	f.h.during = func(Check) { f.h.routes[0].Publish += ".other" }
	denied(t, f.g.Preflight(t.Context(), r))
	f.h.during = nil
	for _, routes := range [][]Route{nil, {original, original}, {{}}} {
		f.h.routes = routes
		denied(t, f.g.Preflight(t.Context(), r))
	}
	for _, edit := range []func(*Route){
		func(v *Route) { v.Fetch += ".other" },
		func(v *Route) { v.Publish += ".other" },
		func(v *Route) { v.Fetch += ".other"; v.Publish = v.Fetch },
		func(v *Route) { v.Identity = localbare.Identity{2} },
		func(v *Route) { v.Binding.Ref = "refs/heads/changed" },
		func(v *Route) { v.Binding.Root = hash("alias rewrite") },
	} {
		route := original
		edit(&route)
		f.h.routes = []Route{route}
		denied(t, f.g.Preflight(t.Context(), r))
	}
}

func TestAutomaticAfterAcceptanceIsSeparate(t *testing.T) {
	f := newFixture(t, "sha1")
	ctx := t.Context()
	auto := f.enroll(t, Automatic)
	manual, guarded := f.request(Manual, Publish), f.request(Guarded, Publish)
	must(t, f.g.Grant(ctx, manual))
	must(t, f.g.Grant(ctx, guarded))
	f.h.failProvider = true
	path := f.g.Pin.Path
	must(t, os.WriteFile(filepath.Join(path, "note.md"), []byte("new local version"), 0600))
	next := commit(t, path)
	if next == auto.Tip {
		t.Fatal("no local acceptance")
	}
	before := snapshot(t, path)
	auto.Tip = next
	denied(t, f.g.Preflight(ctx, auto))
	if before != snapshot(t, path) || git(t, path, "rev-parse", "HEAD") != next {
		t.Fatal("provider failure affected acceptance")
	}
	f.h.failProvider = false
	denied(t, f.g.Preflight(ctx, manual))
	manual.Tip = next
	guarded.Tip = next
	denied(t, f.g.Preflight(ctx, manual))
	denied(t, f.g.Preflight(ctx, guarded))
	must(t, f.g.Preflight(ctx, auto))
}

func TestPrivateEvidenceAndDiagnostics(t *testing.T) {
	f := newFixture(t, "sha1")
	r := f.enroll(t, Guarded)
	f.h.failProvider = true
	got := f.g.Preflight(t.Context(), r)
	if got != ErrCapability {
		t.Fatal("provider failure escaped")
	}
	for _, v := range []any{f.g, f.g.Pin, f.h.routes[0], r, f.h.last} {
		if _, err := json.Marshal(v); err == nil {
			t.Fatal("private JSON escaped")
		}
		for _, raw := range []string{fmt.Sprint(v), fmt.Sprintf("%+v", v), fmt.Sprintf("%#v", v), got.Error()} {
			for _, secret := range []string{f.g.Pin.Path, r.Tip, r.Decision, f.h.routes[0].Fetch, privateErr.Error()} {
				if strings.Contains(raw, secret) {
					t.Fatal("private diagnostic")
				}
			}
		}
	}
}
