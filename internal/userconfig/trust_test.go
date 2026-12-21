package userconfig

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// checkout creates a minimal worktree: a directory with its own .git.
func checkout(t *testing.T, root string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func openTestTrust(t *testing.T) (*Trust, string) {
	t.Helper()
	base := t.TempDir()
	trust, err := OpenTrust(filepath.Join(base, "config", "engram", TrustFileName))
	if err != nil {
		t.Fatal(err)
	}
	return trust, base
}

func copyTree(t *testing.T, source, target string) {
	t.Helper()
	err := filepath.Walk(source, func(name string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(source, name)
		if err != nil {
			return err
		}
		destination := filepath.Join(target, relative)
		if info.IsDir() {
			return os.MkdirAll(destination, info.Mode().Perm())
		}
		content, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		return os.WriteFile(destination, content, info.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
}

func testSyncGrant() SyncGrant {
	return SyncGrant{Branch: "refs/heads/main", Remote: "origin", RemoteRef: "refs/heads/main",
		URL: "https://example.test/memory.git", MaxAttempts: 3, GrantedAt: "2026-12-21T10:46:03Z"}
}

func putSync(t *testing.T, trust *Trust, store string) Clone {
	t.Helper()
	clone, err := EstablishClone(store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := trust.Update(t.Context(), func(document *TrustDocument) (bool, error) {
		entry := document.Entry(clone, time.Now())
		entry.Sync = append(entry.Sync, testSyncGrant())
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	return clone
}

func TestEncryptionSetShowUnsetAndPrecedence(t *testing.T) {
	trust, base := openTestTrust(t)
	store := checkout(t, filepath.Join(base, "store"))
	if setting, err := trust.Encryption(store); err != nil || setting != nil {
		t.Fatalf("initial = %#v, %v", setting, err)
	}
	user := Preferences{
		EncryptionPrivateKey:  Setting{Key: "encryption.private-key", Value: "/keys/user.key", Source: SourceConfig},
		EncryptionPasswordEnv: Setting{Key: "encryption.password-env", Value: "USER_PASSWORD", Source: SourceConfig},
	}
	if key, env, source, err := trust.DefaultEncryption(store, user); err != nil || key != "/keys/user.key" || env != "USER_PASSWORD" || source != SourceUser {
		t.Fatalf("user default = %q %q %q %v", key, env, source, err)
	}
	if key, _, source, err := trust.DefaultEncryption(store, Preferences{}); err != nil || key != "" || source != "" {
		t.Fatalf("no default = %q %q %v", key, source, err)
	}

	relative := filepath.Join("keys", "clone.key")
	t.Chdir(base)
	changed, err := trust.SetEncryption(t.Context(), store, relative, "CLONE_PASSWORD")
	if err != nil || !changed {
		t.Fatalf("set = %t, %v", changed, err)
	}
	if again, err := trust.SetEncryption(t.Context(), store, relative, "CLONE_PASSWORD"); err != nil || again {
		t.Fatalf("idempotent set = %t, %v", again, err)
	}
	setting, err := trust.Encryption(store)
	resolvedBase, _ := filepath.EvalSymlinks(base)
	if err != nil || setting == nil || (setting.PrivateKey != filepath.Join(base, relative) && setting.PrivateKey != filepath.Join(resolvedBase, relative)) || setting.PasswordEnv != "CLONE_PASSWORD" {
		t.Fatalf("setting = %#v, %v", setting, err)
	}
	if !filepath.IsAbs(setting.PrivateKey) {
		t.Fatalf("stored key path %q is not absolute", setting.PrivateKey)
	}
	if key, env, source, err := trust.DefaultEncryption(store, user); err != nil || key != setting.PrivateKey || env != "CLONE_PASSWORD" || source != SourceClone {
		t.Fatalf("clone default = %q %q %q %v", key, env, source, err)
	}
	if _, err := trust.SetEncryption(t.Context(), store, relative, "ENGRAM_PASSWORD"); err == nil {
		t.Fatal("a reserved password variable was accepted")
	}
	content, err := os.ReadFile(trust.Path())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(content, []byte("password\"")) && !bytes.Contains(content, []byte("password_env")) {
		t.Fatalf("trust.json stores a password: %s", content)
	}
	if removed, err := trust.UnsetEncryption(t.Context(), store); err != nil || !removed {
		t.Fatalf("unset = %t, %v", removed, err)
	}
	if removed, err := trust.UnsetEncryption(t.Context(), store); err != nil || removed {
		t.Fatalf("second unset = %t, %v", removed, err)
	}
	document, err := trust.Read()
	if err != nil || len(document.Clones) != 0 {
		t.Fatalf("an entry that grants nothing must be dropped: %#v, %v", document, err)
	}
}

func TestEntriesMatchOnlyTheSameClone(t *testing.T) {
	trust, base := openTestTrust(t)
	store := checkout(t, filepath.Join(base, "store"))
	if _, err := trust.SetEncryption(t.Context(), store, "/keys/me.key", ""); err != nil {
		t.Fatal(err)
	}
	putSync(t, trust, store)

	// cp -r carries the checkout identifier but not the inodes.
	copied := filepath.Join(base, "copy")
	copyTree(t, store, copied)
	original, _ := ResolveClone(store)
	clone, err := ResolveClone(copied)
	if err != nil || clone.Checkout != original.Checkout || clone.Checkout == "" {
		t.Fatalf("copied clone = %#v, %v", clone, err)
	}
	if entry, err := trust.Lookup(copied); err != nil || entry != nil {
		t.Fatalf("cp -r copy inherited authorizations: %#v, %v", entry, err)
	}
	if key, _, source, err := trust.DefaultEncryption(copied, Preferences{}); err != nil || key != "" || source != "" {
		t.Fatalf("cp -r copy inherited the default key: %q %q %v", key, source, err)
	}

	// A new clone at the same path has another checkout identifier and
	// another directory object.
	if err := os.RemoveAll(store); err != nil {
		t.Fatal(err)
	}
	checkout(t, store)
	if entry, err := trust.Lookup(store); err != nil || entry != nil {
		t.Fatalf("recreated clone inherited authorizations: %#v, %v", entry, err)
	}
	if _, err := EstablishClone(store); err != nil {
		t.Fatal(err)
	}
	if entry, err := trust.Lookup(store); err != nil || entry != nil {
		t.Fatalf("recreated clone with a new identifier inherited authorizations: %#v, %v", entry, err)
	}
}

func TestLinkedWorktreeHasItsOwnIdentity(t *testing.T) {
	_, base := openTestTrust(t)
	main := checkout(t, filepath.Join(base, "main"))
	admin := filepath.Join(main, ".git", "worktrees", "linked")
	if err := os.MkdirAll(admin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(admin, "commondir"), []byte("../..\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(base, "linked")
	if err := os.MkdirAll(linked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(linked, ".git"), []byte("gitdir: "+admin+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gotAdmin, common, err := GitDirs(linked)
	if err != nil || gotAdmin != admin || common != filepath.Join(main, ".git") {
		t.Fatalf("GitDirs = %q %q %v", gotAdmin, common, err)
	}
	mainClone, err := EstablishClone(main)
	if err != nil {
		t.Fatal(err)
	}
	linkedClone, err := EstablishClone(linked)
	if err != nil {
		t.Fatal(err)
	}
	if mainClone.GitDir != linkedClone.GitDir || mainClone.Checkout == linkedClone.Checkout || mainClone.Store == linkedClone.Store {
		t.Fatalf("main %#v, linked %#v", mainClone, linkedClone)
	}
}

func TestTrustFileIsPrivateCanonicalAndStrict(t *testing.T) {
	trust, base := openTestTrust(t)
	store := checkout(t, filepath.Join(base, "store"))
	putSync(t, trust, store)
	info, err := os.Stat(trust.Path())
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o", info.Mode().Perm())
	}
	content, err := os.ReadFile(trust.Path())
	if err != nil {
		t.Fatal(err)
	}
	document, err := DecodeTrust(content)
	if err != nil {
		t.Fatal(err)
	}
	reencoded, err := EncodeTrust(document)
	if err != nil || !bytes.Equal(content, reencoded) {
		t.Fatalf("unstable serialization: %v", err)
	}
	var generic map[string]any
	if err := json.Unmarshal(content, &generic); err != nil {
		t.Fatal(err)
	}
	entry := generic["clones"].([]any)[0].(map[string]any)
	for _, member := range []string{"checkout", "store", "git_dir", "added_at", "hooks", "sync"} {
		if _, ok := entry[member]; !ok {
			t.Errorf("clone entry lacks %q: %s", member, content)
		}
	}

	duplicated := document
	duplicated.Clones = append(duplicated.Clones, duplicated.Clones[0])
	for name, mutate := range map[string]func([]byte) []byte{
		"unknown member": func(b []byte) []byte {
			return bytes.Replace(b, []byte(`"version": 1,`), []byte(`"version": 1, "extra": true,`), 1)
		},
		"wrong version": func(b []byte) []byte { return bytes.Replace(b, []byte(`"version": 1,`), []byte(`"version": 2,`), 1) },
		"trailing data": func(b []byte) []byte { return append(b, []byte("{}\n")...) },
		"non canonical": func(b []byte) []byte { return bytes.ReplaceAll(b, []byte("\n  "), []byte("\n   ")) },
		"unknown in sync": func(b []byte) []byte {
			return bytes.Replace(b, []byte(`"branch":`), []byte(`"token": "x", "branch":`), 1)
		},
		"duplicate clone": func([]byte) []byte {
			var buffer bytes.Buffer
			encoder := json.NewEncoder(&buffer)
			encoder.SetIndent("", "  ")
			_ = encoder.Encode(duplicated)
			return buffer.Bytes()
		},
	} {
		if err := os.WriteFile(trust.Path(), mutate(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := trust.Read(); !errors.Is(err, ErrTrustMalformed) {
			t.Errorf("%s: read = %v, want ErrTrustMalformed", name, err)
		}
		if _, err := trust.Lookup(store); !errors.Is(err, ErrTrustMalformed) {
			t.Errorf("%s: a malformed file must block lookups: %v", name, err)
		}
		if _, err := trust.SetEncryption(t.Context(), store, "/keys/k", ""); !errors.Is(err, ErrTrustMalformed) {
			t.Errorf("%s: a malformed file must block updates: %v", name, err)
		}
	}
	if runtime.GOOS != "windows" {
		if err := os.WriteFile(trust.Path(), content, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(trust.Path(), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := trust.Read(); !errors.Is(err, ErrTrustUnsafe) {
			t.Errorf("group-readable trust.json = %v, want ErrTrustUnsafe", err)
		}
	}
}

func TestTrustInsideStoreIsRefused(t *testing.T) {
	base := t.TempDir()
	store := checkout(t, filepath.Join(base, "store"))
	for _, name := range []string{filepath.Join(store, ".engram", TrustFileName), filepath.Join(store, ".git", TrustFileName)} {
		trust, err := OpenTrust(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := trust.SetEncryption(t.Context(), store, "/keys/k", ""); !errors.Is(err, ErrTrustInsideStore) {
			t.Errorf("set at %s = %v", name, err)
		}
		if _, err := trust.Lookup(store); !errors.Is(err, ErrTrustInsideStore) {
			t.Errorf("lookup at %s = %v", name, err)
		}
	}
}

func TestConcurrentUpdatesFailClosed(t *testing.T) {
	t.Run("lock held", func(t *testing.T) {
		previous := trustLockWait
		trustLockWait = 50 * time.Millisecond
		t.Cleanup(func() { trustLockWait = previous })
		trust, base := openTestTrust(t)
		store := checkout(t, filepath.Join(base, "store"))
		other, _ := OpenTrust(trust.Path())
		var inner error
		trust.beforePublish = func() { _, inner = other.SetEncryption(context.Background(), store, "/keys/b", "") }
		if _, err := trust.SetEncryption(t.Context(), store, "/keys/a", ""); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(inner, ErrTrustConcurrent) {
			t.Fatalf("inner update = %v, want ErrTrustConcurrent", inner)
		}
	})
	t.Run("noncooperating replacement", func(t *testing.T) {
		trust, base := openTestTrust(t)
		store := checkout(t, filepath.Join(base, "store"))
		putSync(t, trust, store)
		replacement := []byte("{\n  \"version\": 1,\n  \"clones\": []\n}\n")
		trust.beforePublish = func() {
			if err := os.WriteFile(trust.Path(), replacement, 0o600); err != nil {
				t.Error(err)
			}
		}
		if _, err := trust.SetEncryption(t.Context(), store, "/keys/a", ""); !errors.Is(err, ErrTrustConcurrent) {
			t.Fatalf("update = %v, want ErrTrustConcurrent", err)
		}
		if content, _ := os.ReadFile(trust.Path()); !bytes.Equal(content, replacement) {
			t.Fatal("the concurrent replacement was overwritten")
		}
	})
}

func TestPublicationEffects(t *testing.T) {
	fault := errors.New("injected fault")
	for name, test := range map[string]struct {
		configure   func(*Trust)
		wantDurable bool
	}{
		"after rename": {func(trust *Trust) { trust.afterRename = func(string) error { return fault } }, false},
		"after sync":   {func(trust *Trust) { trust.afterSync = func(string) error { return fault } }, true},
	} {
		trust, base := openTestTrust(t)
		store := checkout(t, filepath.Join(base, "store"))
		test.configure(trust)
		_, err := trust.SetEncryption(t.Context(), store, "/keys/a", "")
		effect, ok := EffectOf(err)
		if !errors.Is(err, fault) || !ok || effect.Durable != test.wantDurable || effect.RecoveryRequired {
			t.Errorf("%s: err = %v, effect = %#v %t", name, err, effect, ok)
		}
	}
}

func TestPruneRemovesOnlyStaleEntries(t *testing.T) {
	trust, base := openTestTrust(t)
	kept := checkout(t, filepath.Join(base, "kept"))
	deleted := checkout(t, filepath.Join(base, "deleted"))
	replaced := checkout(t, filepath.Join(base, "replaced"))
	for _, store := range []string{kept, deleted, replaced} {
		putSync(t, trust, store)
	}
	if err := os.RemoveAll(deleted); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(replaced, ".git", CheckoutIDName)); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureCheckoutID(replaced); err != nil {
		t.Fatal(err)
	}
	statuses, err := trust.Inspect()
	if err != nil || len(statuses) != 3 {
		t.Fatalf("inspect = %#v, %v", statuses, err)
	}
	before, _ := os.ReadFile(trust.Path())
	dry, err := trust.Prune(t.Context(), true)
	if err != nil || len(dry.Removed) != 2 || dry.Kept != 1 {
		t.Fatalf("dry run = %#v, %v", dry, err)
	}
	if after, _ := os.ReadFile(trust.Path()); !bytes.Equal(before, after) {
		t.Fatal("dry run wrote trust.json")
	}
	pruned, err := trust.Prune(t.Context(), false)
	if err != nil || len(pruned.Removed) != 2 || pruned.Kept != 1 {
		t.Fatalf("prune = %#v, %v", pruned, err)
	}
	reasons := map[string]string{}
	for _, status := range pruned.Removed {
		reasons[status.Entry.Store.Path] = status.Reason
	}
	if reasons[deleted] != "store no longer exists" || reasons[replaced] != "checkout identifier changed" {
		t.Fatalf("reasons = %#v", reasons)
	}
	if entry, err := trust.Lookup(kept); err != nil || entry == nil {
		t.Fatalf("prune removed a matching clone: %#v, %v", entry, err)
	}
	again, err := trust.Prune(t.Context(), false)
	if err != nil || len(again.Removed) != 0 || again.Kept != 1 {
		t.Fatalf("second prune = %#v, %v", again, err)
	}
}

func TestRevokeCloneRemovesEveryAuthorization(t *testing.T) {
	trust, base := openTestTrust(t)
	store := checkout(t, filepath.Join(base, "store"))
	other := checkout(t, filepath.Join(base, "other"))
	putSync(t, trust, store)
	putSync(t, trust, other)
	if _, err := trust.SetEncryption(t.Context(), store, "/keys/k", ""); err != nil {
		t.Fatal(err)
	}
	removed, err := trust.RevokeClone(t.Context(), store)
	if err != nil || removed == nil || len(removed.Sync) != 1 || removed.Encryption == nil {
		t.Fatalf("revoke = %#v, %v", removed, err)
	}
	if entry, err := trust.Lookup(store); err != nil || entry != nil {
		t.Fatalf("entry survived: %#v, %v", entry, err)
	}
	if entry, err := trust.Lookup(other); err != nil || entry == nil {
		t.Fatalf("another clone lost its entry: %#v, %v", entry, err)
	}
	if again, err := trust.RevokeClone(t.Context(), store); err != nil || again != nil {
		t.Fatalf("second revoke = %#v, %v", again, err)
	}
	if strings.Contains(trust.Path(), store) {
		t.Fatal("unexpected layout")
	}
}
