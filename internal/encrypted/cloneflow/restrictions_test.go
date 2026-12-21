//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/managedread"
)

// Construct an offline negative vector with a real signature, a valid final
// snapshot and an incompatible intermediate change to a published schema.
// These bytes are never handed to a transport or to the genesis signer.
func invalidTransition(t *testing.T, f *fixture, p publication) outergit.Entry {
	t.Helper()
	ctx := t.Context()
	dir, _ := makeSource(t, f.cfg.Binding.Inner)
	path := filepath.Join(dir, ".engram/schemas/note@v1.md")
	original, err := os.ReadFile(path)
	must(t, err)
	edit := bytes.Replace(original, []byte("maxLength: 200"), []byte("maxLength: 201"), 1)
	for _, data := range [][]byte{edit, original} {
		must(t, os.WriteFile(path, data, 0600))
		git(t, dir, "commit", "-a", "-q", "--no-gpg-sign", "-m", "Synthetic schema transition")
	}
	store, err := managedread.Open(ctx, dir)
	must(t, err)
	a, err := store.AuditAccepted(ctx)
	must(t, err)
	if len(a.Audits) != 5 || a.Snapshots[a.Tip].Validation.HasErrors() ||
		!slices.ContainsFunc(a.Audits[3].Validation.Findings, func(x checker.Finding) bool { return x.Code == "E504" }) {
		t.Fatal("missing invalid transition or valid final snapshot")
	}
	git(t, dir, "update-ref", "refs/heads/engram", a.Tip)
	data := git(t, dir, "bundle", "create", "--version=3", "-", "refs/heads/engram")
	defer clear(data)
	w := f.writer.Public().(ed25519.PublicKey)
	cp := p.release.Result
	header := fmt.Sprintf("engram-data/v1-draft.2\nchannel %s\npolicy %s\nwriter %s\noperation %s\ninner %s\nbase -\ntip %s\nbundle %d %s\n\n",
		cp.Channel, cp.Policy, hash(w), nonce(), cp.Inner, a.Tip, len(data), hash(data))
	plain := append([]byte(header), data...)
	defer clear(plain)
	r := f.publisher
	encrypted, err := r.age.Encrypt(ctx, ageprovider.Data, []string{p.epoch}, source(plain))
	must(t, err)
	file := wire.File{Path: "parts/00000000", Size: int64(len(encrypted)), SHA256: hash(encrypted)}
	record := wire.Record{Binding: r.wirePin(), Sequence: 3, Revision: 1, Epoch: 1, Kind: wire.Data,
		Previous: cp.Policy, Policy: cp.Policy, Parent: p.release.PolicyCommit, Files: []wire.File{file}}
	exact, err := record.MarshalText()
	must(t, err)
	raw, signature, err := r.profile.Sign(ctx, record, w, func(ctx context.Context, kind string, b []byte) ([]byte, error) {
		if ctx.Err() != nil || kind != wire.Data || !bytes.Equal(exact, b) {
			return nil, ErrTrust
		}
		return ed25519.Sign(f.writer, b), nil
	})
	must(t, err)
	env := outergit.Envelope{Kind: outergit.Data, Record: raw, Signature: signature, Payloads: map[string][]byte{file.Path: encrypted}}
	oid, err := outergit.CommitID(r.dst.Format, record.Parent, env)
	must(t, err)
	return outergit.Entry{ID: oid, Parent: record.Parent, Envelope: env}
}

func TestSignedRestrictionsSurviveFailedSuffix(t *testing.T) {
	f := fixtureFor(t, "sha1", "sha256")
	ctx := t.Context()
	p := f.publish(t)
	r := f.publisher
	wrong := invalidTransition(t, f, p)
	for _, name := range []string{"different-data-tip", "invalid-inner-history"} {
		t.Run(name, func(t *testing.T) {
			j, state := f.createJournal(t, p.creation.Scope)
			state, err := j.PrepareCreation(ctx, state.Generation, p.creation)
			must(t, err)
			original, err := os.ReadFile(filepath.Join(j.Dir, "state"))
			must(t, err)
			var rejected bool
			_, err = j.Receive(ctx, state.Generation, func(ctx context.Context, floor wire.RestrictiveFloor, keep clonejournal.Keep) (clonejournal.Audit, error) {
				var empty clonejournal.Audit
				if name == "different-data-tip" {
					// The authorized root is present but the proposed data ID isn't.
					// An unobserved D1 must never serve as the trusted ancestry floor.
					v, _, err := r.scan(ctx, floor, keep, p.creation.Authorization.Commit, wrong.ID, f.member, time.Now().Unix(), false)
					rejected = err != nil && v == (verifiedLine{})
					return empty, err
				}
				// Replay the alternate signed vector in private through the same
				// restriction cursor and full verifier as the framed Git reader.
				receiver, err := r.profile.NewReceiver(ctx, r.wirePin(), limits(), floor)
				if err != nil {
					return empty, err
				}
				walk := inbound{receiver: receiver, keep: keep}
				line := p.entries
				line[2] = wrong
				for _, entry := range line {
					if err := walk.step(ctx, entry); err != nil {
						return empty, err
					}
				}
				if err := receiver.Finish(); err != nil {
					return empty, err
				}
				v, err := r.audit(ctx, line[:], floor, f.member, time.Now().Unix())
				rejected = errors.Is(err, errInnerHistory) && v == (verifiedLine{})
				return empty, err
			})
			if !rejected || err == nil {
				t.Fatal("did not reject the intended suffix")
			}
			after, err := j.Read(ctx)
			must(t, err)
			if !after.RefreshRequired || after.Observed.At != 0 || after.Receipt != "" || after.Installation.Attempt != "" ||
				len(after.Holds) != 2 || after.Holds[0].OID != p.creation.Authorization.Commit ||
				after.Holds[1].OID != p.release.PolicyCommit || !after.Holds[1].PreventiveOnly {
				t.Fatal("failed suffix lost restrictions or acquired authority")
			}
			// Restore every journal byte to the state before reception. The remote
			// remains unchanged, yet the separate generation must block this image.
			must(t, r.CheckHead(ctx, p.release.Result))
			must(t, os.WriteFile(filepath.Join(j.Dir, "state"), original, 0600))
			if _, err := j.Read(ctx); !errors.Is(err, clonejournal.ErrState) {
				t.Fatal("accepted a rollback of pending restrictions")
			}
			if _, data, err := r.Receive(ctx, j, state.Generation, f.member, nil); err == nil || data != (Result{}) {
				t.Fatal("restored journal returned a result")
			}
		})
	}
}
