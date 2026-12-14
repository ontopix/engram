//go:build darwin && arm64 && !ios && ed25519lab

package sharedview

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/snapshot"
)

// View holds only the authenticated logical tree. It never consults local
// HEAD, the index, a filesystem projection, an alternate or a remote.
type View struct {
	controller Controller
	report     Report
	tree       *snapshot.Tree
}

func (View) MarshalJSON() ([]byte, error) { return nil, ErrDenied }
func (View) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "[private shared view]") }

// Report is historical evidence about the call that created the view.
func (v View) Report() Report { return v.report }

// The received bundle has already passed complete managed validation.
// Project again from its immutable, bounded closure. Only the exact tip
// and its own raw tree can supply ReadCommit and SnapshotID.
func (c *Controller) view(ctx context.Context, s clonejournal.State, r Received, refreshed bool) (View, error) {
	approval, _, err := c.check(ctx, s, Read, destination{})
	if err != nil {
		return View{}, err
	}
	o := s.Observed
	if r.Checkpoint != o.Head || r.Digest != o.Digest || r.Expires != o.PolicyExpires ||
		r.Checkpoint.Binding != c.journal.Pin.Binding || r.Checkpoint.Target != "" ||
		r.Data == nil || r.Data.OperationID() == "" {
		return View{}, ErrData
	}
	data := *r.Data
	tip := data.Range().Tip
	if !tip.Valid() || tip.String() != o.Head.Tip || string(tip.Format()) != o.Head.Inner {
		return View{}, ErrData
	}
	raw, err := gitraw.AuditLineage(ctx, &data, tip)
	if err != nil || !raw.Complete || len(raw.Findings) != 0 || len(raw.Commits) == 0 {
		return View{}, ErrData
	}
	last := raw.Commits[len(raw.Commits)-1]
	if last.ID != tip || last.Commit == nil || last.Snapshot == nil || len(last.Snapshot.Issues) != 0 {
		return View{}, ErrData
	}
	final, now, err := c.check(ctx, s, Read, destination{})
	if err != nil {
		return View{}, err
	}
	if now >= approval.Expires {
		return View{}, ErrTime
	}
	if approval.LocalTip != final.LocalTip {
		return View{}, ErrState
	}
	report := describe(s, final, now)
	report.ReadCommit, report.SnapshotID = last.ID.String(), last.Commit.Tree.String()
	report.Mode = Read
	if refreshed {
		report.Mode = Observe
		report.Freshness = "continuity"
	}
	if final.LocalTip.Valid() {
		report.Publication = "unconfirmed"
		for _, commit := range raw.Commits {
			if commit.ID == final.LocalTip {
				report.Publication = "confirmed"
				break
			}
		}
	}
	return View{controller: *c, report: report, tree: last.Snapshot}, nil
}

// Reauthorize each plaintext release, even from a previously returned view.
func (v View) check(ctx context.Context, action Action, target destination) (Approval, int64, error) {
	if v.tree == nil {
		return Approval{}, 0, ErrData
	}
	s, err := v.controller.load(ctx)
	if err != nil || s.Generation != v.report.Generation || s.Observed.Head != v.report.Observed {
		return Approval{}, 0, ErrState
	}
	return v.controller.check(ctx, s, action, target)
}

// File is an explicitly requested private copy. IDs always accompany the
// bytes, including when another revision has the same logical path.
type File struct {
	ReadCommit, SnapshotID string
	Path                   string
	Data                   []byte
}

func (File) MarshalJSON() ([]byte, error) { return nil, ErrDenied }
func (File) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "[private shared file]") }

// ReadFile uses an exact logical name. No path normalization or traversal.
func (v View) ReadFile(ctx context.Context, path string) (File, error) {
	first, _, err := v.check(ctx, Read, destination{})
	if err != nil {
		return File{}, err
	}
	file, ok := v.tree.Files[path]
	if !ok {
		return File{}, ErrData
	}
	data := bytes.Clone(file.Data)
	if err := v.finishRead(ctx, first); err != nil {
		return File{}, err
	}
	return File{v.report.ReadCommit, v.report.SnapshotID, path, data}, nil
}

// Snapshot contains a caller-owned projection with the underlying Git IDs.
type Snapshot struct {
	ReadCommit, SnapshotID string
	Tree                   *snapshot.Tree
}

func (Snapshot) MarshalJSON() ([]byte, error) { return nil, ErrDenied }
func (Snapshot) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "[private shared snapshot]") }

func (v View) Snapshot(ctx context.Context) (Snapshot, error) {
	first, _, err := v.check(ctx, Read, destination{})
	if err != nil {
		return Snapshot{}, err
	}
	tree := cloneTree(v.tree)
	if err := v.finishRead(ctx, first); err != nil {
		return Snapshot{}, err
	}
	return Snapshot{v.report.ReadCommit, v.report.SnapshotID, tree}, nil
}

func (v View) finishRead(ctx context.Context, first Approval) error {
	_, now, err := v.check(ctx, Read, destination{})
	if err != nil {
		return err
	}
	if now >= first.Expires {
		return ErrTime
	}
	return nil
}

func cloneTree(original *snapshot.Tree) *snapshot.Tree {
	t := *original
	t.Directories = slices.Clone(t.Directories)
	t.Boundaries = maps.Clone(t.Boundaries)
	t.Issues = slices.Clone(t.Issues)
	t.Routines = slices.Clone(t.Routines)
	for i := range t.Routines {
		t.Routines[i].Directories = slices.Clone(t.Routines[i].Directories)
	}
	t.Files = maps.Clone(t.Files)
	for name, file := range t.Files {
		file.Data = bytes.Clone(file.Data)
		t.Files[name] = file
	}
	return &t
}
