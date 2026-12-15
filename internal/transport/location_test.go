package transport

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/testpath"
)

func TestCheckPlaintextLocalEndpoints(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "memory store.git")
	git := filepath.Join(root, ".git")
	if err := os.MkdirAll(git, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(git, "HEAD"), []byte("ref: refs/heads/main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	urls := []string{
		testpath.FileURL(root), testpath.FileURL(git), testpath.FileURL(root) + "/",
		strings.TrimSuffix(testpath.FileURL(root), ".git"),
		strings.Replace(testpath.FileURL(git), "file://", "file://localhost", 1),
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(t.TempDir(), "alias")
		if err := os.Symlink(git, link); err != nil {
			t.Fatal(err)
		}
		urls = append(urls, testpath.FileURL(link), testpath.FileURL(link)+"/..")
	}
	for _, url := range urls {
		if err := ValidateLocation(url); err != nil {
			t.Fatal(err)
		}
		if err := CheckPlaintext(t.Context(), url, ""); err != nil {
			t.Fatalf("ordinary endpoint %s: %v", url, err)
		}
	}
	if err := os.WriteFile(filepath.Join(git, "engram-encrypted-v1"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, url := range urls {
		if err := CheckPlaintext(t.Context(), url, ""); !errors.Is(err, ErrPlaintext) {
			t.Fatalf("marked endpoint %s: %v", url, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := CheckPlaintext(ctx, urls[0], ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled check: %v", err)
	}
}

func TestValidateLocationClosedSurface(t *testing.T) {
	t.Parallel()
	valid := []string{
		"https://example.test/owner/store.git",
		"ssh://git@example.test/owner/store.git",
		"file:///var/tmp/store.git",
		"git@example.test:owner/store.git",
		"example.test:owner/store.git",
		"example.test:/absolute/store.git",
		"example.test:-option-looking-remote-path",
	}
	for _, location := range valid {
		if err := ValidateLocation(location); err != nil {
			t.Errorf("ValidateLocation(%q) = %v", location, err)
		}
	}
	if location := testpath.FileURL(t.TempDir()); ValidateLocation(location) != nil {
		t.Errorf("ValidateLocation(host file URL %q) failed", location)
	}
	invalid := []string{
		"", "-uhoh", "http://example.test/store", "git://example.test/store",
		"ext::command", "ftp://example.test/store", "https://example.test",
		"https://example.test/store?x=1", "file://relative", "/local/path",
		"host:path\nnext", "@host:path",
	}
	for _, location := range invalid {
		if err := ValidateLocation(location); err == nil {
			t.Errorf("ValidateLocation(%q) succeeded", location)
		}
	}
}

func TestValidateLocationRefusesEmbeddedPasswordsWithoutEcho(t *testing.T) {
	t.Parallel()
	for _, location := range []string{
		"https://x-access-token:fake-secret-value@example.test/owner/store.git",
		"https://user:@example.test/owner/store.git",
		"ssh://git:fake-secret-value@example.test/owner/store.git",
	} {
		err := ValidateLocation(location)
		if err == nil {
			t.Errorf("ValidateLocation(%q) succeeded", location)
			continue
		}
		if strings.Contains(err.Error(), "fake-secret-value") {
			t.Errorf("ValidateLocation(%q) echoed the secret: %v", location, err)
		}
	}
	if err := ValidateLocation("https://user@example.test/owner/store.git"); err != nil {
		t.Errorf("a username without password must remain valid: %v", err)
	}
}

func TestDataRootByPlatform(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	environment := map[string]string{"LOCALAPPDATA": filepath.Join(base, "local"), "XDG_DATA_HOME": filepath.Join(base, "xdg")}
	getenv := func(name string) string { return environment[name] }
	home := func() (string, error) { return filepath.Join(base, "home", "ada"), nil }
	tests := []struct {
		goos string
		want string
	}{
		{"darwin", filepath.Join(base, "home", "ada", "Library", "Application Support")},
		{"windows", filepath.Join(base, "local")},
		{"linux", filepath.Join(base, "xdg")},
	}
	for _, test := range tests {
		got, err := dataRoot(test.goos, getenv, home)
		if err != nil || got != test.want {
			t.Errorf("dataRoot(%q) = %q, %v; want %q", test.goos, got, err, test.want)
		}
	}
}

func TestDefaultDestinationUsesExactArgumentDigest(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Setenv("LOCALAPPDATA", t.TempDir())
	} else {
		t.Setenv("XDG_DATA_HOME", t.TempDir())
	}
	location := "https://example.test/Owner/Store.git"
	destination, err := DefaultDestination(location)
	if err != nil {
		t.Fatal(err)
	}
	wantSuffix := fmt.Sprintf("%x", sha256.Sum256([]byte(location)))
	if filepath.Base(destination) != wantSuffix || !strings.HasSuffix(filepath.Dir(destination), filepath.Join("engram", "stores")) {
		t.Fatalf("destination = %q", destination)
	}
}
