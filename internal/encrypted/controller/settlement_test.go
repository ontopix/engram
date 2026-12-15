//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"crypto/rand"
	"errors"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/keyvault"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/securestate"
	"github.com/ontopix/engram/internal/gitraw"
)

// The in-memory receipt can authorize another observation during this
// invocation only. A durable checkpoint alone always requires recovery.
func TestSyncSettlement(t *testing.T) {
	ctx := t.Context()
	key := sampleKey(t, "alice")
	tip, err := gitraw.ParseOID(gitraw.SHA1, strings.Repeat("a", 40))
	replayOK(t, err)
	parent := publication{id: strings.Repeat("1", 40), digest: strings.Repeat("b", 64)}
	mine := publication{id: strings.Repeat("2", 40), digest: strings.Repeat("c", 64), record: record{Parent: parent.id, Author: signing(key)}}
	other := publication{id: strings.Repeat("3", 40), digest: strings.Repeat("d", 64), record: record{Parent: parent.id, Author: signing(sampleKey(t, "bob"))}}
	later := publication{id: strings.Repeat("4", 40), digest: strings.Repeat("e", 64), record: record{Parent: mine.id, Author: other.Author}}
	wrongAuthor, wrongDigest, wrongLink := mine, mine, mine
	wrongAuthor.Author = other.Author
	wrongDigest.digest = other.digest
	wrongLink.Parent = other.id
	for _, tc := range []struct {
		name string
		line history
		want bool
		err  error
	}{
		{"unchanged", history{parent}, false, ErrPending},
		{"missing parent", history{mine}, false, ErrTrust},
		{"wrong author", history{parent, wrongAuthor}, false, ErrTrust},
		{"wrong digest", history{parent, wrongDigest}, false, ErrTrust},
		{"wrong link", history{parent, wrongLink}, false, ErrPending},
		{"not immediate", history{parent, other, wrongLink}, false, ErrTrust},
		{"winner", history{parent, mine}, true, nil},
		{"winner under successor", history{parent, mine, later}, true, nil},
		{"other winner", history{parent, other}, false, nil},
		{"failed persistence", history{parent, other}, false, ErrPending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := securestate.Open(ctx, replayDir(t))
			replayOK(t, err)
			defer store.Close()
			attempt := flight{parent.id, mine.id, mine.digest, tip.String()}
			copyAttempt := attempt
			s := session{req: Request{Action: "encrypted.sync"}, master: make([]byte, 32), store: store,
				keys:     &keyvault.Keys{Public: keyvault.Public{Recipient: key.Recipient, Writer: key.Signing}},
				retryTip: tip, retryFlight: &copyAttempt, candidate: &checkedPrefix{}, state: checkpoint{Anchor: mine.Author,
					Remote: "/synthetic", Ref: "refs/heads/main", Pin: parent.id, Digest: parent.digest, Pending: &attempt}}
			rand.Read(s.master)
			replayOK(t, s.save())
			reopen := func() session {
				next := session{store: store, keys: s.keys, req: s.req, master: s.master}
				replayOK(t, next.load())
				return next
			}
			restarted := reopen()
			if _, err := restarted.run(ctx); !errors.Is(err, ErrPending) {
				t.Fatal("resumed a previous command", err)
			}
			if !s.canRetry(ErrPending, 0, "") || s.canRetry(ErrPending, maxSyncRetries, "") || s.canRetry(outergit.ErrMoved, 0, "") {
				t.Fatal("flight eligibility")
			}
			for _, change := range []func(*session){
				func(q *session) { q.req.Action = "encrypted.push" },
				func(q *session) { q.retryTip = gitraw.OID{} },
				func(q *session) { q.state.Pin = mine.id },
				func(q *session) { q.retryFlight = &flight{} },
				func(q *session) { q.state.Replay = &retainedReplay{} },
				func(q *session) { q.state.Install = &installation{} },
			} {
				next := s
				change(&next)
				if next.canRetry(ErrPending, 0, "") {
					t.Fatal("changed attempt or authority")
				}
			}
			if tc.name == "failed persistence" {
				s.old = nil
			}
			ok, err := s.settle(tc.line)
			if ok != tc.want || !errors.Is(err, tc.err) {
				t.Fatalf("settled %t, %v", ok, err)
			}
			persisted := reopen()
			if cp := persisted.state.Checked; tc.want && tc.line.last().id == mine.id {
				if cp == nil || cp.Outer != mine.id || cp.Digest != mine.digest {
					t.Fatal("lost verified publication receipt")
				}
			} else if cp != nil {
				t.Fatal("observation promoted to local verification")
			}
			if tc.err != nil {
				if s.state.Pending == nil || persisted.state.Pending == nil || *persisted.state.Pending != attempt ||
					s.state.Pin != parent.id || persisted.state.Pin != parent.id {
					t.Fatal("lost obligation")
				}
			} else if s.liveFlight() || persisted.state.Pending != nil || persisted.state.Pin != tc.line.last().id ||
				persisted.state.Digest != tc.line.last().digest {
				t.Fatal("wrong durable result")
			}
		})
	}
}
