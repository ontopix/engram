//go:build darwin && arm64 && !ios && ed25519lab

package receipts

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/labsign"
)

func native(t *testing.T, root ed25519.PublicKey) verifier {
	t.Helper()
	helper := os.Getenv("ENGRAM_ED25519_LAB_HELPER")
	pin, err := hex.DecodeString(os.Getenv("ENGRAM_ED25519_LAB_SHA256"))
	if helper == "" || err != nil || len(pin) != sha256.Size {
		t.Fatal("supply the reviewed point checker and its independent SHA-256 pin")
	}
	profile, err := labsign.NewNative(t.Context(), root, helper, [32]byte(pin), 3*time.Second)
	must(t, err)
	return profile.VerifyEvidence
}

// The parent owns both external slots between processes. Private pipes carry
// only synthetic provisioning, public keys, seals and a comparison digest.
// Neither signed packet nor a signing capability goes to the new process.
type provisioned Pin
type peerInput struct {
	Dir    string
	Pin    provisioned
	Seal   clonejournal.Seal
	Public ed25519.PublicKey
}
type restartInput struct {
	Root            ed25519.PublicKey
	Admin, Verifier peerInput
}
type restartOutput struct {
	Admin, Verifier clonejournal.Seal
	Receipt         [32]byte
}

func restart(t *testing.T) {
	var in restartInput
	must(t, json.NewDecoder(os.Stdin).Decode(&in))
	p := in.Admin.Pin.Plan
	if p != in.Verifier.Pin.Plan || p.Subject.Root != hash(in.Root) {
		t.Fatal("wrong independently retained inputs")
	}
	peer := func(input peerInput) Journal {
		keys := map[evidence.Peer]ed25519.PublicKey{p.Issuer: bytes.Clone(in.Admin.Public), p.Audience: bytes.Clone(in.Verifier.Public)}
		j := station(input.Dir, Pin(input.Pin), keys, nil, native(t, in.Root), &slot{seal: input.Seal})
		j.Host.(*host).now = p.Verification.PolicyExpires
		return j
	}
	a, b := peer(in.Admin), peer(in.Verifier)
	ctx := t.Context()
	admin, verifier := open(t, a), open(t, b)
	req, _, err := admin.Store.Load(ctx, p.ID)
	must(t, err)
	reply, err := verifier.Receive(ctx, p, req, func(context.Context, evidence.Plan) (evidence.Result, error) {
		t.Fatal("repeated the handover")
		return evidence.Result{}, failure
	})
	must(t, err)
	must(t, admin.Record(ctx, p, reply))
	out := restartOutput{Admin: seal(t, a), Verifier: seal(t, b), Receipt: sha256.Sum256(reply)}
	must(t, json.NewEncoder(os.Stdout).Encode(out))
	os.Exit(0) // Terminate both peers without cleanup or retained Go state.
}

func TestNativeBothPeersRestart(t *testing.T) {
	if os.Getenv("RECEIPTS_RESTART_CHILD") == "1" {
		restart(t)
		return
	}
	root, _ := keypair(t)
	a, b, p := setupWithRoot(t, root, native(t, root))
	b.Host.(*host).verify = native(t, root)
	ctx := t.Context()
	req := issue(t, a, b)
	b.Anchor.(*slot).failAfter = seal(t, b).Generation + 2 // reserve, then consume
	calls := 0
	raw, err := open(t, b).Receive(ctx, p, req, func(ctx context.Context, p evidence.Plan) (evidence.Result, error) {
		calls++
		return audit(ctx, p)
	})
	if err != evidence.ErrUnresolved || raw != nil || calls != 1 {
		t.Fatal("wrong interruption boundary")
	}
	var pending image
	stage := read(t, b, stageName)
	must(t, json.Unmarshal(stage, &pending))
	if sha256.Sum256(stage) != seal(t, b).Digest || len(pending.Entries) != 1 || len(pending.Entries[0].Reply) == 0 {
		t.Fatal("consumption and receipt were not sealed together")
	}
	want := sha256.Sum256(pending.Entries[0].Reply)
	input := func(j Journal) peerInput {
		h := j.Host.(*host)
		clear(h.key)
		h.key = nil
		return peerInput{Dir: j.Dir, Pin: provisioned(j.Pin), Seal: seal(t, j), Public: h.keys[j.Pin.Local]}
	}
	in := restartInput{Root: root, Admin: input(a), Verifier: input(b)}
	exe, err := os.Executable()
	must(t, err)
	for i := range 2 {
		buf, err := json.Marshal(in)
		must(t, err)
		child := exec.CommandContext(ctx, exe, "-test.run=^TestNativeBothPeersRestart$")
		child.Dir = privateDir(t)
		child.Env = []string{
			"RECEIPTS_RESTART_CHILD=1",
			"ENGRAM_ED25519_LAB_HELPER=" + os.Getenv("ENGRAM_ED25519_LAB_HELPER"),
			"ENGRAM_ED25519_LAB_SHA256=" + os.Getenv("ENGRAM_ED25519_LAB_SHA256"),
		}
		child.Stdin = bytes.NewReader(buf)
		out, err := child.Output()
		must(t, err)
		var got restartOutput
		must(t, json.Unmarshal(out, &got))
		// On the first restart both clocks advance and only the issuer
		// accepts a result. The second restart changes neither generation.
		if got.Receipt != want || got.Admin.Generation != in.Admin.Seal.Generation+2*uint64(1-i) ||
			got.Verifier.Generation != in.Verifier.Seal.Generation+uint64(1-i) ||
			got.Admin.Digest != sha256.Sum256(read(t, a, stateName)) ||
			got.Verifier.Digest != sha256.Sum256(read(t, b, stateName)) {
			t.Fatal("changed result, repeated acceptance or invalid seal")
		}
		in.Admin.Seal, in.Verifier.Seal = got.Admin, got.Verifier
	}
}
