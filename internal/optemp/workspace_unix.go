//go:build darwin || linux

package optemp

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Seams for tests. Production code never changes them.
var (
	getenv    = os.Getenv
	goos      = runtime.GOOS
	geteuid   = os.Geteuid
	available = statfsAvailable
	now       = time.Now
)

const (
	lockName    = "lock"
	traceName   = "trace.log"
	stagingName = "staging.txt"
	opPrefix    = "op-"
	newPrefix   = "new-"
	debugPrefix = "debug-"
	// A crash between creating new-* and renaming it to op-* leaves a
	// directory the sweep removes once it is this old and unlocked.
	newGrace = 10 * time.Minute
)

func statfsAvailable(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	if st.Bsize <= 0 {
		return 0, errors.New("filesystem reports no block size")
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

// Workspace is one invocation's operation directory.
type Workspace struct {
	mu      sync.Mutex
	parent  string
	path    string
	budget  uint64
	debug   bool
	lock    *os.File
	trace   *Trace
	traceF  *os.File
	report  func(string)
	closed  bool
	kept    string
	closeEr error
}

// Open selects the temporary root, sweeps stale workspaces of this user and
// creates op-<random>/ holding its lock for the life of the process.
func Open(ctx context.Context, options Options) (*Workspace, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, fail(KindCancelled, "open workspace", ctx.Err())
	}
	root, budget, err := selectRoot(options)
	if err != nil {
		return nil, err
	}
	parent, err := userParent(root, true)
	if err != nil {
		return nil, err
	}
	_, _ = sweepParent(parent)

	staging, err := os.MkdirTemp(parent, newPrefix)
	if err != nil {
		return nil, fail(KindIO, "create workspace", err)
	}
	lock, err := os.OpenFile(filepath.Join(staging, lockName), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		_ = os.RemoveAll(staging)
		return nil, fail(KindIO, "create workspace lock", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		_ = os.RemoveAll(staging)
		return nil, fail(KindIO, "lock workspace", err)
	}
	// The lock is held before the op- name exists, so a concurrent sweep
	// never sees an op- directory whose owner has not locked it yet.
	path := filepath.Join(parent, opPrefix+strings.TrimPrefix(filepath.Base(staging), newPrefix))
	if err := os.Rename(staging, path); err != nil {
		_ = lock.Close()
		_ = os.RemoveAll(staging)
		return nil, fail(KindIO, "name workspace", err)
	}
	ws := &Workspace{parent: parent, path: path, budget: budget, debug: options.Debug, lock: lock, report: reporterFrom(ctx)}
	if options.Debug {
		f, err := os.OpenFile(filepath.Join(path, traceName), os.O_WRONLY|os.O_CREATE|os.O_EXCL|os.O_APPEND, 0o600)
		if err != nil {
			_, _ = ws.Close(nil)
			return nil, fail(KindIO, "create trace", err)
		}
		ws.traceF = f
		ws.trace = newTrace(f, now)
		ws.trace.Note("root=%s budget=%d", root, budget)
	}
	return ws, nil
}

// Path is the absolute, physical path of the workspace directory.
func (w *Workspace) Path() string { return w.path }

// Budget is the number of bytes the operation may use: 1/16 of the space that
// was available on the root when the workspace was opened.
func (w *Workspace) Budget() uint64 { return w.budget }

// Debug reports whether Close keeps the workspace.
func (w *Workspace) Debug() bool { return w.debug }

// Trace returns the trace of a debug workspace, or nil (a no-op trace).
func (w *Workspace) Trace() *Trace {
	if w == nil {
		return nil
	}
	return w.trace
}

// RecordStaging registers a staging sibling (`.NAME.engram-XXXXXX`,
// `.engram-export-*`, `.engram-review-*`) that the operation creates beside
// its destination. In debug mode the path is appended to staging.txt, so the
// staging sweep keeps it while the debug directory exists and
// `doctor --clean-debug` removes it. Outside debug mode it does nothing.
func (w *Workspace) RecordStaging(path string) error {
	if !IsStagingSibling(path) {
		return fail(KindIO, "record staging sibling", errors.New("not a staging sibling name"))
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return fail(KindIO, "record staging sibling", err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.debug || w.closed {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(w.path, stagingName), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fail(KindIO, "record staging sibling", err)
	}
	_, err = f.WriteString(abs + "\n")
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fail(KindIO, "record staging sibling", err)
	}
	w.trace.Note("staging %s", abs)
	return nil
}

// Close ends the workspace. cause is the error that ended the run, recorded
// in trace.log in debug mode. Without debug the directory is removed and kept
// is "". With debug it is renamed to debug-<UTC timestamp>-<random> in the
// same parent, kept is that path, and the context's reporter (WithReporter)
// is called with it. Close is idempotent and safe for concurrent use; later
// calls return the first result.
func (w *Workspace) Close(cause error) (kept string, err error) {
	if w == nil {
		return "", nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return w.kept, w.closeEr
	}
	w.closed = true
	if w.debug {
		w.trace.Finish(cause)
		if w.traceF != nil {
			_ = w.traceF.Sync()
			_ = w.traceF.Close()
		}
		target := filepath.Join(w.parent, debugPrefix+now().UTC().Format("20060102T150405Z")+"-"+randomSuffix())
		if err := os.Rename(w.path, target); err != nil {
			w.closeEr = fail(KindIO, "keep debug workspace", err)
		} else {
			w.kept = target
		}
		_ = w.lock.Close()
		if w.kept != "" && w.report != nil {
			w.report(w.kept)
		}
		return w.kept, w.closeEr
	}
	// Remove while the lock is still held, so no sweep races the removal.
	if err := os.RemoveAll(w.path); err != nil {
		w.closeEr = fail(KindIO, "remove workspace", err)
	}
	_ = w.lock.Close()
	return "", w.closeEr
}

func randomSuffix() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// selectRoot returns the physical temporary root and the budget on it.
func selectRoot(options Options) (string, uint64, error) {
	minimum := options.minBudget()
	if options.Root != "" {
		root, err := physicalDir(options.Root)
		if err != nil {
			return "", 0, fail(KindCapability, "temporary root "+strconv.Quote(options.Root), err)
		}
		return withBudget(root, minimum)
	}
	if goos == "darwin" {
		if dir := getenv("TMPDIR"); dir != "" {
			root, err := physicalDir(dir)
			if err != nil {
				return "", 0, fail(KindCapability, "temporary root $TMPDIR", err)
			}
			return withBudget(root, minimum)
		}
	}
	if goos == "linux" {
		if dir := getenv("XDG_RUNTIME_DIR"); dir != "" {
			if root, err := physicalDir(dir); err == nil {
				if avail, err := available(root); err == nil && avail/BudgetDivisor >= minimum {
					return root, avail / BudgetDivisor, nil
				}
			}
		}
	}
	root, err := physicalDir("/var/tmp")
	if err != nil {
		return "", 0, fail(KindCapability, "temporary root /var/tmp", err)
	}
	return withBudget(root, minimum)
}

func withBudget(root string, minimum uint64) (string, uint64, error) {
	avail, err := available(root)
	if err != nil {
		return "", 0, fail(KindCapability, "measure "+root, err)
	}
	budget := avail / BudgetDivisor
	if budget < minimum {
		return "", 0, fail(KindCapability, "temporary root "+root+" has a budget of "+strconv.FormatUint(budget, 10)+" bytes, below "+strconv.FormatUint(minimum, 10), ErrTooSmall)
	}
	return root, budget, nil
}

// physicalDir resolves an existing directory to an absolute path without
// symbolic link components (on macOS /tmp becomes /private/tmp).
func physicalDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("not a directory")
	}
	return real, nil
}

func parentName() string { return "engram-" + strconv.Itoa(geteuid()) }

// acceptable reports whether path is a real directory owned by this user with
// mode 0700 exactly.
func acceptable(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
		return false
	}
	if info.Mode().Perm() != 0o700 || info.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == geteuid()
}

// userParent returns the per-user parent below root. The canonical name is
// engram-<uid>. When it exists with another owner, other permissions or as a
// link, an earlier acceptable fallback engram-<uid>-<random> is reused, so
// its stale workspaces stay sweepable; otherwise, when create is set, a fresh
// one is made.
func userParent(root string, create bool) (string, error) {
	canonical := filepath.Join(root, parentName())
	if create {
		if err := os.Mkdir(canonical, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", fail(KindIO, "create "+canonical, err)
		}
	}
	if acceptable(canonical) {
		return canonical, nil
	}
	if fallbacks := fallbackParents(root); len(fallbacks) > 0 {
		return fallbacks[0], nil
	}
	if !create {
		return "", fs.ErrNotExist
	}
	for range 16 {
		candidate := canonical + "-" + randomSuffix()
		err := os.Mkdir(candidate, 0o700)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", fail(KindIO, "create "+candidate, err)
		}
		if !acceptable(candidate) {
			return "", fail(KindIO, "create "+candidate, errors.New("created directory is not private"))
		}
		return candidate, nil
	}
	return "", fail(KindIO, "create per-user directory", errors.New("no unused name"))
}

func fallbackParents(root string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	prefix := parentName() + "-"
	var out []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) && acceptable(filepath.Join(root, entry.Name())) {
			out = append(out, filepath.Join(root, entry.Name()))
		}
	}
	sort.Strings(out)
	return out
}

// existingParents lists every acceptable per-user parent below root.
func existingParents(root string) []string {
	var out []string
	if canonical := filepath.Join(root, parentName()); acceptable(canonical) {
		out = append(out, canonical)
	}
	return append(out, fallbackParents(root)...)
}

// sweepParent removes the unlocked op-* workspaces of one parent, and new-*
// directories older than newGrace. It never touches debug-*.
func sweepParent(parent string) (int, error) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return 0, err
	}
	removed := 0
	var firstErr error
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(parent, name)
		switch {
		case strings.HasPrefix(name, opPrefix):
		case strings.HasPrefix(name, newPrefix):
			info, err := entry.Info()
			if err != nil || now().Sub(info.ModTime()) < newGrace {
				continue
			}
		default:
			continue
		}
		if entry.Type()&fs.ModeSymlink != 0 || !entry.IsDir() {
			continue
		}
		f, err := os.OpenFile(filepath.Join(path, lockName), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err == nil {
			if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
				_ = f.Close()
				continue
			}
		}
		// Holding the stale lock during removal keeps two sweeps from
		// interleaving; the owner is gone, so nothing else uses the directory.
		err = os.RemoveAll(path)
		if f != nil {
			_ = f.Close()
		}
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		removed++
	}
	return removed, firstErr
}

// Sweep removes the workspaces of this user whose lock is not held, below the
// root Options selects. Open calls it; it is exported for tests and doctor.
func Sweep(options Options) (removed int, err error) {
	for _, root := range candidateRoots(options) {
		for _, parent := range existingParents(root) {
			n, sweepErr := sweepParent(parent)
			removed += n
			if sweepErr != nil && err == nil {
				err = fail(KindIO, "sweep "+parent, sweepErr)
			}
		}
	}
	return removed, err
}

// candidateRoots lists every root a workspace of this user may live under:
// the explicit root alone, or all platform defaults that exist. Doctor and
// CleanDebug look at all of them, because the Linux choice depends on free
// space at the time of each invocation.
func candidateRoots(options Options) []string {
	var raw []string
	if options.Root != "" {
		raw = []string{options.Root}
	} else {
		if goos == "darwin" {
			raw = append(raw, getenv("TMPDIR"))
		}
		if goos == "linux" {
			raw = append(raw, getenv("XDG_RUNTIME_DIR"))
		}
		raw = append(raw, "/var/tmp")
	}
	seen := map[string]bool{}
	var out []string
	for _, dir := range raw {
		if dir == "" {
			continue
		}
		root, err := physicalDir(dir)
		if err != nil || seen[root] {
			continue
		}
		seen[root] = true
		out = append(out, root)
	}
	return out
}

func debugDirs(options Options) []string {
	var out []string
	for _, root := range candidateRoots(options) {
		for _, parent := range existingParents(root) {
			entries, err := os.ReadDir(parent)
			if err != nil {
				continue
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), debugPrefix) && entry.IsDir() && entry.Type()&fs.ModeSymlink == 0 {
					out = append(out, filepath.Join(parent, entry.Name()))
				}
			}
		}
	}
	return out
}

func readStaging(debugDir string) []string {
	f, err := os.Open(filepath.Join(debugDir, stagingName))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if filepath.IsAbs(line) && IsStagingSibling(line) {
			out = append(out, filepath.Clean(line))
		}
	}
	return out
}

// ProtectedStaging returns the staging siblings that kept debug directories
// list. A staging-sibling sweep must skip every one of them.
func ProtectedStaging(options Options) map[string]bool {
	out := map[string]bool{}
	for _, dir := range debugDirs(options) {
		for _, path := range readStaging(dir) {
			out[path] = true
		}
	}
	return out
}

// CleanDebug removes every debug-* directory of this user and the staging
// siblings they list. removed counts debug directories.
func CleanDebug(options Options) (removed int, err error) {
	for _, dir := range debugDirs(options) {
		for _, path := range readStaging(dir) {
			if info, statErr := os.Lstat(path); statErr == nil && info.Mode()&fs.ModeSymlink == 0 {
				if rmErr := os.RemoveAll(path); rmErr != nil && err == nil {
					err = fail(KindIO, "remove staging sibling", rmErr)
				}
			}
		}
		if rmErr := os.RemoveAll(dir); rmErr != nil {
			if err == nil {
				err = fail(KindIO, "remove debug directory", rmErr)
			}
			continue
		}
		removed++
	}
	return removed, err
}

// DebugReport counts the debug-* directories of this user and their total
// size in bytes, for doctor.
func DebugReport(options Options) (count int, size int64, err error) {
	for _, dir := range debugDirs(options) {
		count++
		walkErr := filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if entry.Type().IsRegular() {
				if info, infoErr := entry.Info(); infoErr == nil {
					size += info.Size()
				}
			}
			return nil
		})
		if walkErr != nil && err == nil {
			err = fail(KindIO, "measure debug directory", walkErr)
		}
	}
	return count, size, err
}
