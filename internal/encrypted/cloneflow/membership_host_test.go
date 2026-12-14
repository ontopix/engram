//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/adminjournal"
	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/policychange"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// One synchronous controller owns the disposable binding. Images live in a
// separate private directory. Only the E4 witness selects a committed image.
type membershipImages string

func (dir membershipImages) Get(ctx context.Context, seal clonejournal.Seal) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return os.ReadFile(filepath.Join(string(dir), hex.EncodeToString(seal.Digest[:])))
}

func (dir membershipImages) Put(ctx context.Context, seal clonejournal.Seal, raw []byte) error {
	if ctx.Err() != nil || seal.Generation == 0 || sha256.Sum256(raw) != seal.Digest {
		return ErrTrust
	}
	path := filepath.Join(string(dir), hex.EncodeToString(seal.Digest[:]))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		prior, e := dir.Get(ctx, seal)
		if e != nil || !bytes.Equal(prior, raw) {
			return ErrTrust
		}
		return nil
	}
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return ErrTrust
	}
	parent, err := os.Open(string(dir))
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}

// Hash only explicit, private decision fields. Several lab types deliberately
// redact formatted output, so a formatted representation is not a commitment.
func membershipDigest(purpose string, fields ...any) string {
	raw, err := json.Marshal([]any{"engram-e5-membership", purpose, fields})
	if err != nil {
		panic("invalid membership evidence")
	}
	defer clear(raw)
	return hash(raw)
}

// The expected state and decision come from the serialized host, independently
// of the journal's callback arguments. Only trusted time may advance here.
func membershipVerify[T any](r *Reader, prior adminjournal.State, head evidence.Checkpoint, want T) adminjournal.Verify[T] {
	return func(ctx context.Context, before adminjournal.State, got T) error {
		expected := prior
		expected.TimeFloor = before.TimeFloor
		if before.TimeFloor < prior.TimeFloor || !reflect.DeepEqual(before, expected) || !reflect.DeepEqual(got, want) {
			return ErrTrust
		}
		return r.CheckHead(ctx, head)
	}
}

type membershipClient struct {
	reader *Reader
	log    clonejournal.Journal
	key    Material
}

func membershipInvite(t *testing.T, cfg Config, key Material, head evidence.Checkpoint, receipt string, until int64) membershipClient {
	t.Helper()
	ctx := t.Context()
	cfg.Scratch = private(t)
	r, err := Open(ctx, cfg)
	must(t, err)
	order := cloneOrder{receipt: receipt, destination: filepath.Join(private(t), "clone"), branch: "refs/heads/local",
		operation: nonce(), minimum: head, grant: key.Grant, expires: until}
	id, err := checkout.DestinationID(order.destination)
	must(t, err)
	packet := issue(t, r.profile, evidence.Plan{
		Purpose: evidence.Invitation, Operation: order.operation, Subject: head, Grant: key.Grant,
		Scope: invitationScope(receipt, id, order.branch), Expires: until,
	}, "administrator", "member")
	j := journal(t, clonejournal.Pin{Binding: cfg.Binding, Checkout: id, Branch: order.branch,
		Approval: hash(packet.raw), Minimum: head, Grant: key.Grant})
	s, err := j.Create(ctx, order.authenticate(r, packet))
	must(t, err)
	if s.Observed.At != 0 || !s.RefreshRequired || s.Pending.At != 0 {
		t.Fatal("invitation bypassed acquisition")
	}
	return membershipClient{r, j, key}
}

func membershipHold(cp evidence.Checkpoint) wire.Restriction {
	kind := wire.Policy
	if cp.Target != "" {
		kind = wire.Authorize
	}
	return wire.Restriction{Kind: kind, OID: cp.Commit, ID: cp.Record, PolicyID: cp.Policy, Sequence: cp.Sequence,
		Revision: cp.Revision, Epoch: cp.Epoch, Target: cp.Target, Deadline: cp.Deadline}
}

// Each read starts from this client's own protected state. Even a repeated
// pending comparison requires a new scan and a new durable pending audit.
func (c membershipClient) membershipRead(ctx context.Context, head evidence.Checkpoint) (clonejournal.State, Result, error) {
	before, err := c.log.Read(ctx)
	if err != nil {
		return clonejournal.State{}, Result{}, err
	}
	after, got, err := c.reader.Receive(ctx, c.log, before.Generation, c.key, nil)
	if head.Target != "" {
		if !errors.Is(err, clonejournal.ErrPending) || got != (Result{}) {
			return clonejournal.State{}, Result{}, ErrAudit
		}
		s, err := c.log.Read(ctx)
		if err != nil || s.Generation <= before.Generation || s.Observed != before.Observed || !s.RefreshRequired ||
			s.Pending.Head != head || s.Pending.Digest == "" || s.Pending.At != s.TimeFloor || s.Pending.PolicyExpires <= s.TimeFloor ||
			len(s.Holds) != 1 || s.Holds[0] != membershipHold(head) {
			return clonejournal.State{}, Result{}, ErrAudit
		}
		return s, Result{}, nil
	}
	s, readErr := c.log.Read(ctx)
	if err != nil || readErr != nil || !reflect.DeepEqual(s, after) || s.Generation <= before.Generation ||
		s.RefreshRequired || len(s.Holds) != 0 || s.Pending != (clonejournal.PendingAudit{}) ||
		s.Observed.Head != head || s.Observed.At != s.TimeFloor || got.Checkpoint != head || got.Data == nil ||
		got.Digest == "" || got.Digest != s.Observed.Digest || got.Expires != s.Observed.PolicyExpires || got.Expires <= s.TimeFloor {
		return clonejournal.State{}, Result{}, ErrAudit
	}
	return s, got, nil
}

func (c membershipClient) membershipCompare(ctx context.Context, t *testing.T, m policychange.Mandate, head evidence.Checkpoint, audit string) (adminjournal.Comparison, error) {
	t.Helper()
	msg := issue(t, c.reader.profile, evidence.Plan{Purpose: evidence.Comparison, Operation: m.Attempt,
		Scope: m.Scope, Subject: head, Expires: m.Expires}, "operator", "observer")
	var at int64
	digest, err := msg.exchange(ctx, func(ctx context.Context, p evidence.Plan) (evidence.Result, error) {
		before, err := c.log.Read(ctx)
		if err != nil || p != msg.plan || p.Subject != head || p.Scope != m.Scope || p.Operation != m.Attempt {
			return evidence.Result{}, ErrTrust
		}
		floor := before.Observed.Head
		if floor.Sequence == 0 {
			floor = c.log.Pin.Minimum
		}
		if before.Pending.At != 0 {
			floor = before.Pending.Head
		}
		s, _, err := c.membershipRead(ctx, head)
		if err != nil {
			return evidence.Result{}, err
		}
		actual, checked := s.Observed.Head, s.Observed.Digest
		at = s.Observed.At
		if head.Target != "" {
			actual, checked, at = s.Pending.Head, s.Pending.Digest, s.Pending.At
		}
		if checked != audit || actual != head {
			return evidence.Result{}, ErrAudit
		}
		outcome := "extension"
		if floor == actual {
			outcome = "equal"
		}
		return evidence.Result{Outcome: outcome, Actual: actual, Floor: floor, Observed: at}, nil
	})
	if err != nil {
		return adminjournal.Comparison{}, err
	}
	return adminjournal.Comparison{Attempt: m.Attempt, Digest: digest, Head: head, Observed: at, Expires: m.Expires}, nil
}
