//go:build darwin || linux

package keyfile

import (
	"bytes"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testMaterial(t *testing.T) Material {
	t.Helper()
	const alphabet = "QPZRY9X8GF2TVDW0S3JN54KHCE6MUA7L"
	id := []byte(identityHead)
	buf := make([]byte, identitySize-len(identityHead))
	rand.Read(buf)
	for _, b := range buf {
		id = append(id, alphabet[int(b)%len(alphabet)])
	}
	seed := make([]byte, 32)
	rand.Read(seed)
	return Material{Identity: id, WriterSeed: seed}
}

func TestPlainRoundTrip(t *testing.T) {
	m := testMaterial(t)
	data, err := Encode(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	if Sealed(data) || !strings.HasPrefix(string(data), plainHeader+" ") || bytes.Count(data, []byte("\n")) != 1 {
		t.Fatalf("unexpected plaintext form %q", data)
	}
	got, err := Decode(data, nil)
	if err != nil || !bytes.Equal(got.Identity, m.Identity) || !bytes.Equal(got.WriterSeed, m.WriterSeed) {
		t.Fatalf("round trip failed: %v", err)
	}
}

func TestSealedRoundTrip(t *testing.T) {
	m := testMaterial(t)
	data, err := encode(m, []byte("correct horse battery"), minIterations)
	if err != nil {
		t.Fatal(err)
	}
	if !Sealed(data) || bytes.Contains(data, m.Identity) {
		t.Fatal("sealed form leaks the identity or lacks its header")
	}
	if _, err := Decode(data, nil); !errors.Is(err, ErrNeedPassword) {
		t.Fatalf("missing password: got %v", err)
	}
	if _, err := Decode(data, []byte("wrong horse battery")); !errors.Is(err, ErrPassword) {
		t.Fatalf("wrong password: got %v", err)
	}
	got, err := Decode(data, []byte("correct horse battery"))
	if err != nil || !bytes.Equal(got.WriterSeed, m.WriterSeed) {
		t.Fatalf("open failed: %v", err)
	}
	// The header is authenticated: lowering the iteration count fails.
	lines := strings.Split(string(data), "\n")
	lines[1] = strings.Replace(lines[1], "100000", "100001", 1)
	if _, err := Decode([]byte(strings.Join(lines, "\n")), []byte("correct horse battery")); err == nil {
		t.Fatal("tampered header accepted")
	}
}

func TestWeakAndMalformed(t *testing.T) {
	m := testMaterial(t)
	if _, err := Encode(m, []byte("short")); !errors.Is(err, ErrWeakPassword) {
		t.Fatalf("weak password: got %v", err)
	}
	for _, bad := range []string{"", "engram-privkey-v1\n", "engram-privkey-v1 X Y\n", "engram-privkey-v2 a b\n"} {
		if _, err := Decode([]byte(bad), nil); !errors.Is(err, ErrFormat) {
			t.Fatalf("%q accepted: %v", bad, err)
		}
	}
	data, _ := Encode(m, nil)
	if _, err := Decode(bytes.ToUpper(data), nil); err == nil {
		t.Fatal("upper-case seed accepted")
	}
}

func TestStateKeyIsStable(t *testing.T) {
	m := testMaterial(t)
	a, err := StateKey(m)
	b, _ := StateKey(m)
	if err != nil || len(a) != 32 || !bytes.Equal(a, b) {
		t.Fatalf("state key unstable: %v", err)
	}
	other := testMaterial(t)
	c, _ := StateKey(other)
	if bytes.Equal(a, c) {
		t.Fatal("different identities share a state key")
	}
}

func TestFileChecks(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := testMaterial(t)
	data, _ := Encode(m, nil)
	path := filepath.Join(dir, "me.key")
	if err := Write(path, data, false); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, data, false); !errors.Is(err, os.ErrExist) {
		t.Fatalf("second exclusive write: %v", err)
	}
	if got, err := Read(path); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read: %v", err)
	}
	os.Chmod(path, 0o644)
	if _, err := Read(path); !errors.Is(err, ErrUnsafeFile) {
		t.Fatalf("group-readable key accepted: %v", err)
	}
	os.Chmod(path, 0o600)
	link := filepath.Join(dir, "hard.key")
	os.Link(path, link)
	if _, err := Read(path); !errors.Is(err, ErrUnsafeFile) {
		t.Fatalf("hard-linked key accepted: %v", err)
	}
	os.Remove(link)
	repo := filepath.Join(dir, "repo")
	os.MkdirAll(filepath.Join(repo, ".git"), 0o700)
	if err := Write(filepath.Join(repo, "k.key"), data, false); !errors.Is(err, ErrInsideRepository) {
		t.Fatalf("key inside a repository accepted: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".engram-") {
			t.Fatalf("staging file left behind: %s", e.Name())
		}
	}
}

func TestPasswordSources(t *testing.T) {
	env := Source{Env: "MY_KEY_PASSWORD", Getenv: func(string) string { return "from-env" }}
	if p, err := env.Password("", false); err != nil || string(p) != "from-env" {
		t.Fatalf("env: %q %v", p, err)
	}
	if _, err := (Source{Env: "ENGRAM_X"}).Password("", false); err == nil {
		t.Fatal("reserved name accepted")
	}
	stdin := Source{File: "-", Stdin: strings.NewReader("from-stdin\n")}
	if p, err := stdin.Password("", false); err != nil || string(p) != "from-stdin" {
		t.Fatalf("stdin: %q %v", p, err)
	}
	if _, err := (Source{NoInput: true}).Password("", false); !errors.Is(err, ErrNoPassword) {
		t.Fatalf("no input: %v", err)
	}
	f := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(f, []byte("from-file\n"), 0o644)
	if _, err := (Source{File: f}).Password("", false); err == nil {
		t.Fatal("world-readable password file accepted")
	}
	os.Chmod(f, 0o600)
	if p, err := (Source{File: f}).Password("", false); err != nil || string(p) != "from-file" {
		t.Fatalf("file: %q %v", p, err)
	}
}
