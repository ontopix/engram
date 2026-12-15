//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package clonejournal

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

func TestNoTrustOnFirstUse(t *testing.T) {
	j := fixture(t, false)
	ctx := t.Context()
	_, err := j.Read(ctx)
	want(t, err, ErrState)
	_, err = j.Create(ctx, nil)
	want(t, err, ErrCapability)
	untrusted := j
	untrusted.Pin.Approval = hash("repository supplied")
	_, err = untrusted.Create(ctx, allow)
	want(t, err, ErrInvalid)
	untrusted.Pin.Minimum = evidence.Checkpoint{}
	_, err = untrusted.Create(ctx, allow)
	want(t, err, ErrInvalid)
	untrusted = j
	untrusted.Anchor = nil
	_, err = untrusted.Create(ctx, allow)
	want(t, err, ErrCapability)
	untrusted = j
	untrusted.Now = nil
	_, err = untrusted.Create(ctx, allow)
	want(t, err, ErrCapability)
	s := bootstrap(t, j)
	if _, err := json.Marshal(s); err == nil || strings.Contains(fmt.Sprintf("%+v %#v", j, s), j.Dir) {
		t.Fatal("unredacted state")
	}
	_, err = j.BeginInstall(ctx, s.Generation, short("minimum only"))
	want(t, err, ErrBlocked)
	for _, mutate := range []func(*Pin){
		func(p *Pin) { p.Minimum.Tip = hash("other") },
		func(p *Pin) { p.Destination = hash("other"); p.Minimum.Binding = p.Binding },
		func(p *Pin) { p.Root = hash("other"); p.Minimum.Binding = p.Binding },
		func(p *Pin) { p.Checkout = hash("other") },
		func(p *Pin) { p.Grant.Recipient = hash("other") },
		func(p *Pin) { p.Branch = "refs/heads/other" },
	} {
		copy := j
		mutate(&copy.Pin)
		_, err := copy.Read(ctx)
		want(t, err, ErrState)
	}
}

func TestWholeStateAnchorRejectsRestoreAtIdenticalHead(t *testing.T) {
	for _, name := range []string{"exposure", "installation", "denial"} {
		t.Run(name, func(t *testing.T) {
			j := fixture(t, name == "exposure")
			ctx := t.Context()
			var s State
			if j.Pin.Creation {
				s = prepared(t, j)
			} else {
				s = observed(t, j)
			}
			file := filepath.Join(j.Dir, current)
			old, err := os.ReadFile(file)
			must(t, err)
			previous, err := j.Anchor.Load(ctx)
			must(t, err)
			switch name {
			case "exposure":
				_, err = j.Expose(ctx, s.Generation, compare)
				must(t, err)
			case "installation":
				_, err = j.BeginInstall(ctx, s.Generation, short("install"))
				must(t, err)
			case "denial":
				a, p, path, _ := update(s.Observed.Head)
				_, err = j.Receive(ctx, s.Generation, func(_ context.Context, _ wire.RestrictiveFloor, k Keep) (Audit, error) {
					must(t, k(a, path[:2]))
					must(t, k(p, path[2:]))
					return Audit{}, privateFailure
				})
				want(t, err, ErrInvalid)
			}
			after := read(t, j)
			if after.Observed != s.Observed || after.AuthorizedAt != s.AuthorizedAt || after.Generation <= s.Generation {
				t.Fatal("invalid restore fixture")
			}
			must(t, os.WriteFile(file, old, 0600))
			_, err = j.Read(ctx)
			want(t, err, ErrState)
			_, err = j.Create(ctx, allow)
			want(t, err, ErrState)
			// A coherent image with a matched generation but missing local
			// obligations is also rejected by the full-state digest.
			var doc image
			must(t, json.Unmarshal(old, &doc))
			doc.State.Generation = after.Generation
			forged, err := json.Marshal(doc)
			must(t, err)
			must(t, os.WriteFile(file, forged, 0600))
			_, err = j.Read(ctx)
			want(t, err, ErrState)
			j.Anchor = &slot{seal: previous}
			_, err = j.Read(ctx)
			want(t, err, ErrState)
		})
	}
}

func TestStorageLossCorruptionAndLinks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		damage func(*testing.T, Journal, string)
		want   error
	}{
		{"missing", func(t *testing.T, j Journal, path string) { must(t, os.Remove(path)) }, ErrState},
		{"lost anchor", func(t *testing.T, j Journal, _ string) { j.Anchor.(*slot).unavailable = true }, ErrState},
		{"reset anchor", func(t *testing.T, j Journal, _ string) { j.Anchor.(*slot).seal = Seal{} }, ErrState},
		{"partial", func(t *testing.T, j Journal, path string) { must(t, os.Truncate(path, 15)) }, ErrState},
		{"corrupt", func(t *testing.T, j Journal, path string) { must(t, os.WriteFile(path, []byte("{}"), 0600)) }, ErrState},
		{"oversize", func(t *testing.T, j Journal, path string) { must(t, os.Truncate(path, maxBytes+1)) }, ErrLimit},
		{"public file", func(t *testing.T, j Journal, path string) { must(t, os.Chmod(path, 0644)) }, ErrStorage},
		{"public directory", func(t *testing.T, j Journal, _ string) { must(t, os.Chmod(j.Dir, 0755)) }, ErrStorage},
		{"hard link", func(t *testing.T, j Journal, path string) {
			must(t, os.Link(path, filepath.Join(filepath.Dir(j.Dir), "alias")))
		}, ErrStorage},
		{"symlink", func(t *testing.T, j Journal, path string) {
			alias := filepath.Join(filepath.Dir(j.Dir), "alias")
			must(t, os.Rename(path, alias))
			must(t, os.Symlink(alias, path))
		}, ErrStorage},
		{"stage symlink", func(t *testing.T, j Journal, path string) { must(t, os.Symlink(path, filepath.Join(j.Dir, staged))) }, ErrStorage},
		{"parent link", func(t *testing.T, j Journal, _ string) {
			must(t, os.Rename(j.Dir, j.Dir+"-real"))
			must(t, os.Symlink(j.Dir+"-real", j.Dir))
		}, ErrStorage},
		{"worktree", func(t *testing.T, j Journal, _ string) {
			must(t, os.WriteFile(filepath.Join(filepath.Dir(j.Dir), ".git"), []byte("gitdir: elsewhere"), 0600))
		}, ErrStorage},
		{"bare", func(t *testing.T, j Journal, _ string) {
			must(t, os.Mkdir(filepath.Join(filepath.Dir(j.Dir), "objects"), 0700))
		}, ErrStorage},
		{"foreign files", func(t *testing.T, j Journal, _ string) { must(t, os.Mkdir(filepath.Join(j.Dir, "unexpected"), 0700)) }, ErrStorage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := fixture(t, false)
			bootstrap(t, j)
			tc.damage(t, j, filepath.Join(j.Dir, current))
			_, err := j.Read(t.Context())
			want(t, err, tc.want)
			if _, err = j.Create(t.Context(), allow); err == nil {
				t.Fatal("reinitialized uncertain controller")
			}
		})
	}
}

func TestFlushRejectsUnavailableBarrier(t *testing.T) {
	dir, err := os.Open(fixture(t, false).Dir)
	must(t, err)
	must(t, flush(dir))
	must(t, dir.Close())
	want(t, flush(dir), ErrStorage)
}

func TestReplacedDirectoryCannotCommitUnderOldLock(t *testing.T) {
	j := fixture(t, false)
	s := bootstrap(t, j)
	locked := j.Dir + "-locked"
	out, err := j.Receive(t.Context(), s.Generation, func(_ context.Context, _ wire.RestrictiveFloor, _ Keep) (Audit, error) {
		must(t, os.Rename(j.Dir, locked))
		must(t, os.Mkdir(j.Dir, 0700))
		return audited(j.Pin.Minimum), nil
	})
	want(t, err, ErrStorage)
	j.Dir = locked
	if out.Generation != 0 || !read(t, j).Receiving {
		t.Fatal("directory replacement cleared the receiving marker")
	}
}

func TestUncertainStorageNeverReturnsDispatchSuccess(t *testing.T) {
	for _, phase := range []string{"write", "before CAS", "after CAS"} {
		t.Run(phase, func(t *testing.T) {
			j := fixture(t, true)
			s := prepared(t, j)
			a := j.Anchor.(*slot)
			a.failBefore = phase == "before CAS"
			a.failAfter = phase == "after CAS"
			stage := filepath.Join(j.Dir, staged)
			out, err := j.Expose(t.Context(), s.Generation, func(ctx context.Context, p Pin, c Creation, r Release) (Comparison, error) {
				if phase == "write" {
					must(t, os.WriteFile(stage, []byte("untouched"), 0600))
				}
				return compare(ctx, p, c, r)
			})
			if err == nil || out.Generation != 0 {
				t.Fatal("uncertain write allowed handoff")
			}
			a.failBefore, a.failAfter = false, false
			if phase == "write" {
				b, err := os.ReadFile(stage)
				must(t, err)
				if !bytes.Equal(b, []byte("untouched")) {
					t.Fatal("overwrote unexpected stage")
				}
			}
			if phase != "after CAS" {
				_, err := j.Read(t.Context())
				want(t, err, ErrState)
				return
			}
			// Restart after durable external acceptance, before local rename.
			s = read(t, j)
			if s.ExposedAt == 0 || s.Receipt != "" {
				t.Fatal("lost possible exposure")
			}
			_, err = j.Expose(t.Context(), s.Generation, compare)
			want(t, err, ErrBlocked)
		})
	}
}

func TestConcurrentWritersAndStaleGeneration(t *testing.T) {
	j := fixture(t, false)
	s := observed(t, j)
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for n := range cap(results) {
		wg.Go(func() {
			_, err := j.BeginInstall(t.Context(), s.Generation, short(fmt.Sprint(n)))
			results <- err
		})
	}
	wg.Wait()
	close(results)
	wins := 0
	for err := range results {
		if err == nil {
			wins++
		} else {
			want(t, err, ErrChanged)
		}
	}
	if wins != 1 || !read(t, j).Installation.pending() {
		t.Fatal("exclusive generation violated")
	}
	_, err := j.BeginInstall(t.Context(), s.Generation, short("retry"))
	want(t, err, ErrChanged)
}
