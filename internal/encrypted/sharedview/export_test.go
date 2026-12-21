//go:build darwin && arm64 && !ios && ed25519lab

package sharedview_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/sharedview"
)

func TestPExportBoundaries(t *testing.T) {
	ctx := t.Context()
	f := laboratory(t, "sha1")
	v := f.refresh(t)
	parent := private(t)
	alias := filepath.Join(private(t), "alias")
	must(t, os.Symlink(parent, alias))
	for _, path := range []string{"", "relative", f.clone, filepath.Join(alias, "out"), filepath.Join(f.source, "out"),
		filepath.Join(f.source, ".git", "out"), filepath.Join(f.j.Dir, "out")} {
		f.export = path
		want(t, v.Export(ctx, path), sharedview.ErrExport)
	}
	for _, tc := range []struct {
		label string
		want  error
	}{{"revoke", sharedview.ErrDenied}, {"occupied", sharedview.ErrExport}, {"tamper", sharedview.ErrExport}, {"expire", sharedview.ErrTime}} {
		t.Run(tc.label, func(t *testing.T) {
			parent := private(t)
			f.export = filepath.Join(parent, "out")
			calls := 0
			f.deny = ""
			f.hook = func(q sharedview.Request) {
				if q.Action != sharedview.Export || q.Observed.Head != f.r.Checkpoint || q.Destination != f.export {
					t.Fatal("wrong export scope")
				}
				calls++
				if calls != 2 {
					return
				}
				switch tc.label {
				case "revoke":
					f.deny = sharedview.Export
				case "occupied":
					must(t, os.WriteFile(f.export, []byte("existing"), 0600))
				case "tamper":
					entries, err := os.ReadDir(parent)
					must(t, err)
					if len(entries) != 1 {
						t.Fatal("expected one private stage")
					}
					must(t, os.WriteFile(filepath.Join(parent, entries[0].Name(), "snapshot", name), []byte("changed"), 0600))
				case "expire":
					f.clock = f.r.Expires
				}
			}
			want(t, v.Export(ctx, f.export), tc.want)
			entries, err := os.ReadDir(parent)
			must(t, err)
			if calls != 2 || f.calls != 1 {
				t.Fatal("missing final authorization or hidden refresh")
			}
			if tc.label == "occupied" {
				data, e := os.ReadFile(f.export)
				if e != nil || string(data) != "existing" || len(entries) != 1 {
					t.Fatal("replaced existing destination or left staging")
				}
			} else if len(entries) != 0 {
				t.Fatal("retained plaintext after failed authorization")
			}
		})
	}
}
