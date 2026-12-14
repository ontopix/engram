//go:build darwin && arm64 && !ios

package receipts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/evidence"
)

func rejected(t *testing.T, j Journal) {
	t.Helper()
	c, err := j.Open(t.Context())
	if _, ok := err.(Error); !ok || c.Host != nil || c.Store != nil {
		t.Fatal("returned an untrusted controller or provider diagnostic")
	}
	if j.Create(t.Context()) == nil {
		t.Fatal("silently replaced a controller")
	}
}

func repin(j Journal, p Pin) Journal {
	h := *j.Host.(*host)
	h.pin = p
	j.Pin, j.Host, j.Authenticate = p, &h, h.authenticate
	return j
}

func TestIndependentPinAndAuthority(t *testing.T) {
	a, b, p := setup(t)
	ctx := t.Context()
	bad := b
	bad.Pin.Authority = label("unreviewed")
	if bad.Create(ctx) != ErrTrust {
		t.Fatal("unreviewed first use")
	}
	req := issue(t, a, b)
	before := seal(t, b)
	for _, mutate := range []func(*Pin){
		func(p *Pin) { p.Controller = label("other installation") },
		func(p *Pin) { p.Local = p.Plan.Issuer },
		func(p *Pin) { p.Authority = label("substitute mandate") },
		func(p *Pin) { p.Obligations = label("no exposure") },
		func(p *Pin) { p.Plan.ID = id("new instruction") },
		func(p *Pin) { p.Plan.Operation = id("another operation") },
		func(p *Pin) { p.Plan.Verification.Authorization.Target = label("other target") },
		func(p *Pin) { p.Plan.Subject.Destination = label("other endpoint") },
		func(p *Pin) { p.Plan.Subject.Tip = label("other tip")[:40] },
		func(p *Pin) { p.Plan.Verification.PolicyExpires++ },
		func(p *Pin) { p.Plan.Expires++ },
	} {
		pin := b.Pin
		mutate(&pin)
		// Even a host willing to authenticate a different mandate cannot
		// change the already anchored context before the first reservation.
		substitute := repin(b, pin)
		rejected(t, substitute)
		if substitute.Bind(ctx) == nil {
			t.Fatal("replacement through Bind")
		}
	}
	c := open(t, b)
	h := b.Host.(*host)
	h.missing = true
	rejected(t, b)
	if raw, err := c.Receive(ctx, p, req, audit); err == nil || raw != nil {
		t.Fatal("lost authority after open")
	}
	h.missing = false
	if before != seal(t, b) {
		t.Fatal("failed admission altered the anchor")
	}
}

func TestNonceIndexSpansIndependentChannels(t *testing.T) {
	a, b, p := setup(t)
	ctx := t.Context()
	req := issue(t, a, b)
	_, err := open(t, b).Receive(ctx, p, req, audit)
	must(t, err)
	pin := b.Pin
	pin.Plan.Subject.Channel = id("another channel")
	pin.Plan.Verification.Authorization.Channel = pin.Plan.Subject.Channel
	pin.Authority = label("other approval")
	if repin(b, pin).Bind(ctx) == nil {
		t.Fatal("reused ID")
	}
	pin.Plan.ID = id("independent instruction")
	other := repin(b, pin)
	must(t, other.Bind(ctx))
	reused := replace(t, a, req, p.Subject.Channel, pin.Plan.Subject.Channel)
	reused = replace(t, a, reused, p.ID, pin.Plan.ID)
	c := open(t, other)
	before := seal(t, b)
	if raw, err := c.Receive(ctx, pin.Plan, reused, audit); err == nil || raw != nil || seal(t, b) != before {
		t.Fatal("accepted a signed request reusing a nonce")
	}
	fresh := replace(t, a, reused, nonce(t, req), label("fresh nonce"))
	_, err = c.Receive(ctx, pin.Plan, fresh, audit)
	must(t, err)
	saved, receipt := load(t, b)
	if !bytes.Equal(saved, req) || receipt == nil {
		t.Fatal("lost other transcript")
	}
}

func TestRollbackAndMissingEvidence(t *testing.T) {
	for _, damage := range []string{"before-reserve", "before-consumption", "same-generation", "missing-result", "lost-slot", "old-slot", "lost-mandate", "lost-keys", "cloned-directory"} {
		t.Run(damage, func(t *testing.T) {
			a, b, p := setup(t)
			ctx := t.Context()
			req := issue(t, a, b)
			empty := read(t, b, stateName)
			oldSeal := seal(t, b)
			var pending []byte
			c := open(t, b)
			receipt, err := c.Receive(ctx, p, req, func(ctx context.Context, p evidence.Plan) (evidence.Result, error) {
				pending = read(t, b, stateName)
				return audit(ctx, p)
			})
			must(t, err)
			// The independently retained head and signed receipt exist in
			// every case. Neither can recreate local obligations.
			path := filepath.Join(b.Dir, stateName)
			switch damage {
			case "before-reserve":
				must(t, os.WriteFile(path, empty, 0600))
			case "before-consumption":
				must(t, os.WriteFile(path, pending, 0600))
			case "same-generation":
				var im image
				must(t, json.Unmarshal(pending, &im))
				im.Generation = seal(t, b).Generation
				raw, err := json.Marshal(im)
				must(t, err)
				must(t, os.WriteFile(path, raw, 0600))
			case "missing-result":
				must(t, os.Remove(path))
			case "lost-slot":
				b.Anchor.(*slot).unavailable = true
			case "old-slot":
				b.Anchor.(*slot).seal = oldSeal
			case "lost-mandate":
				b.Host.(*host).missing = true
			case "lost-keys":
				delete(b.Host.(*host).keys, p.Audience)
			case "cloned-directory":
				original := read(t, b, stateName)
				must(t, os.Rename(b.Dir, b.Dir+"-original"))
				must(t, os.Mkdir(b.Dir, 0700))
				must(t, os.WriteFile(path, original, 0600))
			}
			rejected(t, b)
			if stored, reply, err := c.Store.Load(ctx, p.ID); err == nil || stored != nil || reply != nil {
				t.Fatal("stale handle returned evidence")
			}
			if c.Store.Complete(ctx, p.ID, req, receipt) == nil {
				t.Fatal("receipt alone restored trust")
			}
			if raw, err := c.Receive(ctx, p, req, audit); err == nil || raw != nil {
				t.Fatal("resume with missing evidence")
			}
		})
	}
}

func TestUnsealedStageBlocksEvenWithValidSignature(t *testing.T) {
	a, b, p := setup(t)
	ctx := t.Context()
	req := issue(t, a, b)
	raw, err := open(t, b).Receive(ctx, p, req, func(ctx context.Context, p evidence.Plan) (evidence.Result, error) {
		b.Anchor.(*slot).failBefore = seal(t, b).Generation + 1
		return audit(ctx, p)
	})
	if err == nil || raw != nil {
		t.Fatal("released unsealed result")
	}
	stage := read(t, b, stageName)
	if sha256.Sum256(stage) == seal(t, b).Digest {
		t.Fatal("expected old anchor")
	}
	rejected(t, b)
	if !bytes.Equal(stage, read(t, b, stageName)) {
		t.Fatal("discarded uncertain evidence")
	}
}

func TestSealedStageCannotOverwriteSubstitution(t *testing.T) {
	a, b, p := setup(t)
	ctx := t.Context()
	req := issue(t, a, b)
	b.Anchor.(*slot).failAfter = seal(t, b).Generation + 2
	if raw, err := open(t, b).Receive(ctx, p, req, audit); err == nil || raw != nil {
		t.Fatal("expected lost consumption acknowledgement")
	}
	stage := read(t, b, stageName)
	other := []byte("unrelated private file")
	must(t, os.WriteFile(filepath.Join(b.Dir, stateName), other, 0600))
	rejected(t, b)
	if !bytes.Equal(other, read(t, b, stateName)) || !bytes.Equal(stage, read(t, b, stageName)) {
		t.Fatal("overwrote a substituted predecessor or discarded evidence")
	}
}

func TestReceiptCannotRebuildIssuerState(t *testing.T) {
	a, b, p := setup(t)
	ctx := t.Context()
	req := issue(t, a, b)
	reply, err := open(t, b).Receive(ctx, p, req, audit)
	must(t, err)
	c := open(t, a)
	must(t, os.Remove(filepath.Join(a.Dir, stateName)))
	if c.Record(ctx, p, reply) == nil || c.Store.Complete(ctx, p.ID, req, reply) == nil {
		t.Fatal("reconstructed missing issuer evidence from the peer")
	}
	rejected(t, a)
}

func TestIssuerLostAcceptanceAck(t *testing.T) {
	a, b, p := setup(t)
	ctx := t.Context()
	req := issue(t, a, b)
	reply, err := open(t, b).Receive(ctx, p, req, audit)
	must(t, err)
	a.Anchor.(*slot).failAfter = seal(t, a).Generation + 1
	if err := open(t, a).Record(ctx, p, reply); err != evidence.ErrUnresolved {
		t.Fatal("uncertain acceptance reported success")
	}
	accepted := seal(t, a)
	must(t, open(t, a).Record(ctx, p, reply))
	if seal(t, a) != accepted {
		t.Fatal("accepted the same receipt twice")
	}
}

func TestPrivateStorage(t *testing.T) {
	for _, damage := range []string{"directory", "public", "hardlink", "symlink", "stage-symlink", "ancestor-link", "git", "bare", "unexpected", "oversize", "partial", "empty"} {
		t.Run(damage, func(t *testing.T) {
			a, _, _ := setup(t)
			must(t, a.Create(t.Context()))
			parent := filepath.Dir(a.Dir)
			path := filepath.Join(a.Dir, stateName)
			other := filepath.Join(parent, "other")
			switch damage {
			case "directory":
				must(t, os.Chmod(a.Dir, 0750))
			case "public":
				must(t, os.Chmod(path, 0644))
			case "hardlink":
				must(t, os.Link(path, other))
			case "symlink":
				must(t, os.Rename(path, other))
				must(t, os.Symlink(other, path))
			case "stage-symlink":
				must(t, os.Symlink(path, filepath.Join(a.Dir, stageName)))
			case "ancestor-link":
				must(t, os.Rename(a.Dir, other))
				must(t, os.Symlink(other, a.Dir))
			case "git":
				must(t, os.WriteFile(filepath.Join(parent, ".git"), []byte("gitdir: elsewhere"), 0600))
			case "bare":
				must(t, os.Mkdir(filepath.Join(parent, "objects"), 0700))
			case "unexpected":
				must(t, os.Mkdir(filepath.Join(a.Dir, "other"), 0700))
			case "oversize":
				must(t, os.Truncate(path, maxBytes+1))
			case "partial":
				must(t, os.Truncate(path, 15))
			case "empty":
				must(t, os.Truncate(path, 0))
			}
			rejected(t, a)
		})
	}
}

func TestNoSecretsOrDiagnostics(t *testing.T) {
	a, b, p := setup(t)
	req := issue(t, a, b)
	c := open(t, b)
	reply, err := c.Receive(t.Context(), p, req, audit)
	must(t, err)
	must(t, open(t, a).Record(t.Context(), p, reply))
	for _, j := range []Journal{a, b} {
		raw := read(t, j, stateName)
		for _, k := range []Journal{a, b} {
			key := k.Host.(*host).key
			for _, secret := range [][]byte{key, key.Seed()} {
				if bytes.Contains(raw, secret) || bytes.Contains(raw, []byte(hex.EncodeToString(secret))) ||
					bytes.Contains(raw, []byte(base64.StdEncoding.EncodeToString(secret))) {
					t.Fatal("persisted signing material")
				}
			}
		}
		for _, v := range []any{j, j.Pin, c.Store, c.Host} {
			if _, err := json.Marshal(v); err == nil {
				t.Fatal("generic serialization allowed")
			}
			message := fmt.Sprintf("%+v %#v", v, v)
			for _, private := range []string{j.Dir, p.ID, p.Subject.Tip, j.Pin.Authority, failure.Error()} {
				if strings.Contains(message, private) {
					t.Fatal("private diagnostic")
				}
			}
		}
	}
}

func TestDirectoryLockAcrossProcesses(t *testing.T) {
	if os.Getenv("RECEIPTS_LOCK_CHILD") == "1" {
		dir, err := os.Getwd()
		must(t, err)
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		if _, err := lock(ctx, dir); err != ErrCanceled {
			t.Fatal("bypassed process lock")
		}
		return
	}
	dir := privateDir(t)
	d, err := lock(t.Context(), dir)
	must(t, err)
	defer d.close()
	exe, err := os.Executable()
	must(t, err)
	child := exec.CommandContext(t.Context(), exe, "-test.run=^TestDirectoryLockAcrossProcesses$")
	child.Env = []string{"RECEIPTS_LOCK_CHILD=1"}
	child.Dir = dir
	must(t, child.Run())
}
