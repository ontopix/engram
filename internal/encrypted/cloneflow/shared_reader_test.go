//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bindinggate"
	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/journalstore"
	"github.com/ontopix/engram/internal/encrypted/labsign"
	"github.com/ontopix/engram/internal/encrypted/sharedview"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
)

// Each synthetic installation has exactly one approved action and one
// independently pinned route. Refresh grants cannot authorize a writer.
type installedHost struct {
	pin      bindinggate.Pin
	route    bindinggate.Route
	request  bindinggate.Request
	log      clonejournal.Journal
	receipt  clonejournal.Installation
	accepted string // independently checked direct child for automatic use
}

func (h *installedHost) Now(ctx context.Context) (int64, error) { return h.log.Now(ctx) }

func (h *installedHost) Resolve(ctx context.Context, alias string) ([]bindinggate.Route, error) {
	if alias != h.pin.Alias {
		return nil, ErrTrust
	}
	return []bindinggate.Route{h.route}, ctx.Err()
}

func (h *installedHost) Authorize(ctx context.Context, check bindinggate.Check) error {
	if check.Pin != h.pin {
		return ErrTrust
	}
	var want bindinggate.Request
	switch check.Step {
	case bindinggate.Revocation:
		if check.Request == (bindinggate.Request{ID: h.request.ID}) {
			return ctx.Err()
		}
		return ErrTrust
	case bindinggate.Enrollment:
		want.Tip = h.receipt.Head.Tip
	case bindinggate.Issuance, bindinggate.Use:
		want = h.request
		if check.Step == bindinggate.Use && want.Mode == bindinggate.Automatic {
			if h.accepted == "" {
				return ErrTrust
			}
			want.Tip = h.accepted
		}
	default:
		return ErrTrust
	}
	reader := h.log.Pin.Grant.Access == "reader" && h.request.Mode == bindinggate.Manual && h.request.Action == bindinggate.Refresh
	writer := h.log.Pin.Grant.Access == "writer" && h.request.Mode == bindinggate.Automatic && h.request.Action == bindinggate.Synchronize
	reacquire := reader && check.Step == bindinggate.Use
	s, err := h.log.Read(ctx)
	if err != nil || check.Request != want || s.Installation != h.receipt || s.Installation.CompletedAt == 0 ||
		s.RefreshRequired && !reacquire || s.Receiving || len(s.Holds) != 0 || s.Pending.At != 0 || s.Conflict.Kind != "" ||
		(!reader && !writer) || s.Observed.Head.Binding != h.pin.Target.Binding {
		return ErrTrust
	}
	at, err := h.Now(ctx)
	if err != nil || at < s.TimeFloor || at >= s.Observed.PolicyExpires {
		return ErrTrust
	}
	return ctx.Err()
}

func bindInstalled(t *testing.T, cfg Config, j clonejournal.Journal, dest string, request bindinggate.Request) (*installedHost, bindinggate.Gate) {
	t.Helper()
	ctx := t.Context()
	before, err := j.Read(ctx)
	must(t, err)
	if before.Installation.Head != before.Observed.Head || request.Tip != before.Installation.Head.Tip || j.Pin.Binding != cfg.Binding {
		t.Fatal("enrollment requires the exact installed observation")
	}
	pin := bindinggate.Pin{Profile: wire.Profile, Host: hash([]byte(nonce())), Alias: "shared", Path: dest, Identity: cfg.Identity,
		Target: datajournal.Pin{Binding: j.Pin.Binding, Checkout: j.Pin.Checkout, Branch: j.Pin.Branch}}
	h := &installedHost{pin: pin, request: request, log: j, receipt: before.Installation,
		route: bindinggate.Route{Binding: cfg.Binding, Identity: cfg.Identity, Fetch: cfg.Bare, Publish: cfg.Bare}}
	gate := physicalGate(t, cfg, pin, h)
	must(t, gate.Bind(ctx, request.Tip))
	return h, gate
}

func physicalGate(t *testing.T, cfg Config, pin bindinggate.Pin, h bindinggate.Host) bindinggate.Gate {
	t.Helper()
	store, anchor, err := journalstore.Data(private(t), &witness{})
	must(t, err)
	return bindinggate.Gate{Host: h, Pin: pin, Store: store, Anchor: anchor, Provider: func(ctx context.Context, p bindinggate.Pin) error {
		if p != pin || hash(cfg.Root) != p.Target.Root {
			return ErrTrust
		}
		if _, e := labsign.NewNative(ctx, cfg.Root, cfg.PointHelper, cfg.PointPin, 3*time.Second); e != nil {
			return e
		}
		_, e := ageprovider.Open(ctx, cfg.AgeDir)
		return e
	}}
}

// The reader still has D2 installed when D3 has already been published.
// Hold the same local lock through enrollment, refresh and export. The
// underlying E6 test separately exercises the later fast-forward.
func refreshInstalledReader(t *testing.T, cfg Config, reader *Reader, j clonejournal.Journal, key Material,
	dest string, prior Result, next evidence.Checkpoint, marker string) (clonejournal.State, Result, *auditTrail) {
	t.Helper()
	ctx := t.Context()
	lock, err := os.Open(dest)
	must(t, err)
	defer lock.Close()
	must(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	before, err := j.Read(ctx)
	must(t, err)
	if !exactObservation(before, prior) || before.Installation.Head != prior.Checkpoint || before.Installation.CompletedAt == 0 ||
		j.Pin.Binding != cfg.Binding || j.Pin.Grant != key.Grant || cfg.Identity != reader.identity {
		t.Fatal("missing installed reader evidence")
	}
	request := bindinggate.Request{ID: hash([]byte(nonce())), Mode: bindinggate.Manual, Action: bindinggate.Refresh,
		Expires: prior.Expires - 60, Tip: prior.Checkpoint.Tip}
	h, gate := bindInstalled(t, cfg, j, dest, request)
	exportPath := filepath.Join(private(t), "approved-snapshot")
	exportID, err := checkout.DestinationID(exportPath)
	must(t, err)
	allowExport := false
	authorize := func(ctx context.Context, r sharedview.Request) (sharedview.Approval, error) {
		var deny sharedview.Approval
		if r.Pin != j.Pin || r.Observed.Head.Binding != cfg.Binding || r.Generation < before.Generation {
			return deny, ErrTrust
		}
		switch r.Action {
		case sharedview.Observe:
			if err := gate.Preflight(ctx, request); err != nil {
				return deny, err
			}
		case sharedview.Export:
			if !allowExport || r.Destination != exportPath || r.DestinationID != exportID || r.Observed.Head != next {
				return deny, ErrTrust
			}
		case sharedview.Read, sharedview.Inspect:
		default:
			return deny, ErrTrust
		}
		local, e := managedread.Open(ctx, dest)
		if e != nil {
			return deny, ErrTrust
		}
		status, e := local.Status(ctx)
		if e != nil || status.Accepted.Ref == nil || *status.Accepted.Ref != j.Pin.Branch ||
			status.Accepted.Commit == nil || *status.Accepted.Commit != request.Tip || status.Upstream != nil {
			return deny, ErrTrust
		}
		tip, e := gitraw.ParseOID(gitraw.ObjectFormat(j.Pin.Inner), *status.Accepted.Commit)
		return sharedview.Approval{Expires: request.Expires, LocalTip: tip}, e
	}
	views := sharedview.New(j, authorize)
	old, err := views.Offline(ctx, sharedview.Received(prior))
	must(t, err)
	const note = "topics/why-files.md"
	file, err := old.ReadFile(ctx, note)
	must(t, err)
	if file.ReadCommit != request.Tip || bytes.Contains(file.Data, []byte(marker)) || old.Report().Freshness != "" {
		t.Fatal("offline answer claimed the new remote update")
	}
	var trail *auditTrail
	var read Result
	var calls int
	acquire := func(ctx context.Context, log clonejournal.Journal, generation uint64) (clonejournal.State, sharedview.Received, error) {
		calls++
		var s clonejournal.State
		var e error
		s, read, e = reader.receive(ctx, log, generation, key, nil, &trail)
		return s, sharedview.Received(read), e
	}
	refused := func() {
		if _, e := views.Refresh(ctx, acquire); !errors.Is(e, sharedview.ErrDenied) || sharedview.Public(e) != "access-denied" {
			t.Fatal("refresh without live permission")
		}
	}
	refused()
	must(t, gate.Grant(ctx, request))
	originalRoute := h.route
	h.route.Publish += "-changed"
	refused()
	h.route = originalRoute
	if calls != 0 {
		t.Fatal("absent or redirected permission reached the transport")
	}
	// Interrupt the first scan before it can authenticate any new
	// restriction. Only a separate, authorized refresh may recover.
	interrupted := *reader
	interrupted.bare = filepath.Join(private(t), "unavailable")
	_, err = views.Refresh(ctx, func(ctx context.Context, log clonejournal.Journal, generation uint64) (clonejournal.State, sharedview.Received, error) {
		s, result, e := interrupted.Receive(ctx, log, generation, key, nil)
		return s, sharedview.Received(result), e
	})
	if !errors.Is(err, sharedview.ErrRefresh) {
		t.Fatal("failed acquisition did not require a new observation")
	}
	failed, err := j.Read(ctx)
	must(t, err)
	if !failed.RefreshRequired || failed.Receiving || len(failed.Holds) != 0 || failed.Observed != before.Observed ||
		failed.Installation != before.Installation || failed.Generation <= before.Generation {
		t.Fatal("failed scan advanced observation or lost the prior checkpoint")
	}
	if _, e := views.Offline(ctx, sharedview.Received(prior)); !errors.Is(e, sharedview.ErrRefresh) {
		t.Fatal("previous view bypassed the refresh requirement")
	}
	fresh, err := views.Refresh(ctx, acquire)
	must(t, err)
	report := fresh.Report()
	if calls != 1 || report.Observed != next || report.Integrated != prior.Checkpoint || report.LocalTip != request.Tip ||
		report.ReadCommit != next.Tip || report.Freshness != "continuity" || report.Publication != "confirmed" {
		t.Fatal("refresh conflated observation, installation and publication")
	}
	status, err := views.Status(ctx)
	must(t, err)
	if status.Observed != next || status.Integrated != prior.Checkpoint || status.ReadCommit != "" || status.Freshness != "" {
		t.Fatal("inspection claimed an implicit read or integration")
	}
	if _, e := old.ReadFile(ctx, note); !errors.Is(e, sharedview.ErrState) {
		t.Fatal("old handle survived a change of generation")
	}
	updated, err := fresh.ReadFile(ctx, note)
	must(t, err)
	if updated.ReadCommit != next.Tip || !bytes.Contains(updated.Data, []byte(marker)) || file.SnapshotID == updated.SnapshotID {
		t.Fatal("fresh view did not read the new authenticated tree")
	}
	if e := fresh.Export(ctx, exportPath); !errors.Is(e, sharedview.ErrDenied) {
		t.Fatal("read access permitted a filesystem export")
	}
	if _, e := os.Lstat(exportPath); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("denied export created a destination")
	}
	allowExport = true
	must(t, fresh.Export(ctx, exportPath))
	released, err := os.ReadFile(filepath.Join(exportPath, note))
	must(t, err)
	if !bytes.Equal(released, updated.Data) || !errors.Is(fresh.Export(ctx, exportPath), sharedview.ErrExport) {
		t.Fatal("snapshot export changed bytes or replaced an existing destination")
	}
	must(t, gate.Revoke(ctx, request.ID))
	refused()
	final, err := j.Read(ctx)
	must(t, err)
	if calls != 1 || final.Generation != report.Generation || final.Installation != before.Installation {
		t.Fatal("revocation or offline work caused another receive or installation")
	}
	return final, read, trail
}
