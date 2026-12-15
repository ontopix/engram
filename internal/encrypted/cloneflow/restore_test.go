//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/bindinggate"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/decisionhold"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/journalstore"
)

// Case V, draft.2 §7.1. A separate synthetic owner retains this fixed
// inventory by value, outside both the backup and the per-journal slots.
// The five seals cover full images, including clock floors and tombstones.
// They can detect absent obligations, never reconstruct or discharge them.
// Compare at quiescent boundaries under the lock. A production witness
// would also need protected updates through every legitimate transition.
type restoreInventory struct {
	pin   bindinggate.Pin
	head  evidence.Checkpoint
	tip   string
	seals [restoreRoles]clonejournal.Seal
}

func (l *restoreLab) inventory(ctx context.Context) (restoreInventory, error) {
	var zero restoreInventory
	w := &l.w
	observed, err := w.acquisition.Read(ctx)
	if err != nil {
		return zero, ErrTrust
	}
	admin, err := l.j.Read(ctx)
	if err != nil || admin.Floor != observed.Observed.Head {
		return zero, ErrTrust
	}
	data, err := w.decisions.Data.Read(ctx)
	if err != nil {
		return zero, ErrTrust
	}
	held, err := w.decisions.Read(ctx)
	if err != nil || held.DataGeneration > data.Generation {
		return zero, ErrTrust
	}
	g := w.permission
	if _, err := g.Store.Load(ctx); err != nil {
		return zero, ErrTrust
	}
	grants, err := g.Anchor.Load(ctx)
	if err != nil || !w.bound() || g.Pin.Target != w.decisions.Data.Pin || g.Pin.Target.Binding != l.j.Binding || g.Pin.Target.Branch != l.j.Branch {
		return zero, ErrTrust
	}
	inv := restoreInventory{pin: g.Pin, head: admin.Floor, tip: l.tip.String()}
	generations := [restoreRoles]uint64{observed.Generation, admin.Generation, data.Generation, held.Generation, grants.Generation}
	for i, slot := range l.slots {
		if slot == nil {
			return zero, ErrTrust
		}
		key, err := slot.Load(ctx)
		if err != nil || key.Generation == 0 || key.Generation != generations[i] || key.Digest == [32]byte{} {
			return zero, ErrTrust
		}
		inv.seals[i] = key
	}
	return inv, ctx.Err()
}

// Read and restore only the disposable fixture's five private directories.
// Keep the directory identities and both repositories intact. Move newer
// files aside so even immutable history and the marker match the backup.
type restoreFiles [restoreRoles]map[string][]byte

func (l *restoreLab) snapshot(t *testing.T) restoreFiles {
	t.Helper()
	var files restoreFiles
	for i, dir := range l.dirs {
		entries, err := os.ReadDir(dir)
		must(t, err)
		files[i] = make(map[string][]byte)
		for _, entry := range entries {
			info, err := entry.Info()
			must(t, err)
			if info.Mode() != 0600 || info.Size() <= 0 || info.Size() > 16<<20 {
				t.Fatal("unexpected backup entry")
			}
			b, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			must(t, err)
			files[i][entry.Name()] = b
		}
	}
	return files
}

func (l *restoreLab) restoreFiles(t *testing.T, backup restoreFiles) {
	t.Helper()
	for i, dir := range l.dirs {
		saved := private(t)
		entries, err := os.ReadDir(dir)
		must(t, err)
		for _, entry := range entries {
			must(t, os.Rename(filepath.Join(dir, entry.Name()), filepath.Join(saved, entry.Name())))
		}
		for name, b := range backup[i] {
			f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			must(t, err)
			_, err = f.Write(b)
			must(t, err)
			must(t, f.Close())
		}
	}
	if !reflect.DeepEqual(l.snapshot(t), backup) {
		t.Fatal("incomplete joint restore")
	}
}

func (l *restoreLab) rejectOldBytes(t *testing.T) {
	t.Helper()
	ctx, w := t.Context(), &l.w
	if _, err := w.acquisition.Read(ctx); !errors.Is(err, clonejournal.ErrState) {
		t.Fatalf("E4 accepted old state: %v", err)
	}
	if _, err := l.j.Read(ctx); !errors.Is(err, adminjournal.ErrState) {
		t.Fatalf("E5 accepted old state: %v", err)
	}
	if _, err := w.decisions.Data.Read(ctx); !errors.Is(err, datajournal.ErrStorage) {
		t.Fatalf("E6 accepted old state: %v", err)
	}
	if _, err := w.decisions.Read(ctx); !errors.Is(err, decisionhold.ErrStorage) {
		t.Fatalf("hold accepted old state: %v", err)
	}
	if err := w.permission.Preflight(ctx, l.automatic); !errors.Is(err, bindinggate.ErrState) {
		t.Fatalf("permission accepted old state: %v", err)
	}
}

// Inject a second failure domain. Roll back even the five independent
// test slots. No real anchor API provides a reset or this capability.
func (l *restoreLab) restoreSlots(t *testing.T, old restoreInventory, clock int64) {
	t.Helper()
	for i, slot := range l.slots {
		slot.mu.Lock()
		slot.value = old.seals[i]
		slot.mu.Unlock()
	}
	l.host.clock = clock
	// Model the older writer's access too. The missing key handle of the
	// frozen fixture must not be the reason the restored host is refused.
	if l.pausedWriter != nil {
		l.f.writer, l.pausedWriter = l.pausedWriter, nil
	}
	l.host.automaticGrant, l.host.request, l.permission.grant = l.automatic.ID, l.ordinary, l.automatic
	var err error
	l.j.Images, err = journalstore.Admin(l.dirs[restoreAdmin])
	must(t, err)
	l.host.administration = l.j
	j, g := &l.w.decisions, l.w.permission
	j.Images, err = journalstore.Admin(l.dirs[restoreDecision])
	must(t, err)
	j.Data.Store, j.Data.Anchor, err = journalstore.Data(l.dirs[restoreData], l.slots[restoreData])
	must(t, err)
	g.Store, g.Anchor, err = journalstore.Data(l.dirs[restoreGrants], l.slots[restoreGrants])
	must(t, err)
	got, err := l.inventory(t.Context())
	must(t, err)
	if got != old {
		t.Fatal("backup did not reopen as a coherent old controller")
	}
	// Counterfactual control only. Keep the restored writer, permissions
	// and clocks identical. With an equally old witness and no independent
	// restore signal, the local checks would pass. The probe stops before
	// any actual observation, export, replay or dispatch.
	l.control(t, old)
}

func TestRestoreJointControllerAtUnchangedTip(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	ctx := t.Context()
	l := newRestoreLab(t)
	old, err := l.inventory(ctx)
	must(t, err)
	l.control(t, old)
	backup, clock := l.snapshot(t), l.host.clock
	must(t, l.f.publisher.CheckHead(ctx, old.head))
	l.expose(t)
	// Before removing the attempt, also test the E6 observation route
	// with a genuinely pending dispatch and an unavailable inventory.
	missing := restoreAuthority{Host: l.permission, lab: l}
	writer := missing.writer()
	pending, err := writer.decisions.Data.Read(ctx)
	must(t, err)
	if _, err := writer.reconcile(ctx, pending.Generation, pending.Last().Attempt); !errors.Is(err, datajournal.ErrBlocked) || missing.refusals != 1 {
		t.Fatalf("reconciliation bypassed the observation fence: %v", err)
	}
	latest, err := l.inventory(ctx)
	must(t, err)
	if latest.head != old.head || latest.pin != old.pin || latest.tip != old.tip {
		t.Fatal("the restore would be distinguishable by binding or Git tips")
	}
	for i, key := range latest.seals {
		if key.Generation <= old.seals[i].Generation || key.Digest == old.seals[i].Digest {
			t.Fatalf("journal %d lacks a distinct obligation", i)
		}
	}
	l.restoreFiles(t, backup)
	l.rejectOldBytes(t)
	l.restoreSlots(t, old, clock)
	// Only the independent observer may read the transport. Repeat its
	// authenticated audit after the restore, including the exact D1 bytes.
	_, independent, err := l.observer.membershipRead(ctx, old.head)
	must(t, err)
	if independent.Checkpoint != old.head || independent.Digest != l.genesis.audit {
		t.Fatal("the comparison failed to reproduce the same audited head")
	}
	t.Run("coherent-rollback", func(t *testing.T) { l.refuse(t, &latest, false) })
	// Isolate each missing obligation. Neither the other four matching
	// slots nor an equal remote observation can stand in for the fifth.
	for i, role := range [restoreRoles]string{"observation", "freeze", "exposure", "held-range", "withdrawn-grant"} {
		t.Run(role, func(t *testing.T) {
			one := old
			one.seals[i] = latest.seals[i]
			l.refuse(t, &one, false)
		})
	}
	t.Run("same-generation-different-content", func(t *testing.T) {
		fork := old
		fork.seals[restoreData].Digest = latest.seals[restoreData].Digest
		l.refuse(t, &fork, false)
	})
	t.Run("unknown-range", func(t *testing.T) {
		partial := old
		partial.seals[restoreDecision] = clonejournal.Seal{}
		l.refuse(t, &partial, false)
	})
	t.Run("lost-inventory", func(t *testing.T) { l.refuse(t, nil, false) })
	// If even the independent witness and time roll back coherently,
	// equality is indistinguishable from the original healthy backup.
	// A known restore still requires an out-of-band disablement signal.
	t.Run("witness-also-restored", func(t *testing.T) { l.refuse(t, &old, true) })
	if !reflect.DeepEqual(l.snapshot(t), backup) {
		t.Fatal("blocked operation changed a journal")
	}

	// Retire the permission that the old backup would resurrect. No
	// automatic re-grant, even after an apparent match on all five slots.
	auth := restoreAuthority{Host: l.permission, lab: l, outside: &latest}
	g := auth.writer().permission
	if err := g.Preflight(ctx, l.automatic); !errors.Is(err, bindinggate.ErrDenied) || !auth.quarantined {
		t.Fatal("restored grant was not quarantined")
	}
	auth.outside = &old
	if err := g.Preflight(ctx, l.automatic); !errors.Is(err, bindinggate.ErrDenied) || auth.refusals != 2 {
		t.Fatal("later equality cleared the quarantine")
	}
	must(t, g.Revoke(ctx, l.automatic.ID))
	if err := g.Preflight(ctx, l.automatic); !errors.Is(err, bindinggate.ErrDenied) || auth.refusals != 2 {
		t.Fatal("permission tombstone did not survive a fresh read")
	}
	fresh := l.automatic
	fresh.ID = hash([]byte(nonce()))
	if err := g.Grant(ctx, fresh); !errors.Is(err, bindinggate.ErrDenied) || auth.refusals != 3 {
		t.Fatal("reissued permission without reinstatement")
	}
	checkClean(t, l.f.origin, old.tip)
	must(t, l.f.publisher.CheckHead(ctx, old.head))
}

// Use a separate timeline for admission. A writer cannot acknowledge a
// complete pause while an earlier data transfer is still unresolved.
func TestRestoreUnpublishedAdmissionAtUnchangedTip(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	ctx := t.Context()
	l := newRestoreLab(t)
	old, err := l.inventory(ctx)
	must(t, err)
	l.control(t, old)
	backup, clock := l.snapshot(t), l.host.clock
	l.restrict(t)
	latest, err := l.inventory(ctx)
	must(t, err)
	if latest.head != old.head || latest.pin != old.pin || latest.tip != old.tip {
		t.Fatal("unpublished admission changed the binding or a Git tip")
	}
	for i, seal := range latest.seals {
		changed := i == restoreAcquisition || i == restoreAdmin
		if changed && (seal.Generation <= old.seals[i].Generation || seal.Digest == old.seals[i].Digest) ||
			!changed && seal != old.seals[i] {
			t.Fatalf("unexpected admission evidence for journal %d", i)
		}
	}
	l.restoreFiles(t, backup)
	if _, err := l.w.acquisition.Read(ctx); !errors.Is(err, clonejournal.ErrState) {
		t.Fatalf("accepted obsolete restriction state: %v", err)
	}
	if _, err := l.j.Read(ctx); !errors.Is(err, adminjournal.ErrState) {
		t.Fatalf("accepted obsolete proof state: %v", err)
	}
	l.restoreSlots(t, old, clock)
	_, independent, err := l.observer.membershipRead(ctx, old.head)
	must(t, err)
	if independent.Checkpoint != old.head || independent.Digest != l.genesis.audit {
		t.Fatal("the independently verified parent changed")
	}
	l.refuse(t, &latest, false)
	for slot, name := range []string{"restriction", "spent-proof"} {
		t.Run(name, func(t *testing.T) {
			one := old
			one.seals[slot] = latest.seals[slot]
			l.refuse(t, &one, false)
		})
	}
	if !reflect.DeepEqual(l.snapshot(t), backup) {
		t.Fatal("admission rollback changed local evidence")
	}
	checkClean(t, l.f.origin, old.tip)
	must(t, l.f.publisher.CheckHead(ctx, old.head))
}
