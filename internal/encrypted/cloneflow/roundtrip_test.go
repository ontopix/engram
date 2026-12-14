//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/install"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/managedread"
)

// Examine the entire uncompressed public closure, including prior trees
// and records rather than just the files visible at the final tip.
func inspectOuter(t *testing.T, r *Reader, cp evidence.Checkpoint, privateMarkers ...[]byte) {
	t.Helper()
	ctx := t.Context()
	tx, err := localbare.Open(ctx, r.bare, r.dst, r.identity)
	must(t, err)
	stream, err := tx.Objects(ctx, r.dst, cp.Commit)
	must(t, err)
	raw, err := io.ReadAll(io.LimitReader(stream, (96<<20)+1))
	closeErr := stream.Close()
	must(t, err)
	must(t, closeErr)
	if len(raw) > 96<<20 || bytes.Count(raw, []byte(wire.Profile+"\n")) != int(cp.Sequence) || !bytes.Contains(raw, []byte("keys.age")) ||
		!bytes.Contains(raw, []byte("access.age")) || !bytes.Contains(raw, []byte("age-encryption.org/v1")) {
		t.Fatal("missing encrypted public inventory")
	}
	for _, text := range []string{"E4 private editorial marker.", "private-attachment.bin", "topics/why-files.md", "why-files.md",
		"note@v1.md", "E4 private initial message", "E4 Synthetic", "AGE-SECRET-KEY-", cp.Tip} {
		privateMarkers = append(privateMarkers, []byte(text))
	}
	privateMarkers = append(privateMarkers, bytes.Repeat([]byte{0, 255, 1, 13, 10}, 16))
	for _, marker := range privateMarkers {
		if len(marker) == 0 || bytes.Contains(raw, marker) {
			t.Fatal("private marker found in public history or missing test marker")
		}
	}
}

func checkAudits(t *testing.T, source, restored string) {
	t.Helper()
	audit := func(dir string) *managedread.AcceptedAudit {
		s, e := managedread.Open(t.Context(), dir)
		must(t, e)
		a, e := s.AuditAccepted(t.Context())
		must(t, e)
		return a
	}
	a, b := audit(source), audit(restored)
	if a.Tip != b.Tip || len(a.Audits) != 3 || !reflect.DeepEqual(a.Validation, b.Validation) || !reflect.DeepEqual(a.Audits, b.Audits) {
		t.Fatal("restored history and validation differ")
	}
}

func TestE4RoundTrip(t *testing.T) {
	for _, formats := range [][2]string{{"sha1", "sha256"}, {"sha256", "sha1"}} {
		t.Run(formats[0]+"-in-"+formats[1], func(t *testing.T) {
			ctx := t.Context()
			f := fixtureFor(t, formats[0], formats[1])
			published := f.publish(t)
			cp, receipt := published.release.Result, published.receipt
			cipherRing := published.entries[1].Payloads["keys.age"]
			published = publication{}
			original := f.export.Range()
			destination := filepath.Join(private(t), "restored")
			id, err := checkout.DestinationID(destination)
			must(t, err)
			branch := "refs/heads/restored"
			grant := f.member.Grant
			operation, expires := nonce(), f.expires-60
			order := cloneOrder{receipt: receipt, destination: destination, branch: branch, operation: operation,
				minimum: cp, grant: grant, expires: expires}
			invite := issue(t, f.publisher.profile, evidence.Plan{
				Purpose: evidence.Invitation, Operation: operation, Subject: cp, Grant: grant,
				Scope: invitationScope(receipt, id, branch), Expires: expires,
			}, "administrator", "member")
			inspectOuter(t, f.publisher, cp, f.member.Identity, []byte(grant.Recipient), []byte(receipt), invite.raw, []byte(original.Digest))

			// Make the original source path and acquisition scratch unavailable.
			// Preserve the fixture solely as a comparison oracle after installation.
			oracle := filepath.Join(private(t), "oracle")
			must(t, os.Rename(f.origin, oracle))
			must(t, os.Remove(f.cfg.Scratch))
			f.publisher, f.export = nil, nil
			clear(f.admin)
			clear(f.writer)
			clear(f.author.Identity)
			clear(f.custodian)
			cfg := f.cfg
			cfg.Scratch = private(t)
			reader, err := Open(ctx, cfg)
			must(t, err)
			pin := clonejournal.Pin{Binding: cp.Binding, Checkout: id, Branch: branch, Approval: hash(invite.raw), Minimum: cp, Grant: grant}
			checkInvitationIsolation(t, reader, order, pin, invite)
			authenticate := order.authenticate(reader, invite)
			altered := pin
			altered.Grant.Access = "writer"
			if _, err := journal(t, altered).Create(ctx, authenticate); err == nil {
				t.Fatal("reader invitation escalated")
			}
			j := journal(t, pin)
			state, err := j.Create(ctx, authenticate)
			must(t, err)
			if _, err := j.BeginInstall(ctx, state.Generation, nonce()); err == nil {
				t.Fatal("invitation bypassed receipt")
			}
			state, err = j.Read(ctx)
			must(t, err)

			wrong := f.member
			wrong.Identity, _, err = reader.age.Generate(ctx)
			must(t, err)
			plain, err := reader.age.Decrypt(ctx, ageprovider.Keyring, 3, wrong.Identity, source(cipherRing))
			if err == nil || len(plain) != 0 {
				clear(plain)
				t.Fatal("unenrolled identity decrypted the initial ring")
			}
			_, refused, err := reader.Receive(ctx, j, state.Generation, wrong, nil)
			clear(wrong.Identity)
			if err == nil || refused != (Result{}) {
				t.Fatal("unenrolled key restored data")
			}
			state, err = j.Read(ctx)
			must(t, err)
			if !state.RefreshRequired || state.Observed.At != 0 {
				t.Fatal("failed acquisition raised observation")
			}
			state, got, err := reader.Receive(ctx, j, state.Generation, f.member, nil)
			must(t, err)
			if got.Data == nil || got.Checkpoint != cp || got.Data.Range() != original || got.Data.OperationID() == "" ||
				state.RefreshRequired || state.Observed.Head != cp || got.Digest != state.Observed.Digest || got.Expires != f.expires {
				t.Fatal("invited acquisition mismatch")
			}
			if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("observation installed a checkout")
			}
			incorrect := got
			incorrect.Digest = hash([]byte("unrelated private audit"))
			if err := reader.Recheck(ctx, incorrect, f.member, time.Now().Unix()); err == nil {
				t.Fatal("recheck accepted a mismatched audit digest")
			}
			attempt := nonce()
			a := install.Approval{Pin: pin, Observed: state.Observed, Destination: destination,
				Attempt: attempt, Operation: got.Data.OperationID(), Range: got.Data.Range(), Expires: order.expires}
			rechecked := false
			recheck := func(ctx context.Context) (install.Approval, error) {
				if rechecked || time.Now().Unix() >= min(a.Expires, got.Expires) || pin.Approval != hash(invite.raw) ||
					pin.Minimum != got.Checkpoint || pin.Grant != invite.plan.Grant || a.Observed.Head != cp || a.Pin != pin ||
					a.Operation != got.Data.OperationID() || a.Range != got.Data.Range() {
					return install.Approval{}, ErrTrust
				}
				if err := reader.Recheck(ctx, got, f.member, time.Now().Unix()); err != nil {
					return install.Approval{}, err
				}
				if _, err := order.match(reader, pin, invite); err != nil {
					return install.Approval{}, err
				}
				rechecked = true
				return install.Approval{Pin: pin, Observed: state.Observed, Destination: destination,
					Attempt: attempt, Operation: got.Data.OperationID(), Range: got.Data.Range(), Expires: order.expires}, nil
			}
			completed, err := install.Install(ctx, j, state.Generation, got.Data, a, recheck)
			must(t, err)
			persisted, err := j.Read(ctx)
			must(t, err)
			if !rechecked || persisted.Installation.CompletedAt == 0 || persisted.Installation.Head != cp ||
				persisted.Installation.Attempt != a.Attempt || !reflect.DeepEqual(persisted, completed) {
				t.Fatal("installation receipt missing")
			}
			if strings.TrimSpace(string(git(t, destination, "symbolic-ref", "HEAD"))) != branch {
				t.Fatal("wrong local branch")
			}
			checkClean(t, destination, cp.Tip)
			compareCheckouts(t, oracle, destination)
			checkAudits(t, oracle, destination)
		})
	}
}
