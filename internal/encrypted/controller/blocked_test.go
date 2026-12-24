//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/advisorylock"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/journal"
	"github.com/ontopix/engram/internal/syncstate"
)

func TestBlockedOperationsNameTheirCause(t *testing.T) {
	s, _, _ := replayFixture(t, true)
	root, clean := s.state.Root, s.state
	put := func(name string) func(*testing.T) {
		return func(t *testing.T) {
			path := filepath.Join(root, ".git", name)
			replayOK(t, os.MkdirAll(filepath.Dir(path), 0700))
			replayOK(t, os.WriteFile(path, []byte("{}\n"), 0600))
			t.Cleanup(func() { replayOK(t, os.Remove(path)) })
		}
	}
	for _, test := range []struct {
		name  string
		want  *Blocked
		req   Request
		setup func(*testing.T)
	}{
		{name: "pull transition", want: errLocalRecovery, setup: put("engram/replay/transition-v1.json")},
		{name: "commit journal", want: errLocalRecovery, setup: func(t *testing.T) {
			path := journal.Path(filepath.Join(root, ".git"))
			put(strings.TrimPrefix(path, filepath.Join(root, ".git")+string(filepath.Separator)))(t)
		}},
		{name: "continue over a pull transition", want: errLocalRecovery, req: Request{Action: "encrypted.pull", Continue: true}, setup: put("engram/replay/transition-v1.json")},
		{name: "draft", want: errDraft, setup: func(t *testing.T) {
			path := filepath.Join(root, replayNote)
			before := replayRead(t, root, replayNote)
			replayOK(t, os.WriteFile(path, append(before, "\ndraft\n"...), 0600))
			t.Cleanup(func() { replayOK(t, os.WriteFile(path, before, 0600)) })
		}},
		{name: "replay", want: errReplay, setup: func(*testing.T) { s.state.Replay = &retainedReplay{} }},
		{name: "transfer", want: errTransfer, setup: func(*testing.T) { s.state.Pending = &flight{} }},
		{name: "installation", want: errInstall, setup: func(*testing.T) { s.state.Install = &installation{} }},
		{name: "nothing to continue", want: errNoReplay, req: Request{Action: "encrypted.pull", Continue: true}, setup: func(*testing.T) {}},
		{name: "branch", want: errBranch, setup: func(*testing.T) { s.state.Branch = "refs/heads/private-branch" }},
		{name: "binding", want: errBinding, setup: func(*testing.T) { s.state.Marker = strings.Repeat("0", 64) }},
		{name: "index lock", want: errIndexLock, setup: put("index.lock")},
		{name: "busy", want: errBusy, setup: func(t *testing.T) {
			lock, err := advisorylock.Acquire(t.Context(), syncstate.OperationLockPath(filepath.Join(root, ".git")), "test", 0)
			replayOK(t, err)
			t.Cleanup(func() { replayOK(t, lock.Release()) })
			s.state.Branch = "refs/heads/other" // any refusal while it is held
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			s.state, s.req = clean, test.req
			if s.req.Action == "" {
				s.req.Action = "encrypted.pull"
			}
			s.state.Pin = strings.Repeat("b", 40)
			test.setup(t)
			_, err := s.run(t.Context())
			got := s.explain(t.Context(), err)
			var blocked *Blocked
			if !errors.As(got, &blocked) || blocked.Message != test.want.Message || blocked.Remedy != test.want.Remedy ||
				errors.Is(got, ErrConflict) != errors.Is(err, ErrConflict) || errors.Is(got, ErrPending) != errors.Is(err, ErrPending) {
				t.Fatalf("run = %v, explained as %v", err, got)
			}
			for _, private := range []string{root, replayNote, "private-branch", s.state.Remote} {
				if strings.Contains(got.Error(), private) {
					t.Fatalf("message discloses %q", private)
				}
			}
		})
	}
}

// The incident left Pin ahead of Checked and a transition in the checkout.
func TestQueueNamesLocalRecoveryBehindACheckpointBlock(t *testing.T) {
	s, _, _ := replayFixture(t, true)
	s.state.Checked = &checkedPrefix{Outer: "old"}
	q, err := s.inspectQueue(t.Context())
	if q.Reason != "checkpoint" || s.explain(t.Context(), err).(*Blocked).Remedy != "engram pull" {
		t.Fatalf("queue = %+v, %v", q, err)
	}
	path := filepath.Join(s.state.Root, ".git/engram/replay/transition-v1.json")
	replayOK(t, os.MkdirAll(filepath.Dir(path), 0700))
	replayOK(t, os.WriteFile(path, []byte("{}\n"), 0600))
	q, err = s.inspectQueue(t.Context())
	if q.Reason != "checkpoint" || s.explain(t.Context(), err).(*Blocked).Remedy != remedyRecover || !s.localRecovery(t.Context()) {
		t.Fatalf("queue = %+v, %v", q, err)
	}
}

// An upgrade that changes the validation rules retires the sealed proof.
func TestQueueNamesTheRemedyForAnOutdatedProof(t *testing.T) {
	s, _, _ := replayFixture(t, true)
	s.state.Pin, s.state.Digest = strings.Repeat("b", 40), strings.Repeat("c", 64)
	proof := bundle.Proof{ObjectFormat: gitraw.SHA1, Rules: "scoped-audit/1/earlier", Operations: []string{strings.Repeat("a", 32)}, Tip: strings.Repeat("1", 40)}
	s.state.Checked = &checkedPrefix{Outer: s.state.Pin, Digest: s.state.Digest, Proof: proof}
	q, err := s.inspectQueue(t.Context())
	var blocked *Blocked
	if q.Reason != "history" || !errors.As(s.explain(t.Context(), err), &blocked) || blocked.Remedy != "engram pull" {
		t.Fatalf("queue = %+v, %v", q, err)
	}
}
