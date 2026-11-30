package acquire

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/networkgit"
	"github.com/ontopix/engram/internal/testgitserver"
)

// cloneTestToken is fictitious. It is the only password the fixture server
// accepts.
const cloneTestToken = "fake_clone_token_0123456789abcdef"

func httpsCloneFixture(t *testing.T) (*testgitserver.Server, string, *Cloner) {
	t.Helper()
	parsed, err := url.Parse(bareFixture(t, false))
	if err != nil {
		t.Fatal(err)
	}
	bare := filepath.FromSlash(parsed.Path)
	if runtime.GOOS == "windows" {
		bare = strings.TrimPrefix(bare, `\`)
	}
	server := testgitserver.Start(t, filepath.Dir(bare), networkgit.DefaultUsername, cloneTestToken)
	for _, name := range []string{"NO_PROXY", "no_proxy"} {
		t.Setenv(name, "*")
	}
	t.Setenv(networkgit.TokenEnvVariable, "")
	t.Setenv(networkgit.UsernameEnvVariable, "")
	return server, server.URL + "/" + filepath.Base(bare), &Cloner{networkConfig: []string{"-c", "http.sslCAInfo=" + server.CAFile}}
}

func TestCloneAuthenticatesHTTPSOnlyThroughTheOptInVariable(t *testing.T) {
	server, location, cloner := httpsCloneFixture(t)
	t.Setenv(networkgit.TokenEnvVariable, "FAKE_CLONE_TOKEN")
	t.Setenv("FAKE_CLONE_TOKEN", cloneTestToken)

	destination := filepath.Join(t.TempDir(), "memory")
	result, err := cloner.Run(context.Background(), location, Options{Destination: destination, DestinationProvided: true})
	if err != nil {
		t.Fatalf("authenticated clone: %v", err)
	}
	if !result.Published || result.Validation.HasErrors() {
		t.Fatalf("result = %#v", result)
	}
	if server.Authorized() == 0 {
		t.Fatal("the server observed no authenticated request")
	}
	for _, username := range server.Usernames() {
		if username != networkgit.DefaultUsername {
			t.Fatalf("authenticated as %q", username)
		}
	}
	if leaked := testgitserver.FilesContaining(t, result.Root, cloneTestToken); len(leaked) != 0 {
		t.Fatalf("token reached disk in %q", leaked)
	}
	config, err := os.ReadFile(filepath.Join(result.Root, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(config), "credential") || strings.Contains(string(config), "followRedirects") {
		t.Fatalf("network-only options persisted:\n%s", config)
	}
	urls, err := gitConfigAll(context.Background(), result.Root, "remote.origin.url")
	if err != nil || len(urls) != 1 || urls[0] != location {
		t.Fatalf("origin = %q, %v; want exactly %q", urls, err, location)
	}
}

func TestCloneWithoutOptInNeverAuthenticates(t *testing.T) {
	server, location, cloner := httpsCloneFixture(t)
	// The token alone, without the opt-in naming it, grants nothing.
	t.Setenv("FAKE_CLONE_TOKEN", cloneTestToken)

	destination := filepath.Join(t.TempDir(), "memory")
	_, err := cloner.Run(context.Background(), location, Options{Destination: destination, DestinationProvided: true})
	if KindOf(err) != ErrorNetwork {
		t.Fatalf("unauthenticated clone kind = %q, err = %v", KindOf(err), err)
	}
	if server.Authorized() != 0 || server.Rejected() == 0 {
		t.Fatalf("authorized=%d rejected=%d", server.Authorized(), server.Rejected())
	}
	if _, statErr := os.Lstat(destination); !os.IsNotExist(statErr) {
		t.Fatalf("failed clone published its destination: %v", statErr)
	}
	assertNoAcquisitionState(t, canonicalTestDestination(t, destination))
}

func TestCloneOptInWithEmptyVariableFailsBeforeNetwork(t *testing.T) {
	server, location, cloner := httpsCloneFixture(t)
	t.Setenv(networkgit.TokenEnvVariable, "FAKE_CLONE_TOKEN")
	t.Setenv("FAKE_CLONE_TOKEN", "")

	destination := filepath.Join(t.TempDir(), "memory")
	_, err := cloner.Run(context.Background(), location, Options{Destination: destination, DestinationProvided: true})
	if KindOf(err) != ErrorUsage || !strings.Contains(err.Error(), "FAKE_CLONE_TOKEN") {
		t.Fatalf("kind = %q, err = %v", KindOf(err), err)
	}
	if server.Authorized()+server.Rejected() != 0 {
		t.Fatalf("misconfigured opt-in reached the network: authorized=%d rejected=%d", server.Authorized(), server.Rejected())
	}
	assertNoAcquisitionState(t, canonicalTestDestination(t, destination))
}

func TestCloneRejectedTokenNeverAppearsInTheError(t *testing.T) {
	server, location, cloner := httpsCloneFixture(t)
	const wrong = "fake_wrong_token_fedcba9876543210"
	t.Setenv(networkgit.TokenEnvVariable, "FAKE_CLONE_TOKEN")
	t.Setenv("FAKE_CLONE_TOKEN", wrong)

	destination := filepath.Join(t.TempDir(), "memory")
	_, err := cloner.Run(context.Background(), location, Options{Destination: destination, DestinationProvided: true})
	if KindOf(err) != ErrorNetwork {
		t.Fatalf("kind = %q, err = %v", KindOf(err), err)
	}
	if strings.Contains(err.Error(), wrong) {
		t.Fatalf("error leaks the token: %v", err)
	}
	if server.Rejected() == 0 {
		t.Fatal("the server observed no rejected request")
	}
}

func TestCloneRefusesPasswordInURLBeforeNetwork(t *testing.T) {
	server, location, cloner := httpsCloneFixture(t)
	embedded := strings.Replace(location, "https://", "https://x-access-token:"+cloneTestToken+"@", 1)

	_, err := cloner.Run(context.Background(), embedded, Options{Destination: filepath.Join(t.TempDir(), "memory"), DestinationProvided: true})
	if KindOf(err) != ErrorUsage || strings.Contains(err.Error(), cloneTestToken) {
		t.Fatalf("kind = %q, err = %v", KindOf(err), err)
	}
	if server.Authorized()+server.Rejected() != 0 {
		t.Fatal("a URL with an embedded password reached the network")
	}
}
