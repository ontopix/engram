package userconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func legacyHookSet(path, interpreter, digest string) legacyHookGrant {
	programs := []HookProgram{{Path: path, Interpreter: interpreter, SHA256: digest}}
	return legacyHookGrant{SHA256: HookSetDigest(programs), Hooks: programs}
}

func writeJSON(t *testing.T, name string, value any) {
	t.Helper()
	content, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, append(content, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

type legacyFixture struct {
	trust     *Trust
	directory string
	kept      string // trusted store that still matches, without a checkout identifier
	granted   string // store with a synchronization grant that still matches
	deleted   string // trusted store that no longer exists
	replaced  string // granted store whose checkout identifier changed
	keptSet   legacyHookGrant
}

func newLegacyFixture(t *testing.T) legacyFixture {
	t.Helper()
	trust, base := openTestTrust(t)
	f := legacyFixture{trust: trust, directory: filepath.Dir(trust.Path())}
	f.kept = checkout(t, filepath.Join(base, "kept"))
	f.granted = checkout(t, filepath.Join(base, "granted"))
	f.deleted = checkout(t, filepath.Join(base, "deleted"))
	f.replaced = checkout(t, filepath.Join(base, "replaced"))
	keptIdentity, _ := ResolveFileIdentity(f.kept)
	deletedIdentity, _ := ResolveFileIdentity(f.deleted)
	f.keptSet = legacyHookSet(".engram/hooks/prepare-changeset/10-a.py", "python3", strings.Repeat("a", 64))
	writeJSON(t, filepath.Join(f.directory, LegacyHookTrustFileName), legacyHookDocument{Version: 1, Stores: []legacyHookStores{
		{Identity: keptIdentity, Grants: []legacyHookGrant{f.keptSet}},
		{Identity: deletedIdentity, Grants: []legacyHookGrant{legacyHookSet(".engram/hooks/prepare-changeset/20-b.sh", "sh", strings.Repeat("b", 64))}},
	}})
	grants := []legacySyncGrant{}
	for _, store := range []string{f.granted, f.replaced} {
		clone, err := EstablishClone(store)
		if err != nil {
			t.Fatal(err)
		}
		grants = append(grants, legacySyncGrant{Store: clone.Store, GitDir: clone.GitDir, Branch: "refs/heads/main", Checkout: clone.Checkout,
			Remote: "origin", RemoteRef: "refs/heads/main", URL: "https://user:secret@example.test/m.git", MaxAttempts: 3, GrantedAt: "2026-12-14T12:00:00Z"})
	}
	writeJSON(t, filepath.Join(f.directory, LegacySyncGrantsFileName), legacySyncDocument{Version: 1, Grants: grants})
	if err := os.RemoveAll(f.deleted); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f.replaced, ".git", CheckoutIDName)); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureCheckoutID(f.replaced); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestMigrationDryRunWritesNothing(t *testing.T) {
	f := newLegacyFixture(t)
	migration, err := f.trust.Migrate(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if !migration.DryRun || !migration.Needed || len(migration.Kept) != 2 || len(migration.Dropped) != 2 || len(migration.Renamed) != 0 {
		t.Fatalf("dry run = %#v", migration)
	}
	if len(migration.CheckoutCreated) != 1 || migration.CheckoutCreated[0] != f.kept {
		t.Fatalf("checkout_created = %#v", migration.CheckoutCreated)
	}
	if _, err := os.Lstat(f.trust.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry run created trust.json: %v", err)
	}
	if id, _ := ReadCheckoutID(filepath.Join(f.kept, ".git")); id != "" {
		t.Fatal("dry run created a checkout identifier")
	}
	for _, name := range []string{LegacyHookTrustFileName, LegacySyncGrantsFileName} {
		if _, err := os.Lstat(filepath.Join(f.directory, name)); err != nil {
			t.Fatalf("dry run moved %s: %v", name, err)
		}
	}
}

func TestFirstUseMigratesKeepsMatchingGrantsAndRetiresOldFiles(t *testing.T) {
	f := newLegacyFixture(t)
	// Any read of trust.json is a first use.
	entry, err := f.trust.Lookup(f.kept)
	if err != nil {
		t.Fatal(err)
	}
	if entry == nil || len(entry.Hooks) != 1 || entry.Hooks[0].SHA256 != f.keptSet.SHA256 {
		t.Fatalf("kept hook trust = %#v", entry)
	}
	if id, _ := ReadCheckoutID(filepath.Join(f.kept, ".git")); id == "" || entry.Checkout != id {
		t.Fatalf("migration did not bind the hook grant to a new checkout identifier: %q / %#v", id, entry)
	}
	granted, err := f.trust.Lookup(f.granted)
	if err != nil || granted == nil || len(granted.Sync) != 1 || granted.Sync[0].URL != "https://user:secret@example.test/m.git" {
		t.Fatalf("kept sync grant = %#v, %v", granted, err)
	}
	if replaced, err := f.trust.Lookup(f.replaced); err != nil || replaced != nil {
		t.Fatalf("a grant whose checkout changed survived: %#v, %v", replaced, err)
	}
	for _, name := range []string{LegacyHookTrustFileName, LegacySyncGrantsFileName} {
		if _, err := os.Lstat(filepath.Join(f.directory, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s was not retired: %v", name, err)
		}
		if _, err := os.Lstat(filepath.Join(f.directory, name+MigratedSuffix)); err != nil {
			t.Fatalf("%s%s missing: %v", name, MigratedSuffix, err)
		}
	}
	files, dropped, err := f.trust.Leftovers()
	if err != nil || len(files) != 3 || len(dropped) != 2 {
		t.Fatalf("leftovers = %#v %#v %v", files, dropped, err)
	}
	report, err := os.ReadFile(filepath.Join(f.directory, MigrationReportFileName))
	if err != nil || bytes.Contains(report, []byte("secret")) {
		t.Fatalf("report leaks the URL or is missing: %s %v", report, err)
	}

	// The old files are never read again, whatever they contain.
	writeJSON(t, filepath.Join(f.directory, LegacyHookTrustFileName+MigratedSuffix), map[string]any{"version": 99})
	before, _ := os.ReadFile(f.trust.Path())
	again, err := f.trust.Migrate(t.Context(), false)
	if err != nil || again.Needed {
		t.Fatalf("second migration = %#v, %v", again, err)
	}
	if after, _ := os.ReadFile(f.trust.Path()); !bytes.Equal(before, after) {
		t.Fatal("trust.json changed after migration")
	}

	// A legacy file that reappears beside trust.json is reported, not read.
	writeJSON(t, filepath.Join(f.directory, LegacySyncGrantsFileName), legacySyncDocument{Version: 1, Grants: []legacySyncGrant{}})
	ignored, err := f.trust.Migrate(t.Context(), true)
	if err != nil || len(ignored.Ignored) != 1 {
		t.Fatalf("ignored = %#v, %v", ignored, err)
	}
}

func TestMalformedLegacyRegistryBlocksAuthorization(t *testing.T) {
	trust, base := openTestTrust(t)
	store := checkout(t, filepath.Join(base, "store"))
	writeJSON(t, filepath.Join(filepath.Dir(trust.Path()), LegacyHookTrustFileName), map[string]any{"version": 1, "stores": []any{}, "unexpected": true})
	if _, err := trust.Lookup(store); !errors.Is(err, ErrTrustMalformed) {
		t.Fatalf("lookup = %v, want ErrTrustMalformed", err)
	}
	if _, err := os.Lstat(trust.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a failed migration created trust.json")
	}
}

func TestUnsafeLegacyRegistryIsNeverImported(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits and symlinks")
	}
	setups := map[string]func(t *testing.T, directory, name string){
		"symlink": func(t *testing.T, directory, name string) {
			target := filepath.Join(t.TempDir(), "elsewhere.json")
			writeJSON(t, target, legacySyncDocument{Version: 1, Grants: []legacySyncGrant{}})
			if err := os.Symlink(target, filepath.Join(directory, name)); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
		},
		"group-writable file": func(t *testing.T, directory, name string) {
			path := filepath.Join(directory, name)
			writeJSON(t, path, legacySyncDocument{Version: 1, Grants: []legacySyncGrant{}})
			if err := os.Chmod(path, 0o620); err != nil {
				t.Fatal(err)
			}
		},
		"group-writable directory": func(t *testing.T, directory, name string) {
			writeJSON(t, filepath.Join(directory, name), legacySyncDocument{Version: 1, Grants: []legacySyncGrant{}})
			if err := os.Chmod(directory, 0o770); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, setup := range setups {
		t.Run(name, func(t *testing.T) {
			trust, base := openTestTrust(t)
			store := checkout(t, filepath.Join(base, "store"))
			directory := filepath.Dir(trust.Path())
			if err := os.MkdirAll(directory, 0o700); err != nil {
				t.Fatal(err)
			}
			setup(t, directory, LegacySyncGrantsFileName)
			if _, err := trust.Migrate(t.Context(), true); !errors.Is(err, ErrTrustUnsafe) {
				t.Fatalf("dry run = %v, want ErrTrustUnsafe", err)
			}
			if _, err := trust.Lookup(store); !errors.Is(err, ErrTrustUnsafe) {
				t.Fatalf("lookup = %v, want ErrTrustUnsafe", err)
			}
			if _, err := os.Lstat(trust.Path()); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("an unsafe legacy registry was imported into trust.json")
			}
			if _, err := os.Lstat(filepath.Join(directory, LegacySyncGrantsFileName)); err != nil {
				t.Fatalf("an unsafe legacy registry was renamed: %v", err)
			}
		})
	}
}
