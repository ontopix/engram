package syncflow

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

// pushTestToken is fictitious. It is the only password the fixture server
// accepts.
const pushTestToken = "fake_push_token_0123456789abcdef"

func httpsPusher(t *testing.T, fixture pushFixture, environment ...string) (*Pusher, *testgitserver.Server, *[][]string) {
	t.Helper()
	server := testgitserver.Start(t, fixture.root, networkgit.DefaultUsername, pushTestToken)
	testGit(t, fixture.local, "config", "remote.origin.url", server.URL+"/remote.git")
	pusher := NewPusher()
	pusher.Environment = append(os.Environ(), "NO_PROXY=*", "no_proxy=*")
	pusher.Environment = append(pusher.Environment, environment...)
	commands := &[][]string{}
	pusher.run = func(ctx context.Context, executable, root string, environment []string, arguments ...string) commandResult {
		*commands = append(*commands, slices.Clone(arguments))
		// The fixture's certificate authority is the only test-only option.
		return runGitCommand(ctx, executable, root, environment, append([]string{"-c", "http.sslCAInfo=" + server.CAFile}, arguments...)...)
	}
	return pusher, server, commands
}

func TestPushAuthenticatesHTTPSOnlyForNetworkCommands(t *testing.T) {
	fixture := newPushFixture(t, true)
	pusher, server, commands := httpsPusher(t, fixture,
		networkgit.TokenEnvVariable+"=FAKE_PUSH_TOKEN", "FAKE_PUSH_TOKEN="+pushTestToken)

	created, err := pusher.Push(t.Context(), openTestStore(t, fixture.local), "origin", "main")
	if err != nil {
		t.Fatalf("authenticated push: %v", err)
	}
	assertPushResult(t, created, PushPushed, true, true, 1)
	if got := fixture.remoteTip(t); got != created.After {
		t.Fatalf("remote tip = %q, want %q", got, created.After)
	}

	appendFile(t, filepath.Join(fixture.local, "topics", "why-files.md"), "\nA local accepted change.\n")
	fixture.commit(t, fixture.local, "advance")
	advanced, err := pusher.Push(t.Context(), openTestStore(t, fixture.local), "", "")
	if err != nil {
		t.Fatalf("authenticated advance: %v", err)
	}
	assertPushResult(t, advanced, PushPushed, true, true, 1)
	if got := fixture.remoteTip(t); got != advanced.After {
		t.Fatalf("advanced remote tip = %q, want %q", got, advanced.After)
	}
	if server.Authorized() == 0 {
		t.Fatal("the server observed no authenticated request")
	}

	network := 0
	for _, arguments := range *commands {
		joined := strings.Join(arguments, "\x00")
		if strings.Contains(joined, pushTestToken) {
			t.Fatalf("argv carries the token: %q", arguments)
		}
		carries := strings.Contains(joined, "credential.https://"+server.Host+".helper=")
		isNetwork := subcommand(arguments) == "ls-remote" || subcommand(arguments) == "push"
		if carries != isNetwork {
			t.Fatalf("credential placement is wrong for %q", arguments)
		}
		if isNetwork {
			network++
		}
	}
	if network != 4 {
		t.Fatalf("observed %d network commands, want two ls-remote and two push", network)
	}
	if leaked := testgitserver.FilesContaining(t, fixture.local, pushTestToken); len(leaked) != 0 {
		t.Fatalf("token reached disk in %q", leaked)
	}
}

func TestPushOptInWithUnsetVariableFailsBeforeAuditOrNetwork(t *testing.T) {
	fixture := newPushFixture(t, true)
	pusher, server, commands := httpsPusher(t, fixture, networkgit.TokenEnvVariable+"=FAKE_PUSH_TOKEN")

	_, err := pusher.Push(t.Context(), openTestStore(t, fixture.local), "origin", "main")
	if KindOf(err) != ErrorUsage || !strings.Contains(err.Error(), "FAKE_PUSH_TOKEN") {
		t.Fatalf("kind = %q, err = %v", KindOf(err), err)
	}
	if server.Authorized()+server.Rejected() != 0 || len(*commands) != 0 {
		t.Fatalf("misconfigured opt-in ran commands %q", *commands)
	}
}

func TestPushRejectedTokenNeverAppearsInTheError(t *testing.T) {
	fixture := newPushFixture(t, true)
	const wrong = "fake_wrong_token_fedcba9876543210"
	pusher, server, _ := httpsPusher(t, fixture,
		networkgit.TokenEnvVariable+"=FAKE_PUSH_TOKEN", "FAKE_PUSH_TOKEN="+wrong)

	_, err := pusher.Push(t.Context(), openTestStore(t, fixture.local), "origin", "main")
	if KindOf(err) != ErrorNetwork || strings.Contains(err.Error(), wrong) {
		t.Fatalf("kind = %q, err = %v", KindOf(err), err)
	}
	if server.Rejected() == 0 || fixture.remoteRefExists(t) {
		t.Fatalf("rejected=%d remote ref exists=%t", server.Rejected(), fixture.remoteRefExists(t))
	}
}

func TestPushOptInLeavesNonHTTPSRemotesUnauthenticated(t *testing.T) {
	fixture := newPushFixture(t, true)
	pusher := NewPusher()
	pusher.Environment = append(os.Environ(), networkgit.TokenEnvVariable+"=FAKE_PUSH_TOKEN", "FAKE_PUSH_TOKEN="+pushTestToken)
	var commands [][]string
	pusher.run = recordingRunner(&commands)

	result, err := pusher.Push(t.Context(), openTestStore(t, fixture.local), "origin", "main")
	if err != nil {
		t.Fatalf("file push: %v", err)
	}
	assertPushResult(t, result, PushPushed, true, true, 1)
	for _, arguments := range commands {
		if strings.Contains(strings.Join(arguments, "\x00"), "credential.") {
			t.Fatalf("file remote received credential options: %q", arguments)
		}
	}
}

func TestSubcommandSkipsLeadingConfigOptions(t *testing.T) {
	for _, test := range []struct {
		arguments []string
		want      string
	}{
		{nil, ""},
		{[]string{"push", "--porcelain"}, "push"},
		{[]string{"-c", "a=b", "-c", "c=d", "push"}, "push"},
		{[]string{"-c", "a=b"}, ""},
		{[]string{"-c"}, "-c"},
	} {
		if got := subcommand(test.arguments); got != test.want {
			t.Errorf("subcommand(%q) = %q, want %q", test.arguments, got, test.want)
		}
	}
}
