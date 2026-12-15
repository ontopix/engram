//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/outergit"
)

// Only constants and aggregate counters go into the report. Never trace Git,
// its arguments, provider diagnostics, environment, paths or private receipts.
type budgetMeter struct {
	t       *testing.T
	counter string
	end     time.Time
}

func budgetStart(t *testing.T) *budgetMeter {
	t.Helper()
	if os.Getenv("ENGRAM_TEST_NATIVE_CROSS") != "1" {
		t.Skip("requires explicit native laboratory opt-in")
	}
	if os.Getenv("ENGRAM_ED25519_LAB_SHA256") != "fc64d64878f488ce7416844bb55fe72c842459c5bc4b707bc368aabeca732f36" {
		t.Fatal("unapproved point checker pin")
	}
	dir := private(t)
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("TMPDIR", dir)
	// Count only PATH-resolved top-level invocations. The pinned localbare
	// Git and absolute-path fixture calls intentionally bypass this shim.
	path := filepath.Join(dir, "calls")
	budgetOK(t, os.WriteFile(path, nil, 0600))
	// One fixed marker per invocation. Distinguish the bundle quarantine
	// import from other Git starts without recording any arguments.
	script := "#!/bin/sh\nmark=.\nfor arg do if [ \"$arg\" = index-pack ]; then mark=i; break; fi; done\n" +
		"printf %s \"$mark\" >> '" + path + "' || exit 1\nexec /usr/bin/git \"$@\"\n"
	budgetOK(t, os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0700))
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	return &budgetMeter{t, path, time.Now().Add(20 * time.Minute)}
}

func (m *budgetMeter) imports() int {
	m.t.Helper()
	raw, err := os.ReadFile(m.counter)
	budgetOK(m.t, err)
	return bytes.Count(raw, []byte{'i'})
}

func budgetOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("budget operation failed (%T)", err)
	}
}

func budgetLimits() bundle.Limits {
	return bundle.Limits{
		PackageBytes: 2 << 20, ObjectBytes: 512 << 10, ExpandedBytes: 32 << 20, DiskBytes: 32 << 20,
		Objects: 256, Reads: 10000, Commits: 32, Records: 16, Timeout: 45 * time.Second,
	}
}

func (m *budgetMeter) phase(name string, run func()) time.Duration {
	t := m.t
	t.Helper()
	if time.Now().After(m.end) {
		t.Fatal("lab time budget exhausted before phase")
	}
	before, err := os.Stat(m.counter)
	budgetOK(t, err)
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	start := time.Now()
	run()
	elapsed := time.Since(start)
	runtime.ReadMemStats(&b)
	var usage syscall.Rusage
	budgetOK(t, syscall.Getrusage(syscall.RUSAGE_SELF, &usage))
	after, err := os.Stat(m.counter)
	budgetOK(t, err)
	if after.Size() < before.Size() || after.Size() > 50000 || time.Now().After(m.end) {
		t.Fatal("lab process or time budget exhausted")
	}
	t.Logf("budget phase=%s elapsed_us=%d path_git=%d go_alloc_bytes=%d self_peak_rss_bytes=%d",
		name, elapsed.Microseconds(), after.Size()-before.Size(), b.TotalAlloc-a.TotalAlloc, usage.Maxrss)
	return elapsed
}

func budgetSummary(t *testing.T, name string, samples []time.Duration) {
	slices.Sort(samples)
	n := len(samples)
	t.Logf("budget summary=%s samples=%d median_us=%d p95_us=%d", name, n, samples[n/2].Microseconds(), samples[(95*n+99)/100-1].Microseconds())
}

// Logical snapshot of regular files in a single disposable directory.
// The caller never walks a parent shared with other experiments.
func budgetDisk(t *testing.T, dir string) int64 {
	t.Helper()
	var total int64
	entries := 0
	budgetOK(t, filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		entries++
		if err != nil || entries > 2048 {
			return ErrAudit
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > (32<<20)-total {
			return ErrAudit
		}
		total += info.Size()
		return nil
	}))
	return total
}

// Count raw inbound frames consumed during handoff, independently from
// the compressed outgoing PACK. Preserve the receiver's exact reader type.
type budgetTransport struct {
	outergit.Transport
	packBytes int
	reads     int
	received  int64
}

type budgetRead struct {
	io.ReadCloser
	m *budgetTransport
}

func (b budgetRead) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.m.received += int64(n)
	return n, err
}

func (m *budgetTransport) Objects(ctx context.Context, b outergit.Binding, tip string) (io.ReadCloser, error) {
	r, err := m.Transport.Objects(ctx, b, tip)
	if err != nil {
		return nil, err
	}
	m.reads++
	return budgetRead{r, m}, nil
}

func (m *budgetTransport) CompareAndSwap(ctx context.Context, u outergit.Update, src io.Reader) (outergit.LocalResult, error) {
	r, ok := src.(interface{ Len() int })
	if !ok || m.packBytes != 0 || u.Kind != outergit.Data || r.Len() < 12 || r.Len() > 2<<20 {
		return outergit.LocalResult{}, ErrTrust
	}
	m.packBytes = r.Len()
	result, err := m.Transport.CompareAndSwap(ctx, u, src)
	if err == nil && r.Len() != 0 {
		return result, ErrAudit
	}
	return result, err
}
