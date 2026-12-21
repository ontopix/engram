package syncgrant

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/gitraw"
)

func testRepository(t *testing.T, root string) *gitraw.Repository {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("git", "init", "--quiet", "--initial-branch=main", root)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, output)
	}
	repository, err := gitraw.Discover(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	return repository
}

func testGrant(binding Binding) Grant {
	return Grant{
		Binding:     binding,
		Destination: Destination{Remote: "origin", RemoteRef: "refs/heads/main", URL: "https://example.test/memory.git"},
		MaxAttempts: DefaultMaxAttempts,
		GrantedAt:   time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC).Format(time.RFC3339),
	}
}

func TestRegistryPutLookupRemove(t *testing.T) {
	root := t.TempDir()
	repository := testRepository(t, filepath.Join(root, "store"))
	registry, err := New(filepath.Join(root, "config", "engram", FileName))
	if err != nil {
		t.Fatal(err)
	}
	binding, err := Establish(repository)
	if err != nil {
		t.Fatal(err)
	}
	if grant, err := registry.Lookup(binding); err != nil || grant != nil {
		t.Fatalf("empty lookup = %#v, %v", grant, err)
	}
	grant := testGrant(binding)
	if changed, err := registry.Put(t.Context(), grant); err != nil || !changed {
		t.Fatalf("put = %t, %v", changed, err)
	}
	if changed, err := registry.Put(t.Context(), grant); err != nil || changed {
		t.Fatalf("idempotent put = %t, %v", changed, err)
	}
	found, err := registry.Lookup(binding)
	if err != nil || found == nil || found.Destination != grant.Destination {
		t.Fatalf("lookup = %#v, %v", found, err)
	}
	info, err := os.Stat(registry.Path())
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode&0o077 != 0 && os.PathSeparator == '/' {
		t.Fatalf("registry mode = %v, want private", mode)
	}
	other := binding
	other.Branch = "refs/heads/other"
	if grant, err := registry.Lookup(other); err != nil || grant != nil {
		t.Fatalf("other branch inherited the grant: %#v, %v", grant, err)
	}
	if changed, err := registry.Remove(t.Context(), binding); err != nil || !changed {
		t.Fatalf("remove = %t, %v", changed, err)
	}
	if changed, err := registry.Remove(t.Context(), binding); err != nil || changed {
		t.Fatalf("second remove = %t, %v", changed, err)
	}
}

func TestReplacedCheckoutDoesNotInheritGrant(t *testing.T) {
	root := t.TempDir()
	storeRoot := filepath.Join(root, "store")
	repository := testRepository(t, storeRoot)
	registry, _ := New(filepath.Join(root, "config", FileName))
	binding, err := Establish(repository)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Put(t.Context(), testGrant(binding)); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(storeRoot); err != nil {
		t.Fatal(err)
	}
	replacement := testRepository(t, storeRoot)
	rebound, err := Identify(replacement)
	if err != nil {
		t.Fatal(err)
	}
	if rebound.Store.Path != binding.Store.Path {
		t.Fatalf("path changed: %q != %q", rebound.Store.Path, binding.Store.Path)
	}
	if grant, err := registry.Lookup(rebound); err != nil || grant != nil {
		t.Fatalf("replacement checkout inherited the grant: %#v, %v", grant, err)
	}
}

func TestRegistryInsideStoreIsRejected(t *testing.T) {
	root := t.TempDir()
	repository := testRepository(t, filepath.Join(root, "store"))
	binding, err := Establish(repository)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(binding.Store.Path, ".engram", FileName),
		filepath.Join(binding.GitDir.Path, FileName),
	} {
		registry, _ := New(path)
		if _, err := registry.Put(t.Context(), testGrant(binding)); !errors.Is(err, ErrInsideStore) {
			t.Fatalf("put at %s = %v, want ErrInsideStore", path, err)
		}
		if _, err := registry.Lookup(binding); !errors.Is(err, ErrInsideStore) {
			t.Fatalf("lookup at %s = %v, want ErrInsideStore", path, err)
		}
	}
}

func TestMalformedRegistryIsRejected(t *testing.T) {
	root := t.TempDir()
	repository := testRepository(t, filepath.Join(root, "store"))
	binding, err := Establish(repository)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "config", FileName)
	registry, _ := New(path)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{
		`{`,
		`{"version":2,"grants":[]}`,
		`{"version":1}`,
		`{"version":1,"grants":[],"extra":true}`,
		`{"version":1,"grants":[{"remote":"origin"}]}`,
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := registry.Lookup(binding); !errors.Is(err, ErrMalformed) {
			t.Fatalf("lookup of %s = %v, want ErrMalformed", content, err)
		}
		if _, err := registry.Put(t.Context(), testGrant(binding)); !errors.Is(err, ErrMalformed) {
			t.Fatalf("put over %s = %v, want ErrMalformed", content, err)
		}
	}
}

func TestGrantValidation(t *testing.T) {
	root := t.TempDir()
	repository := testRepository(t, filepath.Join(root, "store"))
	binding, err := Establish(repository)
	if err != nil {
		t.Fatal(err)
	}
	// Every negative case below must differ from a valid grant only in the
	// field it mutates.
	if err := testGrant(binding).Validate(); err != nil {
		t.Fatalf("base grant is invalid: %v", err)
	}
	for name, mutate := range map[string]func(*Grant){
		"no checkout id":    func(g *Grant) { g.Checkout = "" },
		"short checkout id": func(g *Grant) { g.Checkout = strings.Repeat("a", 63) },
		"upper checkout id": func(g *Grant) { g.Checkout = strings.Repeat("A", 64) },
		"zero attempts":     func(g *Grant) { g.MaxAttempts = 0 },
		"too many":          func(g *Grant) { g.MaxAttempts = MaxAttemptsLimit + 1 },
		"tag ref":           func(g *Grant) { g.RemoteRef = "refs/tags/v1" },
		"option remote":     func(g *Grant) { g.Remote = "--upload-pack=x" },
		"empty url":         func(g *Grant) { g.URL = "" },
		"bad timestamp":     func(g *Grant) { g.GrantedAt = "yesterday" },
		"relative store":    func(g *Grant) { g.Store.Path = "store" },
		"newline in url":    func(g *Grant) { g.URL = "https://example.test/a\nb" },
		"detached branch":   func(g *Grant) { g.Branch = "HEAD" },
	} {
		grant := testGrant(binding)
		mutate(&grant)
		if err := grant.Validate(); err == nil || !strings.Contains(err.Error(), "malformed") {
			t.Errorf("%s: validate = %v", name, err)
		}
	}
}

// TestRecycledFileIdentityDoesNotInheritGrant simulates a file system that
// hands a recreated checkout the same path and file identifiers: only the
// checkout identifier distinguishes it.
func TestRecycledFileIdentityDoesNotInheritGrant(t *testing.T) {
	root := t.TempDir()
	repository := testRepository(t, filepath.Join(root, "store"))
	registry, _ := New(filepath.Join(root, "config", FileName))
	granted, err := Establish(repository)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Put(t.Context(), testGrant(granted)); err != nil {
		t.Fatal(err)
	}
	recycled := granted
	recycled.Checkout = ""
	if grant, err := registry.Lookup(recycled); err != nil || grant != nil {
		t.Fatalf("checkout without identifier inherited the grant: %#v, %v", grant, err)
	}
	recycled.Checkout = strings.Repeat("0", 64)
	if grant, err := registry.Lookup(recycled); err != nil || grant != nil {
		t.Fatalf("checkout with another identifier inherited the grant: %#v, %v", grant, err)
	}
	again, err := Establish(repository)
	if err != nil || again != granted {
		t.Fatalf("establishing twice changed the binding: %#v, %v", again, err)
	}
	if grant, err := registry.Lookup(again); err != nil || grant == nil {
		t.Fatalf("the granted checkout lost its grant: %#v, %v", grant, err)
	}
}

func TestCopiedCheckoutDoesNotInheritGrant(t *testing.T) {
	root := t.TempDir()
	storeRoot := filepath.Join(root, "store")
	repository := testRepository(t, storeRoot)
	registry, _ := New(filepath.Join(root, "config", FileName))
	binding, err := Establish(repository)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Put(t.Context(), testGrant(binding)); err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(root, "copy")
	if output, err := exec.Command("cp", "-R", storeRoot, copied).CombinedOutput(); err != nil {
		t.Skipf("cp unavailable: %v %s", err, output)
	}
	copiedRepository, err := gitraw.Discover(t.Context(), copied)
	if err != nil {
		t.Fatal(err)
	}
	copiedBinding, err := Identify(copiedRepository)
	if err != nil {
		t.Fatal(err)
	}
	if copiedBinding.Checkout != binding.Checkout {
		t.Fatalf("cp -R should carry the checkout identifier: %q != %q", copiedBinding.Checkout, binding.Checkout)
	}
	if grant, err := registry.Lookup(copiedBinding); err != nil || grant != nil {
		t.Fatalf("cp -R copy inherited the grant: %#v, %v", grant, err)
	}
}
