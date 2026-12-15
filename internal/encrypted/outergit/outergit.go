// Package outergit is the experimental Git framing layer for synthetic
// engram-encrypted-git/v1-draft.2 histories. It has no endpoint resolver,
// network implementation, inner repository, keys or durable authority.
package outergit

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ontopix/engram/internal/gitraw"
)

// Failure values are safe for diagnostics. Never forward a subprocess,
// adapter, verifier or controller error across this boundary.
type Failure string

func (e Failure) Error() string { return string(e) }

const (
	ErrInvalid     Failure = "invalid outer Git framing"
	ErrLimit       Failure = "outer Git capacity exceeded"
	ErrUnavailable Failure = "outer Git capability unavailable"
	// ErrMoved is a stable, different advertised tip before transfer.
	ErrMoved       Failure = "outer reference advanced during operation"
	ErrChanged     Failure = "outer destination or ancestry changed"
	ErrUnverified  Failure = "outer verification failed"
	ErrRestriction Failure = "outer restriction verification or persistence failed"
	ErrBlocked     Failure = "outer dispatch blocked"
	ErrUncertain   Failure = "outer publication unconfirmed"
)

// Binding contains an opaque controller-pinned destination identity, never
// a URL, a local path or credentials.
type Binding struct {
	Destination [32]byte
	Ref         string
	Format      gitraw.ObjectFormat
}

// Advertisement is the complete, bounded direct-ref listing (OID TAB ref LF)
// from the actual destination. VerifiedEmpty requires positive evidence of an
// empty repository, including no hidden refs or objects. Silence cannot prove it.
type Advertisement struct {
	Binding
	Refs          string
	VerifiedEmpty bool
}

// Update identifies one conditional operation. Only explicit creation has
// an empty Expected. Intermediate is populated only for the P1/D1 pair.
type Update struct {
	Binding
	Kind         Kind
	Expected     string
	Intermediate string
	Tip          string
}

// LocalResult reports only what the adapter witnessed on this host. Closed
// means all local senders have stopped and their handles are closed. It says
// nothing about the service's outstanding work, delivery or acceptance.
// CASAttempted means the adapter issued the single conditional ref operation.
type LocalResult struct {
	Closed       bool
	CASAttempted bool
}

// Evidence is for the protected controller journal. An empty value is not
// evidence of non-dispatch. Only a returned BeforeHandoff proves this call
// never handed the pack to the adapter. A possible transfer is irreversible
// as an exposure signal, even on a negative response or after local closure.
type Evidence struct {
	Update
	Dispatch      Dispatch
	Local         LocalResult
	ExactReadback bool
}

type Dispatch uint8

const (
	BeforeHandoff Dispatch = iota + 1
	TransferPossible
)

// PairAttempted is local evidence of one attempted P1/D1 update. Merely
// observing both records on a line cannot establish atomic publication.
func (e Evidence) PairAttempted() bool {
	return e.Dispatch == TransferPossible && e.Kind == Policy && e.Intermediate != "" && e.Local.CASAttempted
}

// Transport must authenticate and recheck the exact binding on every call,
// reject rewrites and redirects, bound transfer and decoding, and honor ctx.
// Objects streams just the requested ref's complete raw closure at tip, in
// Git cat-file --batch framing, one frame per OID. Cancellation must interrupt
// reads, and concurrent Close must unblock Read. CompareAndSwap must
// atomically match Expected (absence for creation)
// and update only Ref to Tip, consuming the supplied pack synchronously.
// This excludes competing children only on a view that respects the CAS.
// Unsupported guarantees must fail closed. No method receives a Git directory.
type Transport interface {
	Advertise(context.Context, Binding) (Advertisement, error)
	Objects(context.Context, Binding, string) (io.ReadCloser, error)
	CompareAndSwap(context.Context, Update, io.Reader) (LocalResult, error)
}

// Client requires the wire verifier to validate the entire ordered line,
// including signed context, linkage, payload hashes, targets and transitions.
// Entries are borrowed read-only for the call. A verifier must not commit
// host state or release any material as a side effect of verification.
type Client struct {
	Binding
	Transport Transport
	Verify    func(context.Context, Binding, []Entry) error
}

// Prepare is the mandatory last controller gate. Recheck authority, binding,
// local state and deadlines and durably record the exact intent. For policy,
// require independently pinned authorization and persist possible exposure
// BEFORE returning success. Never clear those markers on a transport error.
type Prepare func(context.Context, Update) error

// BeginReceive starts a fresh controller verifier for one received line.
// The bound ref was stabilized and the exact retained Git ID is on its
// single-parent path. The controller must also check its protected binding
// and the signed record links through that floor before recording any hold.
type BeginReceive func(ctx context.Context, binding Binding, floor string) (Step, error)

// Step receives each framed entry once, from root toward tip, including the
// floor. It must check wire semantics and administrator signatures itself,
// persist only authenticated restrictions synchronously, and stop on error.
// Unverified intervening data permits a hold only. No step may advance a
// checkpoint, grant permission or report a successful observation.
type Step func(context.Context, Entry) error

// Receive is the controller's restrictive observation path (§5). Earlier
// holds survive all later failures, including final verification or a moving
// tip. Local construction, publication and its exact read-back never use this
// channel. A proposed child cannot stand in for the retained floor.
func (c Client) Receive(ctx context.Context, floor string, begin BeginReceive) (string, error) {
	if begin == nil {
		return "", ErrInvalid
	}
	return c.observe(ctx, floor, begin)
}

// Observe is the side-effect-free lab observation. Controllers that must
// retain restrictive evidence use Receive with the real retained floor.
func (c Client) Observe(ctx context.Context, floor string) (string, error) {
	return c.observe(ctx, floor, nil)
}

func (c Client) observe(ctx context.Context, floor string, begin BeginReceive) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	if !c.valid() || !validID(c.Format, floor) {
		return "", ErrInvalid
	}
	base, err := c.read(ctx, floor, false, begin)
	if err != nil {
		return "", err
	}
	return base.line[len(base.line)-1].ID, nil
}

// Create explicitly proposes A1 or scoped genesis against verified absence.
func (c Client) Create(ctx context.Context, a Envelope, prepare Prepare) (Evidence, error) {
	if a.Kind != Authorize && !IsScoped(a) {
		return Evidence{Dispatch: BeforeHandoff}, ErrInvalid
	}
	return c.publish(ctx, "", prepare, []Envelope{a}, nil)
}

// Advance proposes one direct child or, only after A1, the P1/D1 pair.
// A nil error means exact verified read-back, not a durable host receipt.
// ErrUncertain means the adapter was entered: reconcile, never auto-retry.
// A controller must retain its intent even if this process never returns.
func (c Client) Advance(ctx context.Context, expected string, prepare Prepare, next ...Envelope) (Evidence, error) {
	if !validID(c.Format, expected) {
		return Evidence{Dispatch: BeforeHandoff}, ErrInvalid
	}
	return c.publish(ctx, expected, prepare, next, nil)
}

// The synthetic experiment deliberately admits a smaller in-memory history
// than the protocol maximum. No truncation, partial traversal or fallback.
const operationTimeout = 2 * time.Minute

func (c Client) publish(ctx context.Context, expected string, prepare Prepare, next []Envelope, scoped *scopedUpdate) (Evidence, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	evidence := Evidence{Dispatch: BeforeHandoff}
	if !c.valid() || prepare == nil || len(next) < 1 || len(next) > 2 {
		return evidence, ErrInvalid
	}
	for _, e := range next {
		if _, err := e.size(); err != nil {
			return evidence, err
		}
	}
	var base history
	if expected == "" {
		if err := c.compare(ctx, ""); err != nil {
			return evidence, err
		}
	} else if scoped != nil {
		base = scoped.base.history
	} else {
		var err error
		base, err = c.read(ctx, expected, true, nil)
		if err != nil {
			return evidence, err
		}
	}
	if len(base.line) == 1 && !IsScoped(base.line[0].Envelope) {
		if len(next) != 2 || next[0].Kind != Policy || next[1].Kind != Data {
			return evidence, ErrInvalid
		}
	} else if len(next) != 1 {
		return evidence, ErrInvalid
	}

	u := Update{Binding: c.Binding, Kind: next[0].Kind, Expected: expected}
	// Only the new objects ever enter this fresh repository. In particular
	// an authorization has no path to a policy staging area or its objects.
	pack, err := c.stage(ctx, base, next, &u)
	if err != nil {
		return evidence, err
	}
	evidence.Update = u
	// On supported transports the final comparison and the update share
	// a single receive session. An already obsolete parent cannot leave
	// behind a flight or expose pack bytes. Creation still needs the two
	// independent absence checks.
	called := false
	release := func(call context.Context) (io.Reader, error) {
		if called || ctx.Err() != nil || call.Err() != nil {
			return nil, ErrBlocked
		}
		called = true
		if err := prepare(call, u); err != nil || ctx.Err() != nil || call.Err() != nil {
			return nil, ErrBlocked
		}
		evidence.Dispatch = TransferPossible
		return pack, nil
	}
	if t, ok := c.Transport.(readyScopedWriter); ok && scoped != nil && scoped.base != nil {
		evidence.Local, err = t.CompareScopedReady(ctx, u, scoped.base, release)
		if evidence.Dispatch == BeforeHandoff {
			switch {
			case called:
				return evidence, failure(ctx, ErrBlocked)
			case errors.Is(err, ErrMoved) && evidence.Local.Closed && !evidence.Local.CASAttempted:
				return evidence, failure(ctx, errors.Join(ErrChanged, ErrMoved))
			case errors.Is(err, ErrChanged):
				return evidence, failure(ctx, ErrChanged)
			default:
				return evidence, failure(ctx, ErrUnavailable)
			}
		}
	} else {
		if err := c.compare(ctx, expected); err != nil {
			return evidence, err
		}
		input, errPrep := release(ctx)
		if errPrep != nil {
			return evidence, failure(ctx, ErrBlocked)
		}
		if t, ok := c.Transport.(scopedWriter); ok && scoped != nil && scoped.base != nil {
			evidence.Local, err = t.CompareScoped(ctx, u, input, scoped.base)
		} else {
			evidence.Local, err = c.Transport.CompareAndSwap(ctx, u, input)
		}
	}
	if err != nil || ctx.Err() != nil || !evidence.Local.Closed || !evidence.Local.CASAttempted {
		return evidence, failureAfterDispatch(ctx)
	}
	if scoped != nil {
		scoped.next, err = c.ObserveScoped(ctx, u.Tip, scoped.base)
		if err != nil || scoped.next.Tip() != u.Tip || !sameEnvelope(scoped.next.line[len(scoped.next.line)-1].Envelope, next[0]) {
			return evidence, failureAfterDispatch(ctx)
		}
	} else if _, err := c.read(ctx, u.Tip, true, nil); err != nil {
		return evidence, failureAfterDispatch(ctx)
	}
	evidence.ExactReadback = true
	return evidence, nil
}

func failure(ctx context.Context, fallback error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fallback
}

func failureAfterDispatch(ctx context.Context) error {
	return errors.Join(ErrUncertain, ctx.Err())
}

func (c Client) valid() bool {
	ref := c.Ref
	if c.Transport == nil || c.Verify == nil || c.Destination == [32]byte{} || c.Format.RawWidth() == 0 ||
		!strings.HasPrefix(ref, "refs/heads/") || len(ref) > 1024 || !utf8.ValidString(ref) ||
		strings.HasSuffix(ref, ".") || strings.Contains(ref, "..") || strings.Contains(ref, "@{") ||
		strings.ContainsAny(ref, "~^:?*[\\") {
		return false
	}
	for _, ch := range ref {
		if ch <= ' ' || ch == 127 {
			return false
		}
	}
	for part := range strings.SplitSeq(ref, "/") {
		if part == "" || part[0] == '.' || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func validID(format gitraw.ObjectFormat, id string) bool {
	_, err := gitraw.ParseOID(format, id)
	return err == nil && strings.Trim(id, "0") != ""
}

func (c Client) advertise(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	a, err := c.Transport.Advertise(ctx, c.Binding)
	if err != nil || ctx.Err() != nil {
		return "", failure(ctx, ErrUnavailable)
	}
	if a.Binding != c.Binding {
		return "", ErrChanged
	}
	if a.VerifiedEmpty && a.Refs == "" {
		return "", nil
	}
	w := c.Format.HexWidth()
	if a.VerifiedEmpty || len(a.Refs) != w+len(c.Ref)+2 || a.Refs[w:] != "\t"+c.Ref+"\n" ||
		!validID(c.Format, a.Refs[:w]) {
		return "", ErrChanged
	}
	return a.Refs[:w], nil
}

func (c Client) compare(ctx context.Context, want string) error {
	tip, err := c.advertise(ctx)
	if err != nil {
		return err
	}
	if tip != want {
		if tip != "" && want != "" {
			return errors.Join(ErrChanged, ErrMoved)
		}
		return ErrChanged
	}
	return nil
}

type history struct {
	line    []Entry
	objects objectSet
}

func (c Client) read(ctx context.Context, floor string, exact bool, begin BeginReceive) (history, error) {
	tip, err := c.advertise(ctx)
	if err != nil {
		return history{}, err
	}
	if tip == "" || (exact && tip != floor) {
		return history{}, ErrChanged
	}
	stream, err := c.Transport.Objects(ctx, c.Binding, tip)
	if err != nil || stream == nil {
		return history{}, failure(ctx, ErrUnavailable)
	}
	closeStream := sync.OnceValue(stream.Close)
	stop := context.AfterFunc(ctx, func() { _ = closeStream() })
	objects, batchErr := readFrames(ctx, c.Format, stream)
	stop()
	closeErr := closeStream()
	if batchErr != nil && (begin == nil || objects == nil) {
		return history{}, batchErr
	}
	if closeErr != nil {
		return history{}, failure(ctx, ErrUnavailable)
	}
	path, err := objects.ancestry(ctx, c.Format, tip, "")
	if err != nil {
		return history{}, err
	}
	included := false
	for _, e := range path {
		included = included || e.ID == floor
	}
	if !included {
		return history{}, ErrChanged
	}
	var step Step
	if begin != nil {
		if err := c.compare(ctx, tip); err != nil {
			return history{}, err
		}
		step, err = begin(ctx, c.Binding, floor)
		if err != nil || step == nil {
			return history{}, failure(ctx, ErrRestriction)
		}
	}
	line, err := objects.entries(ctx, path, step)
	if err != nil {
		return history{}, err
	}
	if batchErr != nil {
		return history{}, batchErr
	}
	if err := c.verify(ctx, line); err != nil {
		return history{}, err
	}
	if err := c.compare(ctx, tip); err != nil {
		return history{}, err
	}
	return history{line, objects}, nil
}

func (c Client) verify(ctx context.Context, line []Entry) error {
	if err := checkLine(line); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.Verify(ctx, c.Binding, line); err != nil {
		return failure(ctx, ErrUnverified)
	}
	return ctx.Err()
}
