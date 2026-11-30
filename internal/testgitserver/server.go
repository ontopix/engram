// Package testgitserver serves bare repositories through Git's smart HTTP
// backend behind TLS and HTTP basic authentication. It exists for integration
// fixtures and is intentionally imported only by tests.
package testgitserver

import (
	"bytes"
	"crypto/subtle"
	"encoding/pem"
	"io/fs"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Server is one authenticated HTTPS Git endpoint whose project root holds the
// served bare repositories.
type Server struct {
	// URL is the scheme and authority, such as https://127.0.0.1:43123.
	URL string
	// Host is the URL authority, including its port.
	Host string
	// CAFile is a PEM file holding the server certificate, suitable for the
	// test-only http.sslCAInfo Git configuration.
	CAFile string

	mu         sync.Mutex
	authorized int
	rejected   int
	usernames  []string
}

// Start serves projectRoot until the test ends. Every request must carry the
// exact username and password; anything else receives 401 with a basic
// challenge. Pushes are enabled through REMOTE_USER.
func Start(t testing.TB, projectRoot, username, password string) *Server {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("system Git is unavailable")
	}
	execPath, err := exec.Command(git, "--exec-path").Output()
	if err != nil {
		t.Skipf("Git exec path is unavailable: %v", err)
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		if _, err := os.Stat(backend + ".exe"); err != nil {
			t.Skip("git-http-backend is unavailable")
		}
	}
	home := t.TempDir()
	server := &Server{}
	handler := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		user, pass, ok := request.BasicAuth()
		if !ok || subtle.ConstantTimeCompare([]byte(user), []byte(username)) != 1 ||
			subtle.ConstantTimeCompare([]byte(pass), []byte(password)) != 1 {
			server.mu.Lock()
			server.rejected++
			server.mu.Unlock()
			writer.Header().Set("WWW-Authenticate", `Basic realm="engram-test"`)
			http.Error(writer, "authentication required", http.StatusUnauthorized)
			return
		}
		server.mu.Lock()
		server.authorized++
		server.usernames = append(server.usernames, user)
		server.mu.Unlock()
		(&cgi.Handler{
			Path: git,
			Args: []string{"http-backend"},
			Env: []string{
				"GIT_PROJECT_ROOT=" + projectRoot,
				"GIT_HTTP_EXPORT_ALL=1",
				"GIT_CONFIG_NOSYSTEM=1",
				"GIT_CONFIG_GLOBAL=" + os.DevNull,
				"HOME=" + home,
				"REMOTE_USER=" + user,
			},
			InheritEnv: []string{"PATH", "SystemRoot", "TMPDIR", "TEMP", "TMP"},
		}).ServeHTTP(writer, request)
	})
	listener := httptest.NewTLSServer(handler)
	t.Cleanup(listener.Close)
	caFile := filepath.Join(t.TempDir(), "server-ca.pem")
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: listener.Certificate().Raw})
	if err := os.WriteFile(caFile, certificate, 0o600); err != nil {
		t.Fatal(err)
	}
	server.URL = listener.URL
	server.Host = strings.TrimPrefix(listener.URL, "https://")
	server.CAFile = caFile
	return server
}

// Authorized reports how many requests carried the expected credentials.
func (s *Server) Authorized() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.authorized
}

// Rejected reports how many requests were answered with 401.
func (s *Server) Rejected() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rejected
}

// Usernames reports the username of every authorized request.
func (s *Server) Usernames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.usernames...)
}

// FilesContaining lists every regular file below root whose bytes contain
// secret, so a fixture can prove that a credential never reached disk.
func FilesContaining(t testing.TB, root, secret string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		content, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		if bytes.Contains(content, []byte(secret)) {
			found = append(found, name)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}
