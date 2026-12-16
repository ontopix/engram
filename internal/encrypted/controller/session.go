//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout/host"
	"github.com/ontopix/engram/internal/encrypted/keyvault"
	"github.com/ontopix/engram/internal/encrypted/labsign"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/offlinepull/localrepo"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/securestate"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/pubkeys"
)

const stateName = "scoped-v1.state"

type flight struct {
	Parent, Candidate, Digest, Inner string
}

// Persist both pins. Git identity is sufficient to locate a checkpoint,
// but it is never a substitute for the independently provisioned signer.
type checkpoint struct {
	Remote, Ref                    string
	Anchor                         signer
	Physical                       localbare.Identity
	Root, Branch, Marker, Checkout string
	Pin, Digest                    string
	Pending                        *flight
	Install                        *installation
	Replay                         *retainedReplay `json:",omitempty"`
	OuterSHA256                    bool            `json:",omitempty"`
	Checked                        *checkedPrefix  `json:",omitempty"`
}

type session struct {
	reusedTip  bool
	req        Request
	master     []byte
	store      *securestate.Store
	state      checkpoint
	old        []byte
	age        *ageprovider.Provider
	keys       *keyvault.Keys
	profile    labsign.Profile
	codec      bundle.Codec
	client     outergit.Client
	helper     [32]byte
	base       *outergit.ScopedBase
	line       history
	cached     string
	verifyErr  error
	retryTip   gitraw.OID // full accepted head, including any unsent tail
	partialTip gitraw.OID // exact shorter prefix chosen by this live data worker
	integrated gitraw.OID
	previous   *bundle.Verified
	baseline   *image
	candidate  *checkedPrefix

	batch          *dataBatch
	retryFlight    *flight // only the closed sender from this live sync
	closeTransport func()
}

func (s *session) member() signer { return signing(public(s.keys.Public)) }
func public(p keyvault.Public) pubkeys.Key {
	return pubkeys.Key{Recipient: p.Recipient, Signing: p.Writer}
}

func (s *session) status(st string) Result {
	r := result(st)
	r.Pin = s.state.Pin
	r.Fingerprint = s.member().Pair
	r.Recovery = s.state.Pending != nil || s.state.Install != nil || s.state.Replay != nil
	return r
}

func (s *session) purpose() string { return outergit.ScopedProfile + "/" + s.member().Pair }

// A restored member cannot silently reopen an older unbound journal
// or state from another installation of the same identity. Portable
// pending archives keep their original, installation-independent purpose.
func (s *session) statePurpose() string {
	if s.keys.StateBinding != ([32]byte{}) {
		return s.purpose() + "/restored/" + hex.EncodeToString(s.keys.StateBinding[:])
	}
	return s.purpose()
}

func (s *session) load() error {
	b, err := s.store.Read(stateName)
	if err != nil {
		return ErrConflict
	}
	if b == nil {
		if s.keys.StateBinding != ([32]byte{}) {
			return ErrTrust
		}
		return nil
	}
	plain, err := keyvault.Unseal(s.master, s.statePurpose(), b)
	if err != nil {
		return ErrTrust
	}
	defer clear(plain)
	if !canonical(plain, &s.state) || s.state.Remote == "" || s.state.Ref == "" || s.state.Anchor.Pair == "" {
		return ErrTrust
	}
	s.old = b
	return nil
}

func (s *session) save() error {
	plain, err := json.Marshal(s.state)
	if err != nil {
		return ErrConflict
	}
	defer clear(plain)
	sealed, err := keyvault.Seal(s.master, s.statePurpose(), plain)
	if err != nil {
		return ErrCapability
	}
	if s.store.Replace(stateName, s.old, sealed) != nil {
		return ErrPending
	}
	s.old = sealed
	return nil
}

func (s *session) anchor() (signer, error) {
	if s.req.RootKey == "" {
		if s.old != nil {
			return s.state.Anchor, nil
		}
		return s.member(), nil
	}
	data, err := securestate.ReadPrivate(s.req.RootKey)
	if err != nil {
		return signer{}, ErrTrust
	}
	key, err := pubkeys.Parse(data)
	if err != nil {
		return signer{}, ErrTrust
	}
	return signing(key), nil
}

func private(ctx context.Context, req Request, master []byte) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if req.Drain || req.Watch != 0 {
		return workQueue(ctx, req, master)
	}
	return cycle(ctx, req, master, nil)
}

// Each pass borrows the home lock and the identity only for the lifetime
// of that pass. Never sleep between batches with a checkout or home locked.
func cycle(ctx context.Context, req Request, master []byte, w *worker) (Result, error) {
	return runCycle(ctx, req, master, w, nil)
}

func runCycle(ctx context.Context, req Request, master []byte, w *worker, stage *rootStage) (Result, error) {
	state, err := securestate.Open(ctx, req.Home)
	if err != nil {
		return Result{}, capHome
	}
	defer state.Close()
	age, err := ageprovider.Open(ctx, os.Getenv("ENGRAM_AGE_DIR"))
	if err != nil {
		return Result{}, capAge
	}
	vault := filepath.Join(req.Home, "identity")
	if !req.Pending && (req.Action == "encrypted.identity" || req.Action == "encrypted.restore") {
		if b, e := state.Read(stateName); e != nil || b != nil {
			return Result{}, ErrConflict
		}
		if req.Checkpoint {
			return restoreCheckpoint(ctx, state, age, master, req)
		}
		var p keyvault.Public
		if req.Action == "encrypted.identity" {
			p, err = keyvault.Create(ctx, vault, master, age, "member")
		} else {
			var backup []byte
			backup, err = securestate.ReadPrivate(req.In)
			if err == nil {
				p, err = keyvault.Restore(ctx, vault, master, age, backup)
			}
		}
		if err != nil || p.Role != "member" {
			return Result{}, ErrTrust
		}
		k := public(p)
		out := result("restored")
		if req.Action == "encrypted.identity" {
			if securestate.WritePrivate(req.Out, k.Bytes()) != nil {
				return Result{}, ErrConflict
			}
			out.State = "created"
		}
		out.Fingerprint = k.Fingerprint()
		return out, nil
	}
	keys, err := keyvault.Open(ctx, vault, master, age)
	if err != nil {
		return Result{}, ErrTrust
	}
	defer keys.Destroy()
	if keys.Public.Role != "member" {
		return Result{}, ErrTrust
	}
	s := &session{req: req, master: master, store: state, age: age, keys: keys}
	switch req.Action {
	case "encrypted.public":
		if securestate.WritePrivate(req.Out, public(keys.Public).Bytes()) != nil {
			return Result{}, ErrConflict
		}
		return s.status("public"), nil
	case "encrypted.backup":
		if req.Pending {
			break
		}
		if req.Checkpoint {
			return s.backupCheckpoint(ctx)
		}
		if keys.StateBinding != ([32]byte{}) {
			return Result{}, ErrConflict
		}
		data, err := keyvault.Backup(ctx, vault, master, age)
		if err != nil || securestate.WritePrivate(req.Out, data) != nil {
			return Result{}, ErrConflict
		}
		return s.status("backed-up"), nil
	}
	if err = s.load(); err != nil {
		return Result{}, err
	}
	if req.Action != "encrypted.status" || req.Queue {
		if !host.TrustedGit() {
			return Result{}, capSystemGit
		}
		ctx = gitraw.WithSystemGit(ctx, host.Git)
		scratch, err := os.MkdirTemp(req.Home, "quarantine-")
		if err != nil {
			return Result{}, capScratch
		}
		defer os.RemoveAll(scratch)
		ctx, err = outergit.WithScratch(ctx, scratch)
		if err != nil {
			return Result{}, capScratch
		}
		s.codec = bundle.Codec{Limits: bundle.ScopedLimits(), Scratch: scratch}
		var pages pageFiles
		ctx = pages.attach(localrepo.WithPackChecks(ctx), scratch)
		defer pages.close()
	}
	if w != nil {
		if w.checkpoint != "" && w.checkpoint != hash(s.old) {
			return Result{}, ErrConflict
		}
		w.checkpoint = hash(s.old)
		w.hintBefore(s)
		q, err := s.inspectQueue(ctx)
		if err != nil && !(req.Watch > 0 && q.Reason == "draft") {
			return Result{}, err
		}
		if q.State != "ready" || w.expired() {
			r := s.status("idle")
			r.Queue = q
			return r, nil
		}
	}
	if req.Action == "encrypted.status" {
		st := "unbound"
		if s.old != nil {
			st = "bound"
		}
		if s.state.Pending != nil || s.state.Install != nil {
			st = "pending"
		}
		if s.state.Replay != nil {
			st = "replay"
		}
		r := s.status(st)
		if req.Queue {
			r.Queue, _ = s.inspectQueue(ctx)
			if err := ctx.Err(); err != nil {
				return Result{}, err
			}
		}
		return r, nil
	}
	pk, err := hex.DecodeString(os.Getenv("ENGRAM_ED25519_SHA256"))
	if err != nil || len(pk) != 32 {
		return Result{}, capPointPin
	}
	s.helper = [32]byte(pk)
	s.profile, err = labsign.NewNative(ctx, keys.Public.Writer, os.Getenv("ENGRAM_ED25519_HELPER"), [32]byte(pk), 5*time.Second)
	if err != nil {
		return Result{}, capPointStart
	}
	defer func() {
		if s.closeTransport != nil {
			s.closeTransport()
		}
	}()
	// Offline staging has no route to run(), connect() or the remote cache.
	if stage != nil {
		return stage.run(ctx, s)
	}
	var res Result
	if req.Pending {
		res, err = s.pendingArchive(ctx)
	} else {
		res, err = s.run(ctx)
	}
	if err == nil && !req.Pending {
		s.cacheOuter(ctx)
		if w != nil {
			w.checkpoint = hash(s.old)
		}
	}
	if errors.Is(err, outergit.ErrUnverified) && errors.Is(s.verifyErr, ErrCapability) {
		return Result{}, s.verifyErr
	}
	switch {
	case errors.Is(err, bundle.ErrLimit), errors.Is(err, ageprovider.ErrLimit), errors.Is(err, outergit.ErrLimit):
		return Result{}, ErrLimit
	case errors.Is(err, outergit.ErrChanged), errors.Is(err, bundle.ErrHistory), errors.Is(err, bundle.ErrDeclarations):
		return Result{}, ErrConflict
	case errors.Is(err, outergit.ErrScratch):
		return Result{}, capOuterScratch
	case errors.Is(err, outergit.ErrUnavailable):
		return Result{}, capTransport
	case errors.Is(err, bundle.ErrCapability):
		return Result{}, capHistory
	case errors.Is(err, ageprovider.ErrCapability):
		return Result{}, capAge
	}
	return res, err
}
