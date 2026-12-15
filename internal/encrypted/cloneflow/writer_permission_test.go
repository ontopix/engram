//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/bindinggate"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/decisionhold"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// The originating writer owns an audited genesis source and a creation
// receipt. Unlike a restored writer it has no installation receipt.
type sourcePermission struct {
	host      *incrementHost
	pin       bindinggate.Pin
	original  evidence.Checkpoint
	acquired  clonejournal.Journal
	decisions decisionhold.Journal
	grant     bindinggate.Request
	jump      bool
}

func (p *sourcePermission) Resolve(ctx context.Context, alias string) ([]bindinggate.Route, error) {
	cfg := p.host.f.cfg
	if alias != p.pin.Alias {
		return nil, ErrTrust
	}
	return []bindinggate.Route{{Binding: cfg.Binding, Identity: cfg.Identity, Fetch: cfg.Bare, Publish: cfg.Bare}}, ctx.Err()
}

func (p *sourcePermission) Now(ctx context.Context) (int64, error) {
	if p.jump {
		state, err := p.decisions.Data.Read(ctx)
		if err != nil {
			return 0, err
		}
		if state.Last().Phase == datajournal.Unknown {
			if p.host.peak == 0 {
				p.host.peak = time.Now().Unix() + 60
				p.host.clock = p.host.peak - 10
			}
			return p.host.peak, nil
		}
	}
	return p.host.Now(ctx)
}

func (p *sourcePermission) Authorize(ctx context.Context, c bindinggate.Check) error {
	if c.Pin != p.pin || p.host.pin != c.Pin.Target || p.acquired.Pin.Grant != p.host.f.author.Grant ||
		p.host.checkAdministration(ctx) != nil {
		return ErrTrust
	}
	s, err := p.acquired.Read(ctx)
	if err != nil || s.Observed.Head != p.original || s.RefreshRequired || s.Receiving ||
		len(s.Holds) != 0 || s.Pending.At != 0 || s.Conflict.Kind != "" || s.Observed.At == 0 {
		return ErrTrust
	}
	switch c.Step {
	case bindinggate.Enrollment:
		if c.Request == (bindinggate.Request{Tip: p.original.Tip}) {
			return ctx.Err()
		}
	case bindinggate.Issuance:
		if c.Request == p.grant && c.Request.Expires <= s.Observed.PolicyExpires {
			return ctx.Err()
		}
	case bindinggate.Use:
		q := p.host.request
		want := p.grant
		if want.Mode == bindinggate.Automatic && q.Authority.Automatic {
			want.Tip = q.Tip
		}
		if c.Request == want && q.Authority.Grant == want.ID && q.Authority.Expires == want.Expires &&
			q.Decision.ID == want.Decision && q.Tip == want.Tip {
			return ctx.Err()
		}
	}
	return ErrTrust
}

func bindSource(t *testing.T, w *incrementalWriter, host *incrementHost, published publication) *sourcePermission {
	t.Helper()
	head := published.release.Result
	if published.receipt == "" || published.audit == "" || head.Tip != published.creation.Tip ||
		head.Binding != host.pin.Binding || head != w.acquisition.Pin.Minimum {
		t.Fatal("source approval lacks authenticated genesis evidence")
	}
	checkClean(t, host.f.origin, head.Tip)
	pin := bindinggate.Pin{Profile: wire.Profile, Host: hash([]byte(nonce())), Alias: "source",
		Path: host.f.origin, Target: host.pin, Identity: host.f.cfg.Identity}
	p := &sourcePermission{host: host, pin: pin, original: head, acquired: w.acquisition, decisions: w.decisions}
	g := physicalGate(t, host.f.cfg, pin, p)
	must(t, g.Bind(t.Context(), head.Tip))
	w.permission = &g
	return p
}

func TestGuardedIncrementReplacedRef(t *testing.T) {
	exerciseIncrement(t, "sha1", "sha256", "guarded-replaced")
}

func TestGuardedIncrementReplacedAfterPreparation(t *testing.T) {
	exerciseIncrement(t, "sha256", "sha1", "guarded-dispatch")
}

// Only in the disposable, locked synthetic checkout. Keep the name and
// every byte while substituting the loose reference's physical identity.
func replaceGuardedRef(t *testing.T, h *incrementHost, tip string) {
	t.Helper()
	ref := filepath.Join(h.f.origin, ".git", h.pin.Branch)
	content, err := os.ReadFile(ref)
	must(t, err)
	if string(content) != tip+"\n" {
		t.Fatal("unexpected ref before replacement")
	}
	tmp, err := os.CreateTemp(filepath.Dir(ref), ".replacement-")
	must(t, err)
	_, err = tmp.Write(content)
	must(t, err)
	must(t, tmp.Close())
	must(t, os.Rename(tmp.Name(), ref))
	checkClean(t, h.f.origin, tip)
}

func TestAutomaticGateClockRegression(t *testing.T) {
	exerciseIncrement(t, "sha1", "sha256", "automatic-clock")
}

func automaticClock(t *testing.T, w *incrementalWriter, host *incrementHost, tx *lostDataReply, published publication) {
	t.Helper()
	ctx, j := t.Context(), w.decisions
	p := bindSource(t, w, host, published)
	p.jump = true
	p.grant = bindinggate.Request{ID: hash([]byte(nonce())), Mode: bindinggate.Automatic, Action: bindinggate.Synchronize,
		Tip: p.original.Tip, Expires: host.f.expires - 65}
	must(t, w.permission.Grant(ctx, p.grant))
	host.automaticGrant = p.grant.ID
	tip := incrementSource(t, host.f, "Synthetic post-commit clock sample")
	req, export := host.authorize(t, w, p.original, tip)
	before, err := j.Data.Read(ctx)
	must(t, err)
	state, draft, err := w.prepare(ctx, before.Generation, req, export)
	must(t, err)
	report, err := w.handoff(ctx, state, draft, tx, hash([]byte(nonce())))
	if !errors.Is(err, outergit.ErrBlocked) || report.Dispatch != outergit.BeforeHandoff ||
		tx.calls != 0 || host.peak == 0 || host.clock != host.peak-10 {
		t.Fatalf("mismatched final clock reached automatic transfer: %v", err)
	}
	stored, err := j.Data.Read(ctx)
	must(t, err)
	if stored.TimeFloor != host.peak || stored.Last().Phase != datajournal.Unknown || stored.Last().Request != req {
		t.Fatal("lost the maximum gate time or the unknown attempt")
	}
	must(t, w.reader.CheckHead(ctx, p.original))
	checkClean(t, host.f.origin, tip.String())
}
