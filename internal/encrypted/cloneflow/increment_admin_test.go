//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"crypto/ed25519"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/journalstore"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// Bootstrap the separate administrative slot only from the completely
// verified genesis. The spent enrollment commitments follow the
// authority into this journal, including after a writer restart.
func incrementAdministration(t *testing.T, f *fixture, p publication) adminjournal.Journal {
	t.Helper()
	ctx := t.Context()
	images, err := journalstore.Admin(private(t))
	must(t, err)
	j := adminjournal.Journal{Binding: f.cfg.Binding, Branch: "refs/heads/local", Images: images, Anchor: &witness{}, Now: now}
	rec, err := f.publisher.age.Recipient(ctx, f.custodian)
	must(t, err)
	members := []adminjournal.Member{{Recipient: f.author.Grant.Recipient, Writer: hash(f.writer.Public().(ed25519.PublicKey))}, {Recipient: f.member.Grant.Recipient}}
	if f.additional != nil {
		members = append(members, adminjournal.Member{Recipient: f.additional.material.Grant.Recipient, Writer: hash(f.additional.signing.Public().(ed25519.PublicKey))})
	}
	slices.SortFunc(members, func(a, b adminjournal.Member) int { return strings.Compare(a.Recipient, b.Recipient) })
	active := adminjournal.Policy{Members: members, Recovery: hash([]byte(rec)), Epochs: []string{hash([]byte(p.epoch))}, Expires: f.expires}
	baseline := adminjournal.Baseline{Floor: p.release.Result, Active: active, Audit: p.audit, Spent: slices.Clone(f.spent), Discarded: []string{}, Retired: []access.Retirement{}}
	_, err = j.Create(ctx, baseline, func(ctx context.Context, s adminjournal.State, b adminjournal.Baseline) error {
		inventory := []string{active.Recovery}
		for _, member := range members {
			inventory = append(inventory, member.Recipient)
		}
		slices.Sort(inventory)
		if !reflect.DeepEqual(baseline, b) || s.Generation != 0 || p.receipt == "" || len(b.Spent) != len(inventory) ||
			b.Active.Epochs[0] != p.creation.EpochFingerprint || b.Floor.Tip != p.creation.Tip ||
			!slices.Equal(inventory, p.creation.Recipients) {
			return ErrTrust
		}
		return f.publisher.CheckHead(ctx, b.Floor)
	})
	must(t, err)
	return j
}

func (h *incrementHost) checkAdministration(ctx context.Context) error {
	s, err := h.administration.Read(ctx)
	at := time.Now().Unix()
	if len(h.f.writer) != ed25519.PrivateKeySize {
		return ErrTrust
	}
	expected := adminjournal.Member{Recipient: h.f.author.Grant.Recipient, Writer: hash(h.f.writer.Public().(ed25519.PublicKey))}
	if err != nil || s.Frozen() || s.TimeFloor > at || s.Active.Expires <= at || !slices.Contains(s.Active.Members, expected) ||
		s.Floor.Binding != h.pin.Binding || h.administration.Branch != h.pin.Branch || !slices.Equal(s.Retired, h.f.author.Retired) {
		return ErrTrust
	}
	return nil
}

// An independent administrative action freezes writers during the final
// transport preparation. No update is authorized by the existence of A.
type withdrawDuringStaging struct {
	outergit.Transport
	host   *incrementHost
	frozen bool
}

func (x *withdrawDuringStaging) Advertise(ctx context.Context, b outergit.Binding) (outergit.Advertisement, error) {
	if !x.frozen {
		j := x.host.administration
		s, e := j.Read(ctx)
		if e != nil {
			return outergit.Advertisement{}, e
		}
		f := adminjournal.Freeze{ID: nonce(), Scope: hash([]byte("retire writer " + x.host.request.Authority.Writer)), Parent: s.Floor}
		after, e := j.Freeze(ctx, s.Generation, f, func(ctx context.Context, prior adminjournal.State, want adminjournal.Freeze) error {
			if want != f || prior.Frozen() || prior.Floor != f.Parent {
				return ErrTrust
			}
			return ctx.Err()
		})
		if e != nil || !after.Frozen() {
			return outergit.Advertisement{}, ErrTrust
		}
		x.frozen = true
	}
	return x.Transport.Advertise(ctx, b)
}

func checkUnsettledFreeze(t *testing.T, h *incrementHost, log datajournal.Journal) {
	t.Helper()
	j := h.administration
	ctx := t.Context()
	s, e := j.Read(ctx)
	must(t, e)
	if !s.Frozen() || len(s.Stops) != 1 {
		t.Fatal("missing administrative freeze")
	}
	p := adminjournal.Pause{Freeze: s.Stops[0].Freeze.ID, Head: s.Floor, Writers: hash([]byte("writer inventory")),
		Transfers: hash([]byte("transfer inventory")), Fence: hash([]byte("pause")), Audit: s.Audit}
	checked := false
	_, e = j.Pause(ctx, s.Generation, p, func(ctx context.Context, prior adminjournal.State, want adminjournal.Pause) error {
		data, err := log.Read(ctx)
		checked = err == nil && data.Last().Pending() && prior.Frozen() && want == p
		if err != nil || data.Last().Pending() {
			return ErrTrust
		}
		return nil
	})
	if !checked || e == nil {
		t.Fatal("unsettled transfer allowed a key change")
	}
	s, e = j.Read(ctx)
	must(t, e)
	if !s.Frozen() || s.Stops[0].PausedAt != 0 {
		t.Fatal("unresolved transfer lost writer freeze")
	}
}

// Retain a real A2 on a distinct synthetic acquisition journal. A writer
// must not start a fresh read to try to clear this unresolved obligation.
func checkPendingDataPreflight(t *testing.T, w incrementalWriter, p publication, s datajournal.State, req datajournal.Request) {
	t.Helper()
	ctx := t.Context()
	h := w.decisions.Data.Host.(*incrementHost)
	f := h.f
	j, _, _ := inviteIncrement(t, f, w.reader, p.release.Result, p.receipt, f.origin, h.pin.Branch, f.author)
	state, e := j.Read(ctx)
	must(t, e)
	state, _, e = w.reader.Receive(ctx, j, state.Generation, f.author, nil)
	must(t, e)
	line := pendingVector(t, f, p, p.entries[2])
	_, err := j.Receive(ctx, state.Generation, func(ctx context.Context, floor wire.RestrictiveFloor, k clonejournal.Keep) (clonejournal.Audit, error) {
		recv, err := w.reader.profile.NewReceiver(ctx, w.reader.wirePin(), limits(), floor)
		if err != nil {
			return clonejournal.Audit{}, err
		}
		step := inbound{receiver: recv, keep: k, floor: floor.Sequence, cursor: floor.Sequence}
		for _, entry := range line {
			if e := step.step(ctx, entry); e != nil {
				return clonejournal.Audit{}, e
			}
		}
		return clonejournal.Audit{}, ErrTrust
	})
	if err == nil {
		t.Fatal("simulated failure did not retain A2")
	}
	before, e := j.Read(ctx)
	must(t, e)
	if len(before.Holds) != 1 || before.Holds[0].Kind != wire.Authorize {
		t.Fatal("missing A2 hold")
	}
	w.acquisition = j
	_, _, err = w.prepare(ctx, s.Generation, req, func(context.Context, evidence.Checkpoint) (*bundle.Verified, error) {
		t.Fatal("pending authorizations cannot trigger export")
		return nil, ErrTrust
	})
	if err != ErrTrust {
		t.Fatal("pending authorization did not block local preflight")
	}
	after, e := j.Read(ctx)
	must(t, e)
	if after.Generation != before.Generation || !after.RefreshRequired {
		t.Fatal("preflight tried to clear A2")
	}
}
