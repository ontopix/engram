package attachment

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/lockidentity"
)

func TestAttachDetachPreserveSurroundingBytes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	project := filepath.Join(root, "project")
	first := filepath.Join(root, "first")
	second := filepath.Join(root, "second")
	for _, directory := range []string{project, first, second} {
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	memoryFile := filepath.Join(project, "MEMORY.md")
	if err := os.WriteFile(memoryFile, []byte("before\n\nafter\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	// Set the initial mode explicitly even when the caller uses umask 077.
	if err := os.Chmod(memoryFile, 0o640); err != nil {
		t.Fatal(err)
	}

	attached, err := Attach(project, memoryFile, second)
	if err != nil || !attached.Changed {
		t.Fatalf("first attach = %#v, %v", attached, err)
	}
	attached, err = Attach(project, memoryFile, first)
	if err != nil || !attached.Changed {
		t.Fatalf("second attach = %#v, %v", attached, err)
	}
	unchanged, err := Attach(project, memoryFile, first)
	if err != nil || unchanged.Changed {
		t.Fatalf("idempotent attach = %#v, %v", unchanged, err)
	}
	data, err := os.ReadFile(memoryFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), "before\n\nafter\n\n") {
		t.Fatalf("surrounding prefix changed: %q", data)
	}
	block, present, err := parse(data)
	if err != nil || !present {
		t.Fatalf("parse attached block: present=%v error=%v\n%s", present, err, data)
	}
	wantStores := []string{"../first", "../second"}
	if len(block.stores) != 2 || block.stores[0].Path != wantStores[0] || block.stores[1].Path != wantStores[1] {
		t.Fatalf("stores = %#v, want sorted %#v", block.stores, wantStores)
	}
	if strings.Count(string(data), OpenMarker) != 1 || strings.Count(string(data), CloseMarker) != 1 {
		t.Fatalf("owned markers = %q", data)
	}

	detached, err := Detach(project, memoryFile, first)
	if err != nil || !detached.Changed {
		t.Fatalf("first detach = %#v, %v", detached, err)
	}
	detached, err = Detach(project, memoryFile, second)
	if err != nil || !detached.Changed {
		t.Fatalf("last detach = %#v, %v", detached, err)
	}
	final, err := os.ReadFile(memoryFile)
	if err != nil {
		t.Fatal(err)
	}
	empty, err := encode([]attachedStore{})
	if err != nil {
		t.Fatal(err)
	}
	wantFinal := "before\n\nafter\n\n" + string(empty)
	if string(final) != wantFinal {
		t.Fatalf("detach changed surrounding bytes: %q, want %q", final, wantFinal)
	}
	info, err := os.Stat(memoryFile)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %o", info.Mode().Perm())
	}
}

func TestReadOptionalPinsOriginalIdentity(t *testing.T) {
	parent := t.TempDir()
	name := filepath.Join(parent, "AGENTS.md")
	displacedName := filepath.Join(parent, "AGENTS-displaced.md")
	want := []byte("same bytes\n")
	if err := os.WriteFile(name, want, 0o640); err != nil {
		t.Fatal(err)
	}
	got, original, err := readOptional(name)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("readOptional = %q, %#v, %v", got, original, err)
	}
	if err := os.Rename(name, displacedName); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, want, 0o640); err != nil {
		t.Fatal(err)
	}
	replacement, err := os.Lstat(name)
	if err != nil || os.SameFile(original, replacement) {
		t.Fatalf("entrypoint identity followed replacement: %v", err)
	}
	displaced, err := os.Lstat(displacedName)
	if err != nil || !os.SameFile(original, displaced) {
		t.Fatalf("entrypoint identity lost displaced original: %v", err)
	}
}

func TestAttachCreatesDefaultMemoryManifest(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	project := filepath.Join(root, "project")
	store := filepath.Join(root, "store")
	for _, directory := range []string{project, store} {
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	result, err := Attach(project, "", store)
	if err != nil {
		t.Fatal(err)
	}
	canonicalProject, err := CanonicalStore(project)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Changed || result.MemoryFile != filepath.Join(canonicalProject, "MEMORY.md") {
		t.Fatalf("result = %#v", result)
	}
	data, err := os.ReadFile(result.MemoryFile)
	if err != nil {
		t.Fatal(err)
	}
	canonicalStore, err := CanonicalStore(store)
	if err != nil {
		t.Fatal(err)
	}
	want, err := encode([]attachedStore{describeStore(canonicalProject, canonicalStore)})
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(want) {
		t.Fatalf("memory manifest = %q, want %q", data, want)
	}
}

func TestReconcileManagedReplacesOnlyManagedNamespace(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	managed := filepath.Join(project, ".memory")
	external := filepath.Join(root, "external")
	oldStore := filepath.Join(managed, "old")
	newStore := filepath.Join(managed, "new")
	for _, directory := range []string{project, managed, external, oldStore, newStore} {
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Attach(project, "", external); err != nil {
		t.Fatal(err)
	}
	if _, err := Attach(project, "", oldStore); err != nil {
		t.Fatal(err)
	}

	planned, err := PlanManaged(project, "", managed, []string{newStore})
	if err != nil || !planned.Changed {
		t.Fatalf("plan = %#v, %v", planned, err)
	}
	result, err := ReconcileManaged(project, "", managed, []string{newStore})
	if err != nil || !result.Changed {
		t.Fatalf("reconcile = %#v, %v", result, err)
	}
	data, err := os.ReadFile(filepath.Join(project, "MEMORY.md"))
	if err != nil {
		t.Fatal(err)
	}
	block, present, err := parse(data)
	if err != nil || !present || len(block.stores) != 2 {
		t.Fatalf("block = %#v, present=%v, error=%v", block, present, err)
	}
	want := []string{"../external", ".memory/new"}
	got := []string{block.stores[0].Path, block.stores[1].Path}
	sort.Strings(want)
	if got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("stores = %v, want %v", got, want)
	}
	unchanged, err := ReconcileManaged(project, "", managed, []string{newStore})
	if err != nil || unchanged.Changed {
		t.Fatalf("idempotent reconcile = %#v, %v", unchanged, err)
	}
	if _, err := os.Stat(oldStore); err != nil {
		t.Fatalf("removed attachment deleted store: %v", err)
	}
}

func TestPlanManagedCreatesEmptyRegistryWithoutManagedDirectory(t *testing.T) {
	project := t.TempDir()
	managed := filepath.Join(project, ".memory")
	planned, err := PlanManaged(project, "", managed, nil)
	if err != nil || !planned.Changed {
		t.Fatalf("plan = %#v, %v", planned, err)
	}
	if _, err := os.Stat(filepath.Join(project, "MEMORY.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("plan wrote memory manifest: %v", err)
	}
	result, err := ReconcileManaged(project, "", managed, nil)
	if err != nil || !result.Changed {
		t.Fatalf("reconcile = %#v, %v", result, err)
	}
	data, err := os.ReadFile(filepath.Join(project, "MEMORY.md"))
	if err != nil {
		t.Fatal(err)
	}
	block, present, err := parse(data)
	if err != nil || !present || block.stores == nil || len(block.stores) != 0 {
		t.Fatalf("empty block = %#v, present=%v, error=%v", block, present, err)
	}
}

func TestReconcileManagedOwnsLexicalPathsBelowManagedNamespace(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	managed := filepath.Join(project, ".memory")
	external := filepath.Join(root, "external")
	for _, directory := range []string{project, managed, external} {
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(managed, "alias")
	if err := os.Symlink(external, alias); err != nil {
		t.Fatal(err)
	}
	original, err := encode([]attachedStore{describeStore(project, alias)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "MEMORY.md"), original, 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := ReconcileManaged(project, "", managed, nil)
	if err != nil || !result.Changed {
		t.Fatalf("reconcile = %#v, %v", result, err)
	}
	data, err := os.ReadFile(filepath.Join(project, "MEMORY.md"))
	block, present, parseErr := parse(data)
	if err != nil || parseErr != nil || !present || len(block.stores) != 0 {
		t.Fatalf("registry = %q, block=%#v, error=%v/%v", data, block, err, parseErr)
	}
}

func TestMalformedOwnedBlockIsNeverRepaired(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	project := filepath.Join(root, "project")
	store := filepath.Join(root, "store")
	for _, directory := range []string{project, store} {
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	entrypoint := filepath.Join(project, "AGENTS.md")
	original := []byte(OpenMarker + "\nnot the owned body\n" + CloseMarker + "\n")
	if err := os.WriteFile(entrypoint, original, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Attach(project, entrypoint, store); !errors.Is(err, ErrMalformedBlock) {
		t.Fatalf("error = %v", err)
	}
	got, err := os.ReadFile(entrypoint)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(original) {
		t.Fatalf("malformed entrypoint changed: %q", got)
	}
}

func TestDuplicateManifestJSONFieldIsRejected(t *testing.T) {
	block, err := encode([]attachedStore{{Path: "../memory", README: "../memory/README.md"}})
	if err != nil {
		t.Fatal(err)
	}
	malformed := bytes.Replace(block, []byte(`"version": 1,`), []byte(`"version": 1, "version": 1,`), 1)
	if _, _, err := parse(malformed); !errors.Is(err, ErrMalformedBlock) {
		t.Fatalf("error=%v, want malformed block", err)
	}
}

func TestDuplicatePhysicalIdentityIsRejected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic-link setup requires platform privileges")
	}
	t.Parallel()
	root := t.TempDir()
	project := filepath.Join(root, "project")
	store := filepath.Join(root, "store")
	alias := filepath.Join(root, "alias")
	for _, directory := range []string{project, store} {
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(store, alias); err != nil {
		t.Fatal(err)
	}
	block, err := encode([]attachedStore{describeStore(project, store), describeStore(project, alias)})
	if err != nil {
		t.Fatal(err)
	}
	entrypoint := filepath.Join(project, "AGENTS.md")
	if err := os.WriteFile(entrypoint, block, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Detach(project, entrypoint, store); !errors.Is(err, ErrMalformedBlock) {
		t.Fatalf("error = %v", err)
	}
}

func TestMemoryFileMustStayBelowProject(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	if _, err := ResolveMemoryFile(project, filepath.Join("..", "MEMORY.md")); err == nil {
		t.Fatal("path escape accepted")
	}
}

func TestCooperatingLockRejectsConcurrentUpdate(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	project := filepath.Join(root, "project")
	store := filepath.Join(root, "store")
	for _, directory := range []string{project, store} {
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	entrypoint := filepath.Join(project, "AGENTS.md")
	if err := os.WriteFile(entrypoint+".engram.lock", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Attach(project, entrypoint, store); !errors.Is(err, ErrBusy) {
		t.Fatalf("error = %v", err)
	}
}

func TestDetachCanRemoveAStaleMissingPath(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	project := filepath.Join(root, "project")
	store := filepath.Join(root, "store")
	for _, directory := range []string{project, store} {
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	attached, err := Attach(project, "", store)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(store); err != nil {
		t.Fatal(err)
	}
	detached, err := Detach(project, attached.MemoryFile, store)
	if err != nil || !detached.Changed {
		t.Fatalf("detach = %#v, %v", detached, err)
	}
}

func TestUpdaterReportsPostMutationEffects(t *testing.T) {
	fault := errors.New("injected attachment fault")
	tests := []struct {
		name             string
		configure        func(*Updater)
		wantDurable      bool
		wantRecovery     bool
		wantLockResidual bool
	}{
		{
			name: "after rename",
			configure: func(updater *Updater) {
				updater.afterRename = func(string) error { return fault }
			},
		},
		{
			name: "after directory sync",
			configure: func(updater *Updater) {
				updater.afterSync = func(string) error { return fault }
			},
			wantDurable: true,
		},
		{
			name: "after release without residual lock",
			configure: func(updater *Updater) {
				updater.afterRelease = func(string) error { return fault }
			},
			wantDurable: true,
		},
		{
			name: "lock removal failure",
			configure: func(updater *Updater) {
				updater.beforeRemove = func(string) error { return fault }
			},
			wantDurable:      true,
			wantRecovery:     true,
			wantLockResidual: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			project := filepath.Join(root, "project")
			store := filepath.Join(root, "store")
			for _, directory := range []string{project, store} {
				if err := os.Mkdir(directory, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			entrypoint := filepath.Join(project, "AGENTS.md")
			updater := NewUpdater()
			test.configure(updater)
			result, err := updater.Attach(project, entrypoint, store)
			if err == nil || result != (Result{}) {
				t.Fatalf("result=%#v error=%v", result, err)
			}
			effect, ok := EffectOf(err)
			if !ok || effect.Durable != test.wantDurable || effect.RecoveryRequired != test.wantRecovery {
				t.Fatalf("effect=%#v present=%v error=%v", effect, ok, err)
			}
			content, readErr := os.ReadFile(entrypoint)
			if readErr != nil || !bytes.Contains(content, []byte(OpenMarker)) {
				t.Fatalf("published entrypoint=%q error=%v", content, readErr)
			}
			_, lockErr := os.Lstat(entrypoint + ".engram.lock")
			if test.wantLockResidual && lockErr != nil {
				t.Fatalf("residual lock missing: %v", lockErr)
			}
			if !test.wantLockResidual && !errors.Is(lockErr, os.ErrNotExist) {
				t.Fatalf("unexpected residual lock: %v", lockErr)
			}
		})
	}
}

func TestUpdaterDoesNotInventEffectAfterUnchangedRelease(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	project := filepath.Join(root, "project")
	store := filepath.Join(root, "store")
	for _, directory := range []string{project, store} {
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	entrypoint := filepath.Join(project, "AGENTS.md")
	if _, err := Attach(project, entrypoint, store); err != nil {
		t.Fatal(err)
	}
	fault := errors.New("injected release fault")
	updater := NewUpdater()
	updater.afterRelease = func(string) error { return fault }
	result, err := updater.Attach(project, entrypoint, store)
	if !errors.Is(err, fault) || result != (Result{}) {
		t.Fatalf("result=%#v error=%v", result, err)
	}
	if effect, ok := EffectOf(err); ok {
		t.Fatalf("invented effect=%#v error=%v", effect, err)
	}
	if _, statErr := os.Lstat(entrypoint + ".engram.lock"); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("lock remains: %v", statErr)
	}
}

func TestUpdaterResidualLockWithoutPublicationIsNotDurable(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	project := filepath.Join(root, "project")
	store := filepath.Join(root, "store")
	for _, directory := range []string{project, store} {
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	entrypoint := filepath.Join(project, "AGENTS.md")
	if _, err := Attach(project, entrypoint, store); err != nil {
		t.Fatal(err)
	}
	updater := NewUpdater()
	updater.beforeRemove = func(string) error { return errors.New("injected lock removal failure") }
	result, err := updater.Attach(project, entrypoint, store)
	if err == nil || result != (Result{}) {
		t.Fatalf("result=%#v error=%v", result, err)
	}
	effect, ok := EffectOf(err)
	if !ok || effect.Durable || !effect.RecoveryRequired {
		t.Fatalf("effect=%#v present=%v error=%v", effect, ok, err)
	}
}

func TestUpdaterIdentityEstablishFailureLeavesRecoveryRequiredLock(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	project := filepath.Join(root, "project")
	store := filepath.Join(root, "store")
	for _, directory := range []string{project, store} {
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	entrypoint := filepath.Join(project, "AGENTS.md")
	fault := errors.New("injected identity establishment failure")
	updater := NewUpdater()
	updater.establishLockIdentity = func(*os.File) (lockidentity.Identity, error) {
		return lockidentity.Identity{}, fault
	}

	result, err := updater.Attach(project, entrypoint, store)
	if !errors.Is(err, fault) || result != (Result{}) {
		t.Fatalf("result=%#v error=%v", result, err)
	}
	effect, ok := EffectOf(err)
	if !ok || effect.Durable || !effect.RecoveryRequired {
		t.Fatalf("effect=%#v present=%v error=%v", effect, ok, err)
	}
	lockInfo, statErr := os.Lstat(entrypoint + ".engram.lock")
	if statErr != nil || !lockInfo.Mode().IsRegular() {
		t.Fatalf("recovery lock info=%#v error=%v", lockInfo, statErr)
	}
	if _, retryErr := acquireLock(entrypoint + ".engram.lock"); !errors.Is(retryErr, ErrBusy) {
		t.Fatalf("retry error=%v, want ErrBusy", retryErr)
	}
	if _, statErr := os.Lstat(entrypoint); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("entrypoint was published: %v", statErr)
	}
}

func TestLockReleaseDoesNotClaimANextOwnerAsResidual(t *testing.T) {
	t.Parallel()
	name := filepath.Join(t.TempDir(), "entrypoint.engram.lock")
	first, err := acquireLock(name)
	if err != nil {
		t.Fatal(err)
	}
	var next *lockFile
	residual, err := first.release(nil, func(string) error {
		var acquireErr error
		next, acquireErr = acquireLock(name)
		return acquireErr
	})
	if err != nil || residual || next == nil {
		t.Fatalf("residual=%v next=%#v error=%v", residual, next, err)
	}
	if _, err := next.release(nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestLockReleaseNeverUnlinksAReplacementOwner(t *testing.T) {
	t.Parallel()
	name := filepath.Join(t.TempDir(), "entrypoint.engram.lock")
	first, err := acquireLock(name)
	if err != nil {
		t.Fatal(err)
	}
	var next *lockFile
	residual, err := first.release(func(string) error {
		if removeErr := os.Remove(name); removeErr != nil {
			return removeErr
		}
		var acquireErr error
		next, acquireErr = acquireLock(name)
		return acquireErr
	}, nil)
	if err == nil || residual || next == nil || !errors.Is(err, ErrBusy) {
		t.Fatalf("residual=%v next=%#v error=%v", residual, next, err)
	}
	owned, statErr := next.file.Stat()
	current, pathErr := os.Lstat(name)
	if statErr != nil || pathErr != nil || !os.SameFile(owned, current) {
		t.Fatalf("replacement owner was unlinked: stat=%v path=%v", statErr, pathErr)
	}
	if _, err := next.release(nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestUpdaterDetachCannotSucceedWithResidualLock(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	project := filepath.Join(root, "project")
	store := filepath.Join(root, "store")
	for _, directory := range []string{project, store} {
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	attached, err := Attach(project, "", store)
	if err != nil {
		t.Fatal(err)
	}
	updater := NewUpdater()
	updater.beforeRemove = func(string) error { return errors.New("injected lock removal failure") }
	result, err := updater.Detach(project, attached.MemoryFile, store)
	if err == nil || result != (Result{}) {
		t.Fatalf("result=%#v error=%v", result, err)
	}
	effect, ok := EffectOf(err)
	if !ok || !effect.Durable || !effect.RecoveryRequired {
		t.Fatalf("effect=%#v present=%v error=%v", effect, ok, err)
	}
	if _, err := os.Lstat(attached.MemoryFile + ".engram.lock"); err != nil {
		t.Fatalf("residual lock missing: %v", err)
	}
	if content, readErr := os.ReadFile(attached.MemoryFile); readErr != nil || !bytes.Contains(content, []byte(`"stores": []`)) {
		t.Fatalf("detachment was not published: %q %v", content, readErr)
	}
}
