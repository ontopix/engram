//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/outergit"
)

func TestCapabilityRedaction(t *testing.T) {
	for _, cause := range []error{ErrCapability, capPointStart, capHistory, capAgeData, capLocalCreate, capSSH, capHTTPS, capProxy, capOuterScratch} {
		wrapped := fmt.Errorf("private child output: %w", cause)
		if !errors.Is(wrapped, ErrCapability) || CapabilityMessage(wrapped) != cause.Error() {
			t.Errorf("incorrect public failure for %v", cause)
		}
	}
	if CapabilityMessage(errors.New("private child output")) != ErrCapability.Error() {
		t.Fatal("unexpected output from an unknown failure")
	}
}

func TestHTTPSIdentityAndLocalPreflight(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")
	t.Setenv("ENGRAM_HTTPS_TOKEN_ENV", "")
	s := session{state: checkpoint{Remote: "git@github.com:example/synthetic.git", Ref: "refs/heads/main"}}
	ssh := s.binding()
	s.state.Remote = "https://github.com/example/synthetic.git"
	if s.binding() != ssh {
		t.Fatal("same GitHub repository acquired a different signed identity")
	}
	if err := s.connect(t.Context(), true); err != capHTTPS || s.client.Transport != nil || s.closeTransport != nil {
		t.Fatal("missing explicit HTTPS credential", err)
	}
	for _, name := range []string{"ENGRAM_PILOT_TOKEN", "GIT_PILOT_TOKEN"} {
		t.Setenv("ENGRAM_HTTPS_TOKEN_ENV", name)
		t.Setenv(name, "synthetic-only")
		err := s.connect(t.Context(), false)
		if err != capHTTPS || s.client.Transport != nil || s.closeTransport != nil {
			t.Fatal("reserved credential name allowed")
		}
		msg := CapabilityMessage(err)
		if !strings.Contains(msg, "PILOT_TOKEN") || !strings.Contains(msg, "reserved") ||
			strings.Contains(msg, name) || strings.Contains(msg, "synthetic-only") {
			t.Fatal("credential guidance missing or discloses private configuration")
		}
	}
	t.Setenv("ENGRAM_HTTPS_TOKEN_ENV", "EXAMPLE_TEST_TOKEN")
	t.Setenv("ENGRAM_HTTPS_USERNAME", "")
	t.Setenv("EXAMPLE_TEST_TOKEN", "synthetic-only")
	t.Setenv("ENGRAM_HTTPS_PROXY_ENV", "HTTPS_PROXY")
	t.Setenv("HTTPS_PROXY", "http://secret@proxy.invalid")
	if err := s.connect(t.Context(), true); err != capProxy || s.client.Transport != nil || s.closeTransport != nil {
		t.Fatal("proxy credentials were accepted or exposed")
	}
	t.Setenv("HTTPS_PROXY", "http://proxy.invalid:3128")
	if err := s.connect(t.Context(), true); err != nil || s.client.Transport == nil || s.closeTransport == nil {
		t.Fatal("HTTPS requires no SSH agent", err)
	}
	defer s.closeTransport()
	s.state.Remote = "https://github.com/example/different.git"
	if s.binding() == ssh || s.connect(t.Context(), false) != ErrTrust {
		t.Fatal("different destination reused an existing connection")
	}
}

func TestMissingSSHAgentIsLocalCapabilityFailure(t *testing.T) {
	// Opening the transport checks the agent socket before any network call.
	t.Setenv("SSH_AUTH_SOCK", "")
	s := session{state: checkpoint{Remote: "git@github.com:example/synthetic.git", Ref: "refs/heads/main"}}
	if err := s.connect(t.Context(), true); err != capSSH || s.client.Transport != nil || s.closeTransport != nil {
		t.Fatal("missing SSH agent did not stop setup", err)
	}
	s.state.Remote = "git@github.com:example/../invalid.git"
	if err := s.connect(t.Context(), true); !errors.Is(err, outergit.ErrInvalid) {
		t.Fatal("invalid binding mistaken for unavailable agent", err)
	}
}

func TestNativeFirstPushDiagnostics(t *testing.T) {
	dir := os.Getenv("ENGRAM_TEST_AGE_DIR")
	if dir == "" {
		t.Skip("requires pinned age")
	}
	t.Setenv("ENGRAM_AGE_DIR", dir)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	master := bytes.Repeat([]byte{7}, 32)
	if _, err = Run(ctx, Request{Action: "encrypted.identity", Home: home, Out: home + ".pub"}, master); err != nil {
		t.Fatal(err)
	}
	req := Request{Action: "encrypted.push", Home: home, Store: home + ".unopened", Remote: home + ".unused", Ref: "refs/heads/main", NewEmpty: true}
	t.Setenv("ENGRAM_ED25519_HELPER", home+".missing")
	t.Setenv("ENGRAM_ED25519_SHA256", "")
	if _, err = Run(ctx, req, master); err != capPointPin {
		t.Fatal("missing helper pin", err)
	}
	t.Setenv("ENGRAM_ED25519_SHA256", strings.Repeat("12", 32))
	if _, err = Run(ctx, req, master); err != capPointStart {
		t.Fatal("missing helper image", err)
	}
	for _, path := range []string{req.Remote, filepath.Join(home, stateName)} {
		if _, err = os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("failed preflight created a destination or checkpoint")
		}
	}
}
