//go:build darwin && arm64 && !ios && ed25519lab

package sharedview_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/sharedview"
	"github.com/ontopix/engram/internal/gitraw"
)

// Include the index, draft, all refs, locks, configuration and loose
// objects. Check identities and modification times even for equal bytes.
func fingerprint(t *testing.T, root string) string {
	t.Helper()
	h := sha256.New()
	must(t, filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		fmt.Fprintln(h, path, info.Sys().(*syscall.Stat_t).Ino, info.Mode(), info.ModTime().UnixNano(), info.Size())
		if !info.IsDir() {
			data, e := os.ReadFile(path)
			if e != nil {
				return e
			}
			h.Write(data)
		}
		return nil
	}))
	return fmt.Sprintf("%x", h.Sum(nil))
}

func TestPSharedObservationIsNotIntegration(t *testing.T) {
	ctx := t.Context()
	f := laboratory(t, "sha1")
	status, err := f.c.Status(ctx)
	must(t, err)
	if status.ObservedAt != 0 || status.ReadCommit != "" || status.IntegratedAt != 0 || f.calls != 0 {
		t.Fatal("invitation treated as observation")
	}
	_, err = f.c.Offline(ctx, f.r)
	want(t, err, sharedview.ErrRefresh)
	first := f.refresh(t)
	r := first.Report()
	if r.Mode != sharedview.Observe || r.Freshness != "continuity" || r.Observed != f.r.Checkpoint || r.IntegratedAt != 0 ||
		r.ReadCommit != f.r.Checkpoint.Tip || r.SnapshotID != f.tree || r.Publication != "unknown" {
		t.Fatal("wrong refresh evidence")
	}
	f.install(t)
	before := fingerprint(t, f.clone)
	old := f.r
	oldTree := f.tree
	f.clock++
	must(t, os.WriteFile(filepath.Join(f.source, name), []byte("new "+content), 0700))
	git(t, f.source, "commit", "--no-gpg-sign", "-qam", "second private change")
	tip, err := gitraw.ParseOID(gitraw.SHA1, git(t, f.source, "rev-parse", "HEAD"))
	must(t, err)
	f.tree = git(t, f.source, "rev-parse", "HEAD^{tree}")
	f.r.Data = f.data(t, tip, old.Data)
	h := &f.r.Checkpoint
	h.Sequence++
	h.Record, h.Commit, h.Tip, f.r.Digest = hash("second"), hash("D2"), tip.String(), hash("second audit")
	f.refresh(t)
	state := fingerprint(t, f.j.Dir)
	status, err = f.c.Status(ctx)
	must(t, err)
	if status.Observed != *h || status.Integrated != old.Checkpoint || status.IntegratedAt != 100 || status.ObservedAt != 101 ||
		status.LocalTip != old.Checkpoint.Tip || status.ReadCommit != "" || status.SnapshotID != "" || status.Freshness != "" ||
		status.Mode != sharedview.Inspect || status.Publication != "unknown" {
		t.Fatal("incorrect historical status")
	}
	_, err = f.c.Offline(ctx, old)
	want(t, err, sharedview.ErrData)
	crossed := f.r
	crossed.Data = old.Data
	_, err = f.c.Offline(ctx, crossed)
	want(t, err, sharedview.ErrData)
	_, err = first.ReadFile(ctx, name)
	want(t, err, sharedview.ErrState)
	f.clock = 300
	view, err := f.c.Offline(ctx, f.r)
	must(t, err)
	r = view.Report()
	if r.Freshness != "" || r.Mode != sharedview.Read || r.ObservedAt != 101 || r.ReadCommit != h.Tip || r.SnapshotID != f.tree ||
		r.SnapshotID == oldTree || r.Publication != "confirmed" {
		t.Fatal("offline read claimed freshness or used local tip")
	}
	got, err := view.ReadFile(ctx, name)
	must(t, err)
	if got.ReadCommit != h.Tip || got.SnapshotID != f.tree || string(got.Data) != "new "+content {
		t.Fatal("wrong checkpoint bytes")
	}
	if f.calls != 2 || fingerprint(t, f.clone) != before || fingerprint(t, f.j.Dir) != state {
		t.Fatal("implicit refresh or local write")
	}
}

func TestPPrivateOutputAndExport(t *testing.T) {
	ctx := t.Context()
	f := laboratory(t, "sha256")
	parent := private(t)
	path := filepath.Join(parent, "plaintext")
	v := f.refresh(t)
	file, err := v.ReadFile(ctx, name)
	must(t, err)
	snap, err := v.Snapshot(ctx)
	must(t, err)
	if snap.ReadCommit != f.r.Checkpoint.Tip || snap.SnapshotID != f.tree || string(snap.Tree.Files[name].Data) != content {
		t.Fatal("wrong tree")
	}
	clear(file.Data)
	clear(snap.Tree.Files[name].Data)
	delete(snap.Tree.Files, name)
	again, err := v.ReadFile(ctx, name)
	must(t, err)
	if string(again.Data) != content {
		t.Fatal("mutable result poisoned view")
	}
	_, err = v.ReadFile(ctx, "../"+name)
	want(t, err, sharedview.ErrData)
	report := v.Report()
	jsonBytes, err := report.PrivateJSON()
	must(t, err)
	var m map[string]any
	must(t, json.Unmarshal(jsonBytes, &m))
	if m["read_commit"] != file.ReadCommit || m["snapshot_id"] != file.SnapshotID || m["integrated_tip"] != nil ||
		m["observed_tip"] != f.r.Checkpoint.Tip || m["freshness"] != "continuity" || m["refreshed"] != true {
		t.Fatal("incomplete private rendering")
	}
	for _, marker := range []string{name, message, f.j.Pin.Grant.Recipient, f.r.Digest, f.j.Pin.Approval} {
		if strings.Contains(string(jsonBytes), marker) {
			t.Fatal("excessive private output")
		}
	}
	for _, value := range []any{f.c, v, report, f.r, again, snap, sharedview.Request{Destination: path, Pin: f.j.Pin}, sharedview.Approval{LocalTip: f.r.Data.Range().Tip}} {
		formatted := fmt.Sprintf("%v %+v %#v", value, value, value)
		for _, marker := range []string{path, name, message, content, f.j.Pin.Root, file.ReadCommit, file.SnapshotID, f.r.Digest} {
			if strings.Contains(formatted, marker) {
				t.Fatal("private formatted output")
			}
		}
		if b, e := json.Marshal(value); e == nil || len(b) != 0 {
			t.Fatal("direct private serialization")
		}
	}
	if sharedview.Public(failure) != "incomplete" {
		t.Fatal("public renderer used provider detail")
	}
	if entries, e := os.ReadDir(parent); e != nil || len(entries) != 0 {
		t.Fatal("unrequested export")
	}
	want(t, v.Export(ctx, path), sharedview.ErrDenied)
	f.export = path
	must(t, v.Export(ctx, path))
	snap, err = v.Snapshot(ctx)
	must(t, err)
	for logical, expected := range snap.Tree.Files {
		p := filepath.Join(path, logical)
		data, e := os.ReadFile(p)
		must(t, e)
		info, e := os.Lstat(p)
		must(t, e)
		if string(data) != string(expected.Data) || info.Mode() != 0600 {
			t.Fatal("unsafe or incomplete plaintext")
		}
	}
	if _, e := os.Lstat(filepath.Join(path, ".git")); !os.IsNotExist(e) {
		t.Fatal("export included repository")
	}
	original := fingerprint(t, path)
	want(t, v.Export(ctx, path), sharedview.ErrExport)
	if fingerprint(t, path) != original || f.calls != 1 {
		t.Fatal("overwritten export or implicit receive")
	}
}

func TestPNoRefreshFallback(t *testing.T) {
	ctx := t.Context()
	f := laboratory(t, "sha1")
	f.refresh(t)
	s, err := f.j.Read(ctx)
	must(t, err)
	for _, tc := range []struct{ provider, expected error }{{failure, sharedview.ErrRefresh}, {nil, sharedview.ErrState}} {
		v, e := f.c.Refresh(ctx, func(context.Context, clonejournal.Journal, uint64) (clonejournal.State, sharedview.Received, error) {
			return s, f.r, tc.provider
		})
		want(t, e, tc.expected)
		if v.Report() != (sharedview.Report{}) {
			t.Fatal("cached success after failed refresh")
		}
	}
	f.deny = sharedview.Observe
	_, err = f.c.Refresh(ctx, f.receive)
	want(t, err, sharedview.ErrDenied)
	if f.calls != 1 {
		t.Fatal("unauthorized receive")
	}
	f.deny = ""
	f.clock++
	latest := f.refresh(t)
	if latest.Report().ObservedAt != f.clock || f.calls != 2 {
		t.Fatal("skipped equality observation")
	}
	// Revocation while the receiver worked cannot revoke its durable
	// historical receipt, but must prevent release on this call.
	f.clock++
	v, err := f.c.Refresh(ctx, func(ctx context.Context, j clonejournal.Journal, g uint64) (clonejournal.State, sharedview.Received, error) {
		s, r, err := f.receive(ctx, j, g)
		f.deny = sharedview.Observe
		return s, r, err
	})
	want(t, err, sharedview.ErrDenied)
	status, err := f.c.Status(ctx)
	must(t, err)
	if v.Report().ReadCommit != "" || status.ObservedAt != f.clock || status.Freshness != "" {
		t.Fatal("withdrawn refresh released data or erased evidence")
	}
}
