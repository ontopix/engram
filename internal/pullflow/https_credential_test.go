package pullflow

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/networkgit"
	"github.com/ontopix/engram/internal/testgitserver"
)

// pullTestToken is fictitious. It is the only password the fixture server
// accepts.
const pullTestToken = "fake_pull_token_0123456789abcdef"

func httpsPuller(t *testing.T, fixture pullFixture, environment ...string) (*Puller, *testgitserver.Server, *[][]string) {
	t.Helper()
	server := testgitserver.Start(t, fixture.root, networkgit.DefaultUsername, pullTestToken)
	gitTest(t, fixture.local, "config", "remote.origin.url", server.URL+"/remote.git")
	puller := New(noopWriter{})
	puller.Environment = append(os.Environ(), "NO_PROXY=*", "no_proxy=*")
	puller.Environment = append(puller.Environment, environment...)
	commands := &[][]string{}
	puller.run = func(ctx context.Context, executable, root string, environment []string, input []byte, arguments ...string) commandResult {
		*commands = append(*commands, slices.Clone(arguments))
		// The fixture's certificate authority is the only test-only option.
		return runGitCommand(ctx, executable, root, environment, input, append([]string{"-c", "http.sslCAInfo=" + server.CAFile}, arguments...)...)
	}
	return puller, server, commands
}

func TestPullAuthenticatesHTTPSOnlyForNetworkCommands(t *testing.T) {
	fixture := newPullFixture(t)
	appendTestFile(t, filepath.Join(fixture.remoteWork, "topics", "why-files.md"), "\nRemote accepted sentence.\n")
	gitTest(t, fixture.remoteWork, "add", "topics/why-files.md")
	gitTest(t, fixture.remoteWork, "commit", "--no-verify", "-m", "remote")
	gitTest(t, fixture.remoteWork, "push", "origin", "main")
	want := testTip(t, fixture.remoteWork)
	puller, server, commands := httpsPuller(t, fixture,
		networkgit.TokenEnvVariable+"=FAKE_PULL_TOKEN", "FAKE_PULL_TOKEN="+pullTestToken)

	result, err := puller.Pull(t.Context(), openStore(t, fixture.local), "origin", "main")
	if err != nil {
		t.Fatalf("authenticated pull: %v", err)
	}
	if result.State != FastForwarded || result.After.Commit == nil || *result.After.Commit != want {
		t.Fatalf("result = %#v", result)
	}
	if server.Authorized() == 0 {
		t.Fatal("the server observed no authenticated request")
	}
	network := 0
	for _, arguments := range *commands {
		joined := strings.Join(arguments, "\x00")
		if strings.Contains(joined, pullTestToken) {
			t.Fatalf("argv carries the token: %q", arguments)
		}
		carries := strings.Contains(joined, "credential.https://"+server.Host+".helper=")
		isNetwork := slices.Contains(arguments, "ls-remote") || slices.Contains(arguments, "fetch")
		if carries != isNetwork {
			t.Fatalf("credential placement is wrong for %q", arguments)
		}
		if isNetwork {
			network++
		}
	}
	if network < 3 {
		t.Fatalf("observed %d network commands, want ls-remote, fetch, ls-remote", network)
	}
	if leaked := testgitserver.FilesContaining(t, fixture.local, pullTestToken); len(leaked) != 0 {
		t.Fatalf("token reached disk in %q", leaked)
	}
}

func TestPullOptInWithUnsetVariableFailsBeforeNetwork(t *testing.T) {
	fixture := newPullFixture(t)
	puller, server, commands := httpsPuller(t, fixture, networkgit.TokenEnvVariable+"=FAKE_PULL_TOKEN")

	_, err := puller.Pull(t.Context(), openStore(t, fixture.local), "origin", "main")
	if KindOf(err) != ErrorUsage || !strings.Contains(err.Error(), "FAKE_PULL_TOKEN") {
		t.Fatalf("kind = %q, err = %v", KindOf(err), err)
	}
	if server.Authorized()+server.Rejected() != 0 {
		t.Fatal("misconfigured opt-in reached the network")
	}
	for _, arguments := range *commands {
		if slices.Contains(arguments, "ls-remote") || slices.Contains(arguments, "fetch") {
			t.Fatalf("network command ran: %q", arguments)
		}
	}
}

func TestPullWithoutOptInNeverAuthenticates(t *testing.T) {
	fixture := newPullFixture(t)
	puller, server, _ := httpsPuller(t, fixture, "FAKE_PULL_TOKEN="+pullTestToken)

	_, err := puller.Pull(t.Context(), openStore(t, fixture.local), "origin", "main")
	if KindOf(err) != ErrorNetwork || strings.Contains(err.Error(), pullTestToken) {
		t.Fatalf("kind = %q, err = %v", KindOf(err), err)
	}
	if server.Authorized() != 0 || server.Rejected() == 0 {
		t.Fatalf("authorized=%d rejected=%d", server.Authorized(), server.Rejected())
	}
}
