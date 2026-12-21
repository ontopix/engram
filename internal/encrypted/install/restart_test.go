//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package install

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/gitraw"
)

// The original verified bundle, process locks and stage handle disappear.
// Only generated private evidence and an external synthetic seal survive.
func TestProcessExit(t *testing.T) {
	const crash = 42
	type external struct {
		Dir, Destination string
		Seal             clonejournal.Seal
		Pin              clonejournal.Pin
	}
	if phase := os.Getenv("E4_INSTALL_CHILD"); phase != "" {
		v := receive(t, gitraw.SHA256, true)
		j, gen, a := fixture(t, v)
		stop := func() {
			must(t, json.NewEncoder(os.Stdout).Encode(external{j.Dir, a.Destination, j.Anchor.(*slot).seal, j.Pin}))
			os.Exit(crash)
		}
		j.Now = func(ctx context.Context) (int64, error) {
			if _, err := os.Lstat(a.Destination); err == nil && phase == "after" {
				stop() // after move, before completion
			}
			return clock(ctx)
		}
		_, err := Install(t.Context(), j, gen, v, a, func(context.Context) (Approval, error) {
			if phase == "before" {
				stop() // with the stage anchored, before granting permission
			}
			return a, nil
		})
		t.Fatalf("missed process exit: %v", err)
	}

	for _, phase := range []string{"before", "after"} {
		t.Run(phase, func(t *testing.T) {
			exe, err := os.Executable()
			must(t, err)
			ctx := t.Context()
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestProcessExit$")
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + privateDir(t), "E4_INSTALL_CHILD=" + phase}
			raw, err := cmd.Output()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != crash {
				t.Fatalf("unexpected child exit: %v", err)
			}
			var e external
			must(t, json.Unmarshal(raw, &e))
			j := clonejournal.Journal{Dir: e.Dir, Anchor: &slot{seal: e.Seal}, Pin: e.Pin, Now: clock}
			s := read(t, j)
			i := s.Installation
			if i.CompletedAt != 0 || i.Stage.ReceiptName == "" || i.Attempt == "" {
				t.Fatal("lost pending stage")
			}
			base, err := gitraw.ParseOID(gitraw.SHA256, i.Stage.Base)
			must(t, err)
			tip, err := gitraw.ParseOID(gitraw.SHA256, i.Head.Tip)
			must(t, err)
			a := Approval{Pin: e.Pin, Observed: s.Observed, Destination: e.Destination, Attempt: i.Attempt,
				Operation: i.Stage.Operation, Expires: i.Stage.Expires,
				Range: bundle.Range{Base: base, Tip: tip, Length: i.Stage.Length, Digest: i.Stage.Digest}}
			stage := filepath.Join(filepath.Dir(e.Destination), i.Stage.ReceiptName)
			if phase == "before" {
				missing(t, a.Destination)
				out, err := Reconcile(ctx, j, s.Generation, a)
				reject(t, out, err, clonejournal.ErrBlocked)
				missing(t, a.Destination)
				// Even the genuine sibling moved out of band lacks authorization.
				must(t, os.Rename(stage, a.Destination))
				out, err = Reconcile(ctx, j, s.Generation, a)
				reject(t, out, err, clonejournal.ErrBlocked)
				return
			}
			missing(t, stage)
			for _, mutate := range []func(*Approval){
				func(a *Approval) { a.Attempt = hash("other")[:32] },
				func(a *Approval) { a.Operation = hash("other")[:32] },
				func(a *Approval) { a.Range.Base = gitraw.OID{} },
				func(a *Approval) { a.Range.Length++ },
				func(a *Approval) { a.Range.Digest = hash("other") },
				func(a *Approval) { a.Expires++ },
			} {
				bad := a
				mutate(&bad)
				out, err := Reconcile(ctx, j, s.Generation, bad)
				reject(t, out, err, ErrInvalid)
			}
			tamper(t, j, s, a)
			before, err := os.Lstat(a.Destination)
			must(t, err)
			out, err := Reconcile(ctx, j, s.Generation, a)
			must(t, err)
			after, err := os.Lstat(a.Destination)
			must(t, err)
			if !os.SameFile(before, after) || out.Installation.CompletedAt == 0 || out.Installation.Stage != i.Stage ||
				out.Observed != s.Observed || read(t, j).Installation != out.Installation {
				t.Fatal("replaced checkout or lost installation evidence")
			}
		})
	}
}

func tamper(t *testing.T, j clonejournal.Journal, s clonejournal.State, a Approval) {
	t.Helper()
	ctx := t.Context()
	fail := func() {
		t.Helper()
		out, err := Reconcile(ctx, j, s.Generation, a)
		reject(t, out, err, checkout.ErrChanged)
		if read(t, j).Installation != s.Installation {
			t.Fatal("changed checkout advanced installation")
		}
	}
	base := a.Range.Base.String()
	for _, name := range []string{"README.md", ".git/index", ".git/HEAD", ".git/" + a.Pin.Branch,
		".git/objects/" + base[:2] + "/" + base[2:], ".git/config"} {
		path := filepath.Join(a.Destination, name)
		data, err := os.ReadFile(path)
		must(t, err)
		info, err := os.Lstat(path)
		must(t, err)
		must(t, os.Chmod(path, 0600))
		must(t, os.WriteFile(path, []byte("[remote \"unexpected\"]\n url = forbidden\n"), 0600))
		must(t, os.Chmod(path, info.Mode()))
		fail()
		must(t, os.Chmod(path, 0600))
		must(t, os.WriteFile(path, data, 0600))
		must(t, os.Chmod(path, info.Mode()))
	}
	// A byte-identical copy cannot inherit the original physical identity.
	displaced := filepath.Join(privateDir(t), "saved")
	must(t, os.Rename(a.Destination, displaced))
	fail()
	missing(t, a.Destination)
	must(t, os.Mkdir(a.Destination, 0700))
	must(t, os.CopyFS(a.Destination, os.DirFS(displaced)))
	fail()
	must(t, os.Rename(a.Destination, displaced+"-copy"))
	must(t, os.Rename(displaced, a.Destination))
}
