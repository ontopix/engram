//go:build darwin && arm64

package checkout

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/gitraw"
)

func rejected(t *testing.T, p *Prepared, err error) {
	t.Helper()
	var kind Error
	if p != nil || !errors.As(err, &kind) || err != kind {
		t.Fatalf("wanted only a redacted error, got %v %v", p, err)
	}
}

func TestRefusals(t *testing.T) {
	f := example(t, gitraw.SHA1, false)
	v, span := f.received, f.received.Range()
	dir := privateDir(t)
	dest := filepath.Join(dir, "target")
	try := func(ctx context.Context, input *bundle.Verified, expected bundle.Range, target, ref string) error {
		t.Helper()
		p, err := Stage(ctx, input, expected, target, ref)
		rejected(t, p, err)
		return err
	}
	ctx := t.Context()
	for _, input := range []*bundle.Verified{nil, {}, f.exported} {
		try(ctx, input, span, dest, branch)
	}
	mismatch := span
	mismatch.Digest = strings.Repeat("0", 64)
	try(ctx, v, mismatch, dest, branch)
	for _, ref := range []string{"", "main", "refs/tags/main", "refs/heads/../oops", "refs/heads/HEAD", "refs/heads/-x", "refs/heads/b\n", "refs/heads/a.lock"} {
		try(ctx, v, span, dest, ref)
	}
	for _, target := range []string{"", "relative", dir + "/../target", filepath.Join(dir, ".git"), filepath.Join(f.root, "target")} {
		try(ctx, v, span, target, branch)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if try(canceled, v, span, dest, branch) != ErrCanceled {
		t.Fatal("cancellation lost")
	}
	expired, stop := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer stop()
	if try(expired, v, span, dest, branch) != ErrLimit {
		t.Fatal("deadline lost")
	}
	t.Run("missing Git", func(t *testing.T) {
		t.Setenv("PATH", privateDir(t))
		if try(ctx, v, span, dest, branch) != ErrCapability {
			t.Fatal("missing capability")
		}
	})
	entries, err := os.ReadDir(dir)
	check(t, err)
	if len(entries) != 0 {
		t.Fatal("residual stage")
	}
	for _, kind := range []string{"empty", "occupied", "file", "link", "dangling", "ancestor", "public"} {
		t.Run(kind, func(t *testing.T) {
			parent := privateDir(t)
			path := filepath.Join(parent, "target")
			other := privateDir(t)
			const data = "unrelated work"
			switch kind {
			case "empty", "occupied":
				check(t, os.Mkdir(path, 0700))
				if kind == "occupied" {
					check(t, os.WriteFile(filepath.Join(path, "mine"), []byte(data), 0600))
				}
			case "file":
				check(t, os.WriteFile(path, []byte(data), 0600))
			case "link":
				check(t, os.Symlink(other, path))
			case "dangling":
				check(t, os.Symlink(filepath.Join(other, "missing"), path))
			case "ancestor":
				check(t, os.Symlink(other, path))
				path = filepath.Join(path, "child")
			case "public":
				check(t, os.Chmod(parent, 0755))
			}
			target := filepath.Join(parent, "target")
			before, _ := os.Lstat(target)
			try(ctx, v, span, path, branch)
			if before != nil {
				after, err := os.Lstat(target)
				if err != nil || !os.SameFile(before, after) {
					t.Fatal("target changed")
				}
			}
			if kind == "occupied" {
				b, err := os.ReadFile(filepath.Join(path, "mine"))
				if err != nil || string(b) != data {
					t.Fatal("work changed")
				}
			}
			missing(t, filepath.Join(other, "child"))
		})
	}
}

func TestBudgetsAndCancellation(t *testing.T) {
	v := example(t, gitraw.SHA1, false).received
	for name, set := range map[string]func(*bundle.Limits){
		"object":  func(l *bundle.Limits) { l.ObjectBytes = 1 },
		"bytes":   func(l *bundle.Limits) { l.ExpandedBytes = 64 },
		"count":   func(l *bundle.Limits) { l.Objects = 1 },
		"reads":   func(l *bundle.Limits) { l.Reads = 1 },
		"commits": func(l *bundle.Limits) { l.Commits = 0 },
		"disk":    func(l *bundle.Limits) { l.DiskBytes = 1 },
	} {
		l := bundle.SyntheticLimits()
		set(&l)
		if plan, err := inventory(t.Context(), v, v.Range(), l); err != ErrLimit || plan != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if out, err := run(t.Context(), privateDir(t), nil, 1, "version"); err != ErrLimit || out != nil {
		t.Fatal("unbounded output")
	}
	dest := filepath.Join(privateDir(t), "target")
	p := prepare(t, v, dest)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if p.Install(ctx) != ErrCanceled || p.Install(t.Context()) != ErrChanged {
		t.Fatal("install retried")
	}
	check(t, p.Abort(t.Context()))
	missing(t, dest)
	missing(t, p.state.path())
}

func TestCompetingInstallations(t *testing.T) {
	ctx := t.Context()
	v := example(t, gitraw.SHA1, false).received
	dest := filepath.Join(privateDir(t), "target")
	a, b := prepare(t, v, dest), prepare(t, v, dest)
	// Copies of a handle share the same one-shot decision. A separate
	// stage can also race for the same absent name.
	copyA := *a
	start := make(chan struct{})
	done := make(chan error, 3)
	for _, p := range []*Prepared{a, &copyA, b} {
		go func() { <-start; done <- p.Install(ctx) }()
	}
	close(start)
	success := 0
	for range 3 {
		switch err := <-done; err {
		case nil:
			success++
		case ErrChanged:
		default:
			t.Fatal(err)
		}
	}
	if success != 1 {
		t.Fatalf("installed %d", success)
	}
	check(t, a.Abort(ctx))
	check(t, b.Abort(ctx))
	if audit(t, dest).Tip != v.Range().Tip.String() {
		t.Fatal("wrong winner")
	}
	missing(t, a.state.path())
	missing(t, b.state.path())
}

func TestDestinationAppearsAndParentChanges(t *testing.T) {
	ctx := t.Context()
	v := example(t, gitraw.SHA1, false).received
	for _, kind := range []string{"empty", "file", "link", "parent"} {
		t.Run(kind, func(t *testing.T) {
			dir := privateDir(t)
			dest := filepath.Join(dir, "target")
			p := prepare(t, v, dest)
			switch kind {
			case "parent":
				other := filepath.Join(privateDir(t), "moved")
				check(t, os.Rename(dir, other))
				check(t, os.Mkdir(dir, 0700))
				check(t, os.Mkdir(p.state.path(), 0700))
				check(t, os.WriteFile(filepath.Join(p.state.path(), "work"), []byte("mine"), 0600))
			case "empty":
				check(t, os.Mkdir(dest, 0700))
			case "file":
				check(t, os.WriteFile(dest, []byte("mine"), 0600))
			case "link":
				check(t, os.Symlink(filepath.Join(dir, "missing"), dest))
			}
			before, _ := os.Lstat(dest)
			if p.Install(ctx) != ErrChanged {
				t.Fatal("changed target accepted")
			}
			if kind == "parent" {
				if p.Abort(ctx) != ErrChanged {
					t.Fatal("changed parent removed")
				}
				data, err := os.ReadFile(filepath.Join(p.state.path(), "work"))
				if err != nil || string(data) != "mine" {
					t.Fatal("removed replacement")
				}
				missing(t, dest)
			} else {
				check(t, p.Abort(ctx))
				after, err := os.Lstat(dest)
				if err != nil || !os.SameFile(before, after) {
					t.Fatal("target replaced")
				}
			}
		})
	}
}

func TestRecovery(t *testing.T) {
	ctx := t.Context()
	v := example(t, gitraw.SHA1, false).received
	dir := privateDir(t)
	dest := filepath.Join(dir, "target")
	p := prepare(t, v, dest)
	r := p.Receipt()
	if Discard(ctx, dest, r) != ErrChanged {
		t.Fatal("discarded live stage")
	}
	p.state.close() // simulate loss of the original process and its file lock
	bad := r
	bad.Digest[0] ^= 1
	if Discard(ctx, dest, bad) != ErrChanged || Discard(ctx, dest+"-other", r) != ErrChanged {
		t.Fatal("unbound journal evidence")
	}
	bad.Name = "../work"
	if Discard(ctx, dest, bad) != ErrInvalid {
		t.Fatal("invalid receipt")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if Discard(canceled, dest, r) != ErrCanceled {
		t.Fatal("discard ignored cancellation")
	}
	check(t, os.WriteFile(dest, []byte("mine"), 0600))
	check(t, Discard(ctx, dest, r))
	missing(t, p.state.path())
	b, err := os.ReadFile(dest)
	if err != nil || string(b) != "mine" {
		t.Fatal("destination removed")
	}
	if Discard(ctx, dest, r) != ErrChanged {
		t.Fatal("missing stage treated as proof")
	}
}

func TestStageTampering(t *testing.T) {
	ctx := t.Context()
	v := example(t, gitraw.SHA1, false).received
	for _, kind := range []string{"extra", "content", "mode", "hardlink", "symlink", "index", "config", "alternate", "object", "root"} {
		t.Run(kind, func(t *testing.T) {
			dest := filepath.Join(privateDir(t), "target")
			p := prepare(t, v, dest)
			path := p.state.path()
			file := filepath.Join(path, "README.md")
			other := filepath.Join(privateDir(t), "work")
			check(t, os.WriteFile(other, []byte("mine"), 0600))
			switch kind {
			case "extra":
				check(t, os.WriteFile(filepath.Join(path, ".ignored"), []byte("mine"), 0600))
			case "content":
				check(t, os.WriteFile(file, []byte("mine"), 0600))
			case "mode":
				check(t, os.Chmod(file, 0755))
			case "hardlink":
				check(t, os.Link(file, other+"-link"))
			case "symlink":
				check(t, os.Remove(file))
				check(t, os.Symlink(other, file))
			case "index":
				check(t, os.Remove(filepath.Join(path, ".git/index")))
			case "config":
				check(t, os.WriteFile(filepath.Join(path, ".git/config"), []byte("[include]\n path = forbidden\n"), 0600))
			case "alternate":
				check(t, os.WriteFile(filepath.Join(path, ".git/objects/info/alternates"), []byte(other), 0600))
			case "object":
				id := v.Range().Tip.String()
				check(t, os.Remove(filepath.Join(path, ".git/objects", id[:2], id[2:])))
			case "root":
				check(t, os.Rename(path, path+"-moved"))
				check(t, os.Symlink(filepath.Dir(other), path))
			}
			if p.Install(ctx) != ErrChanged || p.Abort(ctx) != ErrChanged || Discard(ctx, dest, p.Receipt()) != ErrChanged {
				t.Fatal("changed staging accepted or discarded")
			}
			missing(t, dest)
			if _, err := os.Lstat(path); err != nil {
				t.Fatal("stage removed")
			}
			data, err := os.ReadFile(other)
			if err != nil || string(data) != "mine" {
				t.Fatal("unrelated work lost")
			}
		})
	}
}

// A local recording shim forwards only the permitted plumbing to system
// Git. It also checks the actual argv of the shared read-only helpers.
func TestIsolation(t *testing.T) {
	f := example(t, gitraw.SHA1, false)
	home := privateDir(t)
	sentinel := filepath.Join(home, "forbidden")
	log := filepath.Join(home, "calls")
	bin, err := exec.LookPath("git")
	check(t, err)
	hook := []byte("#!/bin/sh\necho ran >> '" + sentinel + "'\nexit 1\n")
	check(t, os.Mkdir(filepath.Join(home, "hooks"), 0700))
	for _, name := range []string{"reference-transaction", "post-checkout", "post-index-change", "pre-commit", "post-commit", "fsmonitor-watchman", "askpass", "ssh"} {
		check(t, os.WriteFile(filepath.Join(home, "hooks", name), hook, 0700))
	}
	cfg := filepath.Join(home, ".gitconfig")
	check(t, os.WriteFile(cfg, []byte("[core]\n hooksPath = "+home+"/hooks\n fsmonitor = "+home+"/hooks/fsmonitor-watchman\n autocrlf = true\n[include]\n path = broken\n"), 0600))
	check(t, os.WriteFile(filepath.Join(home, "broken"), []byte("[invalid\n"), 0600))
	check(t, os.WriteFile(filepath.Join(home, "template-marker"), []byte("unexpected"), 0600))
	shim := fmt.Sprintf(`#!/bin/sh
record() {
  while [ "$#" -gt 0 ]; do
    case "$1" in
      -c|-C) shift 2 ;;
      --*) shift ;;
      *) break ;;
    esac
  done
  case "$1" in
    init|check-ref-format|config|hash-object|cat-file|read-tree|update-ref|ls-files|check-attr|rev-parse|symbolic-ref|show-ref) ;;
    *) echo failed >> '%s'; exit 1 ;;
  esac
  [ "$GIT_NO_LAZY_FETCH" = 1 ] && [ "$GIT_CONFIG_NOSYSTEM" = 1 ] && [ "$GIT_CONFIG_GLOBAL" = /dev/null ] && [ -z "$GIT_ALTERNATE_OBJECT_DIRECTORIES" ] && [ -z "$GIT_DIR" ] || exit 1
  echo "$1" >> '%s'
}
record "$@"
exec '%s' "$@"
`, sentinel, log, bin)
	check(t, os.WriteFile(filepath.Join(home, "git"), []byte(shim), 0700))
	for key, value := range map[string]string{
		"PATH": home + ":" + os.Getenv("PATH"), "HOME": home, "XDG_CONFIG_HOME": home, "GIT_TEMPLATE_DIR": home,
		"GIT_CONFIG_GLOBAL": cfg, "GIT_CONFIG_SYSTEM": cfg, "GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "include.path", "GIT_CONFIG_VALUE_0": cfg,
		"GIT_TRACE": sentinel, "GIT_TRACE2_EVENT": sentinel, "GIT_SSH": filepath.Join(home, "hooks/ssh"), "GIT_ASKPASS": filepath.Join(home, "hooks/askpass"),
		"GIT_INDEX_FILE": filepath.Join(home, "bogus"), "GIT_DIR": home, "GIT_WORK_TREE": home, "GIT_COMMON_DIR": home,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES": home, "GIT_OBJECT_DIRECTORY": home, "GIT_ALLOW_PROTOCOL": "file", "GIT_DEFAULT_HASH": "sha256",
	} {
		t.Setenv(key, value)
	}
	dest := filepath.Join(privateDir(t), "local")
	p := prepare(t, f.received, dest)
	check(t, p.Install(t.Context()))
	missing(t, sentinel)
	missing(t, f.marker)
	missing(t, filepath.Join(dest, ".git/template-marker"))
	calls, err := os.ReadFile(log)
	check(t, err)
	if !strings.Contains(string(calls), "hash-object\n") || !strings.Contains(string(calls), "check-attr\n") {
		t.Fatal("missing instrumentation")
	}
}

func TestUncertainAfterMove(t *testing.T) {
	v := example(t, gitraw.SHA1, false).received
	dest := filepath.Join(privateDir(t), "target")
	p := prepare(t, v, dest)
	err := p.install(t.Context(), func(path string) error {
		if path != dest {
			t.Fatal("wrong publication barrier")
		}
		check(t, os.WriteFile(filepath.Join(path, "work"), []byte("mine"), 0600))
		return errors.New("synthetic durability failure")
	})
	if err != ErrUncertain || p.Install(t.Context()) != ErrChanged {
		t.Fatal("lost uncertain outcome")
	}
	check(t, p.Abort(t.Context()))
	missing(t, p.state.path())
	if b, err := os.ReadFile(filepath.Join(dest, "work")); err != nil || string(b) != "mine" {
		t.Fatal("rolled back a visible checkout")
	}
}

func TestCancelWhileWritingObjects(t *testing.T) {
	v := example(t, gitraw.SHA1, false).received
	bin, err := exec.LookPath("git")
	check(t, err)
	home := privateDir(t)
	marker := filepath.Join(home, "started")
	script := fmt.Sprintf(`#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = hash-object ]; then
    echo started > '%s'
    exec /bin/sleep 60
  fi
done
exec '%s' "$@"
`, marker, bin)
	check(t, os.WriteFile(filepath.Join(home, "git"), []byte(script), 0700))
	t.Setenv("PATH", home+":"+os.Getenv("PATH"))
	dir := privateDir(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() {
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if _, err := os.Stat(marker); err == nil {
					cancel()
					return
				}
			}
		}
	}()
	p, err := Stage(ctx, v, v.Range(), filepath.Join(dir, "store"), branch)
	if p != nil || err != ErrCanceled {
		t.Fatalf("interrupted Git write: %v", err)
	}
	list, err := os.ReadDir(dir)
	check(t, err)
	if len(list) != 0 {
		t.Fatal("canceled stage left plaintext")
	}
}

type missingParent struct {
	gitraw.Reader
	parent gitraw.OID
}

func (r missingParent) ReadObject(ctx context.Context, id gitraw.OID) (gitraw.Object, error) {
	if id == r.parent {
		return gitraw.Object{}, gitraw.ErrMissingObject
	}
	return r.Reader.ReadObject(ctx, id)
}

func TestMissingPrefixAndConfigInjection(t *testing.T) {
	ctx := t.Context()
	v := example(t, gitraw.SHA256, true).received
	input := missingParent{v, v.Range().Base}
	if p, err := inventory(ctx, input, v.Range(), bundle.SyntheticLimits()); p != nil || err != ErrInvalid {
		t.Fatal("tip without history returned a write plan")
	}
	p, err := inventory(ctx, v, v.Range(), bundle.SyntheticLimits())
	check(t, err)
	dir := privateDir(t)
	check(t, p.write(ctx, dir, branch))
	f, err := os.OpenFile(filepath.Join(dir, ".git/config"), os.O_APPEND|os.O_WRONLY, 0)
	check(t, err)
	_, err = f.WriteString("[include]\n path = unexpected\n")
	check(t, err)
	check(t, f.Close())
	if err := p.audit(ctx, dir, branch); err != ErrInvalid {
		t.Fatalf("unapproved config: %v", err)
	}
}
