package evidence

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
)

const (
	version   = "engram-private-evidence/e0-1/engram-encrypted-git/v1-draft.2/ed25519"
	maxPacket = 16 << 10
)

// Host pins the local role, both identities and the exact operation independently
// of Git. Trust must check all referenced private evidence (including inventories,
// mandates and closure proofs) and refuse missing capabilities. Now supplies
// trusted non-regressing Unix seconds. Sign and Verify are private adapter
// operations only. No transport-signature conformance is implied.
type Host interface {
	Trust(ctx context.Context, local Peer, plan Plan) error
	Now(ctx context.Context) (int64, error)
	Sign(ctx context.Context, local Peer, body []byte) ([]byte, error)
	Verify(ctx context.Context, signer Peer, body, signature []byte) error
}

// Store is protected per controller. Every mutation is durable and atomic
// across restarts and concurrent users. Fail closed on loss or uncertainty.
//
// Reserve retains the exact authenticated request and its SHA-256 digest
// under both unique ID and nonce. It returns false,nil only for an identical
// reservation. For one-way evidence this is the final record. Complete
// compares the request, consumes it and records the exact reply in one step.
// Only identical completion is idempotent. Load returns private copies.
// Implementations must copy inputs and must never overwrite a conflict.
type Store interface {
	Reserve(ctx context.Context, id, nonce string, request []byte) (bool, error)
	Load(ctx context.Context, id string) (request, reply []byte, err error)
	Complete(ctx context.Context, id string, request, reply []byte) error
}

type Controller struct {
	Host  Host
	Store Store
}

// A response echoes the entire plan, reversing the roles and, for read-back,
// changing the purpose. RequestDigest covers the signature too.
type frame struct {
	Version string
	Plan
	Nonce         string
	Issued        int64
	RequestDigest string `json:",omitzero"`
	Result        Result `json:",omitzero"`
}

func responsePlan(p Plan) Plan {
	p.Issuer, p.Audience = p.Audience, p.Issuer
	if p.Purpose == Instruction {
		p.Purpose = Receipt
	}
	return p
}

func (c Controller) prepare(ctx context.Context, local Peer, p Plan) (int64, error) {
	if !p.valid() {
		return 0, ErrInvalid
	}
	if c.Host == nil || c.Store == nil || ctx.Err() != nil {
		return 0, ErrUnavailable
	}
	if c.Host.Trust(ctx, local, p) != nil {
		return 0, ErrTrust
	}
	return c.now(ctx)
}

func (c Controller) now(ctx context.Context) (int64, error) {
	now, err := c.Host.Now(ctx)
	if err != nil || now <= 0 || ctx.Err() != nil {
		return 0, ErrUnavailable
	}
	return now, nil
}

// The canonical JSON body has a fixed-width detached signature appended.
// Bounds and an exact round trip exclude duplicate names, absent fields,
// extra fields, alternate spellings and trailing bytes.
func (c Controller) open(ctx context.Context, raw []byte, expected Plan) (frame, error) {
	if len(raw) > maxPacket || len(raw) <= ed25519.SignatureSize {
		return frame{}, ErrInvalid
	}
	split := len(raw) - ed25519.SignatureSize
	body, signature := raw[:split], raw[split:]
	var f frame
	if json.Unmarshal(body, &f) != nil || f.Version != version || f.Plan != expected ||
		!hashes(f.Nonce) || f.Issued <= 0 || f.Issued >= expected.Expires {
		return frame{}, ErrInvalid
	}
	canonical, err := json.Marshal(f)
	if err != nil || !bytes.Equal(body, canonical) {
		return frame{}, ErrInvalid
	}
	if c.Host.Verify(ctx, expected.Issuer, body, signature) != nil {
		return frame{}, ErrTrust
	}
	return f, nil
}

func (c Controller) seal(ctx context.Context, f frame) ([]byte, error) {
	body, err := json.Marshal(f)
	if err != nil || len(body) > maxPacket-ed25519.SignatureSize {
		return nil, ErrInvalid
	}
	sig, err := c.Host.Sign(ctx, f.Issuer, body)
	if err != nil || len(sig) != ed25519.SignatureSize ||
		c.Host.Verify(ctx, f.Issuer, body, sig) != nil {
		return nil, ErrTrust
	}
	return append(body, sig...), nil
}

func (c Controller) request(ctx context.Context, raw []byte, p Plan, now int64) (frame, error) {
	f, err := c.open(ctx, raw, p)
	if err != nil {
		return frame{}, err
	}
	if f.RequestDigest != "" || f.Result != (Result{}) {
		return frame{}, ErrInvalid
	}
	if f.Issued > now || p.Purpose == Closure && p.Closure.ComparedAt > f.Issued {
		return frame{}, ErrTime
	}
	return f, nil
}

func (c Controller) checkReply(ctx context.Context, req frame, request, reply []byte, now int64) error {
	f, err := c.open(ctx, reply, responsePlan(req.Plan))
	if err != nil {
		return err
	}
	if f.Issued < req.Issued || f.Issued > now {
		return ErrTime
	}
	if f.RequestDigest != digest(request) || f.Nonce != req.Nonce ||
		!f.Result.valid(req.Plan, req.Issued, f.Issued) {
		return ErrInvalid
	}
	return nil
}

// Issue records a new signed request before returning it to the private channel.
func (c Controller) Issue(ctx context.Context, p Plan) ([]byte, error) {
	now, err := c.prepare(ctx, p.Issuer, p)
	if err != nil {
		return nil, err
	}
	if now >= p.Expires || p.Purpose == Closure && p.Closure.ComparedAt > now {
		return nil, ErrTime
	}
	var nonce [32]byte
	rand.Read(nonce[:])
	f := frame{Version: version, Plan: p, Nonce: hex.EncodeToString(nonce[:]), Issued: now}
	if !hashes(f.Nonce) {
		return nil, ErrUnavailable
	}
	raw, err := c.seal(ctx, f)
	if err != nil {
		return nil, err
	}
	fresh, err := c.Store.Reserve(ctx, p.ID, f.Nonce, raw)
	if err != nil {
		return nil, ErrUnavailable
	}
	if !fresh {
		return nil, ErrReplay
	}
	return raw, nil
}

// Receive authenticates an independently expected request. Invitations and
// closures are recorded once, with no callback. Otherwise check performs the
// restricted audit, observation or approval at most once after reservation.
// Any uncertain reservation stays blocked. Only completed instructions allow
// redelivery, including after expiry. This path never calls check again.
func (c Controller) Receive(ctx context.Context, expected Plan, raw []byte,
	check func(context.Context, Plan) (Result, error)) ([]byte, error) {
	now, err := c.prepare(ctx, expected.Audience, expected)
	if err != nil {
		return nil, err
	}
	req, err := c.request(ctx, raw, expected, now)
	if err != nil {
		return nil, err
	}

	if req.Purpose == Instruction && (now >= req.Expires || check == nil) {
		return c.redeliver(ctx, req, raw, now)
	}
	if now >= req.Expires {
		return nil, ErrTime
	}
	oneWay := req.Purpose == Invitation || req.Purpose == Closure
	if !oneWay && check == nil {
		return nil, ErrUnavailable
	}
	fresh, err := c.Store.Reserve(ctx, req.ID, req.Nonce, raw)
	if err != nil {
		return nil, ErrUnavailable
	}
	if !fresh {
		if req.Purpose != Instruction {
			return nil, ErrReplay
		}
		return c.redeliver(ctx, req, raw, now)
	}
	if oneWay {
		return nil, nil
	}
	start, err := c.now(ctx)
	if err != nil {
		return nil, err
	}
	if start < now || start >= req.Expires {
		return nil, ErrTime
	}
	result, err := check(ctx, expected)
	if err != nil {
		return nil, ErrUnresolved
	}
	end, err := c.now(ctx)
	if err != nil {
		return nil, err
	}
	if end < start || end >= req.Expires {
		return nil, ErrTime
	}
	if !result.valid(expected, req.Issued, end) {
		return nil, ErrInvalid
	}
	response := frame{Version: version, Plan: responsePlan(expected), Nonce: req.Nonce,
		Issued: end, RequestDigest: digest(raw), Result: result}
	reply, err := c.seal(ctx, response)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil || c.Store.Complete(ctx, req.ID, raw, reply) != nil {
		return nil, ErrUnresolved
	}
	return reply, nil
}

func (c Controller) redeliver(ctx context.Context, req frame, raw []byte, now int64) ([]byte, error) {
	request, reply, err := c.Store.Load(ctx, req.ID)
	if err != nil || len(reply) == 0 || !bytes.Equal(request, raw) {
		return nil, ErrUnresolved
	}
	if err := c.checkReply(ctx, req, request, reply, now); err != nil {
		return nil, err
	}
	return reply, nil
}

// Record persists an authenticated response against the original request once.
// Success means recorded evidence only. Historical verification receipts are
// admissible after expiration and never restore any live authority.
func (c Controller) Record(ctx context.Context, expected Plan, reply []byte) error {
	now, err := c.prepare(ctx, expected.Issuer, expected)
	if err != nil {
		return err
	}
	if expected.Purpose != Instruction && expected.Purpose != Comparison && expected.Purpose != Order {
		return ErrInvalid
	}
	if expected.Purpose != Instruction && now >= expected.Expires {
		return ErrTime
	}
	request, _, err := c.Store.Load(ctx, expected.ID)
	if err != nil {
		return ErrUnresolved
	}
	req, err := c.request(ctx, request, expected, now)
	if err != nil {
		return err
	}
	if err := c.checkReply(ctx, req, request, reply, now); err != nil {
		return err
	}
	if ctx.Err() != nil || c.Store.Complete(ctx, expected.ID, request, reply) != nil {
		return ErrUnresolved
	}
	return nil
}
