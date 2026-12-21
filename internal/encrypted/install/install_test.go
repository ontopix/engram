//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package install

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/gitraw"
)

func TestInstall(t *testing.T) {
	for _, format := range []gitraw.ObjectFormat{gitraw.SHA1, gitraw.SHA256} {
		t.Run(string(format), func(t *testing.T) {
			ctx := t.Context()
			v := receive(t, format, format == gitraw.SHA256)
			j, gen, a := fixture(t, v)
			calls := 0
			check := func(ctx context.Context) (Approval, error) {
				calls++
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > time.Minute {
					t.Fatal("missing host deadline")
				}
				missing(t, a.Destination)
				if _, err := j.Read(ctx); err != clonejournal.ErrChanged {
					t.Fatal("unlocked recheck")
				}
				raw, err := os.ReadFile(filepath.Join(j.Dir, "state"))
				must(t, err)
				var doc struct {
					State struct{ Installation clonejournal.Installation }
				}
				must(t, json.Unmarshal(raw, &doc))
				i := doc.State.Installation
				r := checkout.Receipt{Name: i.Stage.ReceiptName, Digest: i.Stage.ReceiptDigest}
				if sha256.Sum256(raw) != j.Anchor.(*slot).seal.Digest || i.Stage != a.stage(r) ||
					i.Attempt != a.Attempt || i.Head != a.Observed.Head || i.AuthorizedAt != 0 || i.CompletedAt != 0 {
					t.Fatal("missing protected staging evidence")
				}
				return a, nil
			}
			s, err := Install(ctx, j, gen, v, a, check)
			must(t, err)
			i := s.Installation
			if calls != 1 || i.AuthorizedAt != 100 || i.CompletedAt != 100 || s.Observed != a.Observed ||
				i != read(t, j).Installation || i.Stage.Operation != v.OperationID() || i.Stage.Base != v.Range().Base.String() {
				t.Fatal("incorrect completion")
			}
			missing(t, filepath.Join(filepath.Dir(a.Destination), i.Stage.ReceiptName))
			if string(git(t, a.Destination, "symbolic-ref", "HEAD")) != a.Pin.Branch+"\n" ||
				string(git(t, a.Destination, "rev-parse", "HEAD")) != a.Observed.Head.Tip+"\n" ||
				len(git(t, a.Destination, "remote")) != 0 || len(git(t, a.Destination, "status", "--porcelain", "--ignored")) != 0 {
				t.Fatal("unexpected checkout")
			}
			retry, err := Install(ctx, j, s.Generation, v, a, check)
			reject(t, retry, err, clonejournal.ErrBlocked)
			retry, err = Reconcile(ctx, j, s.Generation, a)
			reject(t, retry, err, clonejournal.ErrBlocked)
			if calls != 1 || read(t, j).Generation != s.Generation {
				t.Fatal("repeated attempt")
			}
			if _, err := json.Marshal(a); err == nil || strings.Contains(fmt.Sprintf("%#v", a), a.Operation) {
				t.Fatal("approval leaked")
			}
		})
	}
}

func TestApprovalAndCapabilities(t *testing.T) {
	v := receive(t, gitraw.SHA1, false)
	j, gen, a := fixture(t, v)
	ctx := t.Context()
	never := func(context.Context) (Approval, error) {
		t.Fatal("unexpected remote recheck")
		return Approval{}, nil
	}
	for name, mutate := range map[string]func(*Approval){
		"path":      func(a *Approval) { a.Destination += "-other" },
		"branch":    func(a *Approval) { a.Pin.Branch += "-other" },
		"grant":     func(a *Approval) { a.Pin.Grant.Access = "writer" },
		"operation": func(a *Approval) { a.Operation = hash("other")[:32] },
		"range":     func(a *Approval) { a.Range.Digest = hash("other") },
		"tip":       func(a *Approval) { a.Observed.Head.Tip = hash("other")[:40] },
		"expiry":    func(a *Approval) { a.Expires = a.Observed.At },
	} {
		t.Run(name, func(t *testing.T) {
			bad := a
			mutate(&bad)
			s, err := Install(ctx, j, gen, v, bad, never)
			reject(t, s, err, ErrInvalid)
		})
	}
	s, err := Install(ctx, j, gen, v, a, nil)
	reject(t, s, err, ErrCapability)
	s, err = Install(ctx, j, gen, nil, a, never)
	reject(t, s, err, ErrInvalid)
	s, err = Install(ctx, j, gen-1, v, a, never)
	reject(t, s, err, clonejournal.ErrChanged)
	other := a
	other.Observed.Digest = hash("same head, different observation")
	s, err = Install(ctx, j, gen, v, other, never)
	reject(t, s, err, clonejournal.ErrChanged)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	s, err = Install(canceled, j, gen, v, a, never)
	reject(t, s, err, context.Canceled)
	unavailable := j
	unavailable.Anchor = nil
	s, err = Install(ctx, unavailable, gen, v, a, never)
	reject(t, s, err, clonejournal.ErrCapability)
	must(t, os.Mkdir(a.Destination, 0700))
	s, err = Install(ctx, j, gen, v, a, never)
	reject(t, s, err, checkout.ErrChanged)
	must(t, os.Remove(a.Destination))
	parent := filepath.Dir(a.Destination)
	must(t, os.Rename(parent, filepath.Join(privateDir(t), "displaced")))
	must(t, os.Mkdir(parent, 0700))
	s, err = Install(ctx, j, gen, v, a, never)
	reject(t, s, err, ErrInvalid)
	if read(t, j).Generation != gen {
		t.Fatal("bad input changed state")
	}
	missing(t, a.Destination)
}

func TestFinalGate(t *testing.T) {
	v := receive(t, gitraw.SHA1, false)
	for name, want := range map[string]error{
		"remote": ErrRecheck, "grant": ErrRecheck, "operation": ErrRecheck, "host": ErrRecheck,
		"expired": clonejournal.ErrTime, "policy": clonejournal.ErrTime, "regression": clonejournal.ErrTime,
		"cancel": context.Canceled, "occupied": checkout.ErrChanged, "journal": clonejournal.ErrState,
		"permissions": clonejournal.ErrStorage, "anchor": clonejournal.ErrState, "extra": clonejournal.ErrStorage,
		"stage": checkout.ErrCleanup,
	} {
		t.Run(name, func(t *testing.T) {
			j, gen, a := fixture(t, v)
			now := int64(100)
			if name == "policy" {
				a.Expires = a.Observed.PolicyExpires + 1
			}
			j.Now = func(context.Context) (int64, error) { return now, nil }
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			parent := filepath.Dir(a.Destination)
			s, err := Install(ctx, j, gen, v, a, func(ctx context.Context) (Approval, error) {
				fresh := a
				switch name {
				case "remote":
					fresh.Observed.Head.Commit = hash("new checkpoint")[:40]
				case "grant":
					fresh.Pin.Grant.Access = "writer"
				case "operation":
					fresh.Operation = hash("new operation")[:32]
				case "host":
					return a, privateFailure
				case "expired":
					now = a.Expires
				case "policy":
					now = a.Observed.PolicyExpires
				case "regression":
					now--
				case "cancel":
					cancel()
					<-ctx.Done()
				case "occupied":
					must(t, os.WriteFile(a.Destination, []byte("mine"), 0600))
				case "journal":
					must(t, os.WriteFile(filepath.Join(j.Dir, "state"), []byte("{}"), 0600))
				case "permissions":
					must(t, os.Chmod(filepath.Join(j.Dir, "state"), 0644))
				case "anchor":
					j.Anchor.(*slot).seal.Digest[0] ^= 1
				case "extra":
					must(t, os.WriteFile(filepath.Join(j.Dir, "unexpected"), []byte("mine"), 0600))
				case "stage":
					entries, err := os.ReadDir(parent)
					must(t, err)
					must(t, os.WriteFile(filepath.Join(parent, entries[0].Name(), ".git", "index"), []byte("mine"), 0600))
				}
				return fresh, nil
			})
			reject(t, s, err, want)
			if name == "occupied" {
				data, err := os.ReadFile(a.Destination)
				if err != nil || string(data) != "mine" {
					t.Fatal("destination overwritten")
				}
				return
			}
			missing(t, a.Destination)
			list, err := os.ReadDir(parent)
			must(t, err)
			if name == "stage" {
				if len(list) != 1 {
					t.Fatal("removed unrecognized staging")
				}
			} else if len(list) != 0 {
				t.Fatal("leftover plaintext on failure")
			}
			if want == ErrRecheck || want == clonejournal.ErrTime || want == context.Canceled {
				after := read(t, j)
				i := after.Installation
				if i.Attempt != a.Attempt || i.Stage.Operation != a.Operation || i.AuthorizedAt != 0 ||
					i.CompletedAt != 0 || after.TimeFloor < now {
					t.Fatal("lost attempt, receipt, time or unauthorized publication")
				}
			}
		})
	}
}

func TestUncertainReceiptAndCompletion(t *testing.T) {
	ctx := t.Context()
	v := receive(t, gitraw.SHA256, false)
	for _, phase := range []string{"receipt", "approval", "completion"} {
		t.Run(phase, func(t *testing.T) {
			j, gen, a := fixture(t, v)
			// Lose a response after the external slot accepts the new image.
			j.Anchor.(*slot).failAfter = gen + map[string]uint64{"receipt": 2, "approval": 3, "completion": 4}[phase]
			calls := 0
			check := func(ctx context.Context) (Approval, error) { calls++; return a, nil }
			s, err := Install(ctx, j, gen, v, a, check)
			reject(t, s, err, clonejournal.ErrState)
			s = read(t, j)
			if phase == "completion" {
				if !errors.Is(err, ErrUncertain) || s.Installation.CompletedAt == 0 {
					t.Fatal("lost anchored integration")
				}
				must(t, os.Rename(a.Destination, filepath.Join(privateDir(t), "saved")))
			} else if s.Installation.CompletedAt != 0 {
				t.Fatal("premature completion")
			}
			missing(t, a.Destination)
			retry, err := Install(ctx, j, s.Generation, v, a, check)
			reject(t, retry, err, clonejournal.ErrBlocked)
			if phase == "receipt" && calls != 0 || phase != "receipt" && calls != 1 {
				t.Fatal("repeated recheck or unprotected handoff")
			}
			missing(t, a.Destination)
		})
	}
}
