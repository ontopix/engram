package syncflow_test

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/clonesync"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/networkgit"
	"github.com/ontopix/engram/internal/pullflow"
	"github.com/ontopix/engram/internal/syncflow"
	"github.com/ontopix/engram/internal/testgitserver"
)

// syncAuthToken is fictitious; it is the only password the fixture accepts.
const syncAuthToken = "fake_sync_token_0123456789abcdef"

// TestSyncReportsRejectedHTTPSCredentialsAsAuth drives synchronization
// against a real HTTPS remote that refuses the granted token.
func TestSyncReportsRejectedHTTPSCredentialsAsAuth(t *testing.T) {
	local, remoteParent := syncflow.NewPushFixtureForTest(t)
	server := testgitserver.Start(t, remoteParent, networkgit.DefaultUsername, syncAuthToken)
	git := exec.Command("git", "-C", local, "config", "remote.origin.url", server.URL+"/remote.git")
	if output, err := git.CombinedOutput(); err != nil {
		t.Fatalf("set remote: %v\n%s", err, output)
	}
	const wrong = "fake_wrong_token_fedcba9876543210"
	environment := append(os.Environ(), "NO_PROXY=*", "no_proxy=*",
		networkgit.TokenEnvVariable+"=FAKE_SYNC_TOKEN", "FAKE_SYNC_TOKEN="+wrong)
	pusher := syncflow.NewPusher()
	pusher.Environment = environment
	syncflow.TrustTestCA(pusher, server.CAFile)
	syncer := &clonesync.Syncer{Puller: pullflow.New(nil), Pusher: pusher}

	_, err := syncer.Sync(t.Context(), local, clonesync.Options{})
	var typed *clonesync.Error
	if !errors.As(err, &typed) || typed.Kind != clonesync.ErrorNetwork || typed.Reason != clonesync.ReasonAuth {
		t.Fatalf("sync error = %#v (%v)", typed, err)
	}
	if strings.Contains(err.Error(), wrong) || server.Rejected() == 0 {
		t.Fatalf("message=%q rejected=%d", err.Error(), server.Rejected())
	}

	pusher.Environment = append(os.Environ(), "NO_PROXY=*", "no_proxy=*",
		networkgit.TokenEnvVariable+"=FAKE_SYNC_TOKEN", "FAKE_SYNC_TOKEN="+syncAuthToken)
	// An authenticated sync is still not authority to create a branch.
	result, err := syncer.Sync(t.Context(), local, clonesync.Options{})
	if err != nil || result.State != clonesync.Rejected || result.Stop == nil || result.Stop.Cause != "remote-deleted" {
		t.Fatalf("absent branch = %#v, %v", result, err)
	}
	store, err := managedread.Open(t.Context(), local)
	if err != nil {
		t.Fatal(err)
	}
	initial, err := pusher.Push(t.Context(), store, "", "")
	if err != nil || initial.State != syncflow.PushPushed || initial.Commits != 1 {
		t.Fatalf("authenticated initial creation = %#v, %v", initial, err)
	}
	result, err = syncer.Sync(t.Context(), local, clonesync.Options{})
	if err != nil || result.State != clonesync.UpToDate || result.Published != 0 {
		t.Fatalf("authenticated sync = %#v, %v", result, err)
	}
}
