//go:build darwin && arm64 && !ios

// Package bindinggate checks one explicitly enrolled, encrypted installation
// in the local draft.2 laboratory. It has no transport or plaintext fallback.
//
// Hold the host operation lock across enrollment, every preflight and the
// operation it protects. Preflight is mandatory before the first observation,
// each retry and again immediately before dispatch. Success applies only to
// this check. Keep journal, guard, policy and verified history checks in force.
// Offline reads, explicit local exports and local acceptance do not enter
// this gate. A failed post-commit check leaves the accepted work intact.
//
// Enroll after E4 verification, under uninterrupted host custody. Reuse
// requires an existing binding, including during declarative setup. Build
// Pin from the actual invocation and independent host inventory. Never route
// a different checkout or destination using a successful check. The host
// must exclude same-account races and keep the external store and anchor
// outside both repositories. Use a single slot per installation, separate
// from E6. Retain tombstones. This synthetic model stops at 128 grants.
//
// A trusted launcher must select this gate independently of repository
// contents, refuse legacy clients and deny ordinary transport even on errors.
// Direct Git and a stripped copy outside that boundary cannot be distinguished
// or controlled here. Restrict credentials and egress on the host. A coherent
// rollback of the host and its external anchor requires independent recovery.
package bindinggate

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ontopix/engram/internal/encrypted/datajournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

// Error excludes checkout names, endpoints, private IDs and host diagnostics.
type Error string

func (e Error) Error() string { return "encrypted binding: " + string(e) }

const (
	ErrDenied     Error = "permission denied"
	ErrState      Error = "protected state unavailable"
	ErrBinding    Error = "unexpected installation or destination"
	ErrTime       Error = "expired authority or unreliable clock"
	ErrCapability Error = "required capability unavailable"
)

// Pin is independently authenticated for every open. Host identifies the
// execution environment. Target.Checkout comes from checkout.DestinationID.
// Identity is the original localbare reservation in the E4 experiment.
// Host is a nonzero 64-digit lowercase hex ID. Path is canonical and
// absolute. The lab accepts owner-only checkouts with loose objects and
// refs, an unchanged local config, and no linked worktrees.
type Pin struct {
	Profile, Host, Alias, Path string
	Target                     datajournal.Pin
	Identity                   localbare.Identity
}

// Route is the exact controller resolution before any outer access. Supply
// the two unmodified E4 reservation paths, with no redirects or rewrites.
type Route struct {
	Binding        evidence.Binding
	Identity       localbare.Identity
	Fetch, Publish string
}

type Mode string
type Action string
type Step string

const (
	Manual    Mode = "manual"
	Automatic Mode = "automatic"
	Guarded   Mode = "guarded"

	Reuse       Action = "setup-reuse"
	Refresh     Action = "refresh"
	Integrate   Action = "integrate"
	Publish     Action = "publish"
	Synchronize Action = "synchronize"

	Enrollment Step = "enroll"
	Issuance   Step = "issue"
	Revocation Step = "revoke"
	Use        Step = "use"
)

// Request is private. ID identifies one encrypted permission, independent
// of any plaintext grant. Decision is required only for a guarded operation.
// Expires is exclusive, in trusted Unix seconds. Tip is the exact local tip.
// Only automatic synchronization may follow a newly accepted tip, subject
// to fresh approval by the host. Check branch continuity as part of that
// approval. Use 64 lowercase hex digits for ID and 32 for Decision.
// A request never authorizes itself.
type Request struct {
	ID       string
	Mode     Mode
	Action   Action
	Decision string
	Expires  int64
	Tip      string
}

// Check distinguishes the four authorities. Enrollment sets only Tip.
// Revocation sets only ID and remains possible after checkout or provider loss.
type Check struct {
	Pin     Pin
	Step    Step
	Request Request
}

// Host callbacks run locally under the caller's lock. Authorize must
// independently approve this exact step, installation, scope and tip using
// current protected state. Require a completed, audited installation for
// enrollment. Check live permission, holds (including descendants), decision,
// accepted range, attempts and policy for use. Keep the association with
// the full E6 authority and any E7 reservation outside this gate. The host
// enforces one-shot consumption and retry bounds. Deny missing inventories,
// suspected restore, uncertain attempts and unsupported clients. Resolve
// returns ALL matches from trusted storage. Never consult either repository.
type Host interface {
	Authorize(context.Context, Check) error
	Resolve(ctx context.Context, alias string) ([]Route, error)
	Now(context.Context) (int64, error)
}

// Gate uses the E6 storage contract with a distinct directory and external
// slot solely for this installation. Only a provisioned virgin slot may
// report absence. Provider must freshly verify required pinned capabilities
// including age, without contacting a destination. All callbacks must honor
// cancellation and keep the selected inputs stable until handoff.
type Gate struct {
	Pin      Pin
	Store    datajournal.Store
	Anchor   datajournal.Anchor
	Host     Host
	Provider func(context.Context, Pin) error
	observe  func(int64) error
}

func (Pin) Format(f fmt.State, _ rune)       { fmt.Fprint(f, "[private pin]") }
func (Route) Format(f fmt.State, _ rune)     { fmt.Fprint(f, "[private route]") }
func (Request) Format(f fmt.State, _ rune)   { fmt.Fprint(f, "[private permission]") }
func (Check) Format(f fmt.State, _ rune)     { fmt.Fprint(f, "[private check]") }
func (Gate) Format(f fmt.State, _ rune)      { fmt.Fprint(f, "[private gate]") }
func (Pin) MarshalJSON() ([]byte, error)     { return nil, ErrDenied }
func (Route) MarshalJSON() ([]byte, error)   { return nil, ErrDenied }
func (Request) MarshalJSON() ([]byte, error) { return nil, ErrDenied }
func (Check) MarshalJSON() ([]byte, error)   { return nil, ErrDenied }
func (Gate) MarshalJSON() ([]byte, error)    { return nil, ErrDenied }

// Bind records physical identity once, without granting any permissions.
func (g Gate) Bind(ctx context.Context, tip string) error {
	return g.run(ctx, Enrollment, Request{Tip: tip})
}

// Grant requires a separate explicit authorization. IDs are never recycled.
func (g Gate) Grant(ctx context.Context, r Request) error {
	return g.run(ctx, Issuance, r)
}

// Revoke retires the grant in protected storage. Treat any error as a
// block on use until the protected state has been reconciled.
func (g Gate) Revoke(ctx context.Context, id string) error {
	return g.run(ctx, Revocation, Request{ID: id})
}

// Preflight returns no reusable capability. Every error stops the operation.
func (g Gate) Preflight(ctx context.Context, r Request) error {
	return g.run(ctx, Use, r)
}

// PreflightObserved also feeds trusted samples into the caller's protected
// timeline. This synchronous callback conveys no permission. A refused
// sample denies the operation even if the gate's own floor was lower.
func (g Gate) PreflightObserved(ctx context.Context, r Request, observe func(int64) error) error {
	if observe == nil {
		return ErrCapability
	}
	g.observe = observe
	return g.Preflight(ctx, r)
}

var aliasName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}$`)
var refPart = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]*$`)

func ref(s string) bool {
	short, ok := strings.CutPrefix(s, "refs/heads/")
	if !ok || len(s) > wire.MaxRefBytes || short == "HEAD" || strings.HasPrefix(short, "-") ||
		strings.HasPrefix(short, "engram-pull/") {
		return false
	}
	for part := range strings.SplitSeq(short, "/") {
		if len(part) > 240 || !refPart.MatchString(part) || strings.Contains(part, "..") ||
			strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func id(s string, n int) bool {
	return n > 0 && len(s) == n && strings.Trim(s, "0") != "" && strings.Trim(s, "0123456789abcdef") == ""
}

func (p Pin) valid() bool {
	t := p.Target
	return p.Profile == wire.Profile && id(p.Host, 64) && aliasName.MatchString(p.Alias) &&
		len(p.Path) <= 1024 && utf8.ValidString(p.Path) && filepath.IsAbs(p.Path) &&
		filepath.Clean(p.Path) == p.Path && !strings.ContainsAny(p.Path, "\x00\r\n") &&
		p.Identity != (localbare.Identity{}) && id(t.Channel, 32) && id(t.Root, 64) &&
		id(t.Checkout, 64) && id(t.Destination, 64) && ref(t.Ref) && ref(t.Branch) &&
		gitraw.ObjectFormat(t.Inner).RawWidth() != 0 && gitraw.ObjectFormat(t.Outer).RawWidth() != 0
}

func (p Pin) matches(routes []Route) bool {
	if len(routes) != 1 {
		return false
	}
	r := routes[0]
	return r.Binding == p.Target.Binding && r.Identity == p.Identity && r.Fetch == r.Publish &&
		len(r.Fetch) <= 1024 && utf8.ValidString(r.Fetch) && !strings.ContainsAny(r.Fetch, "\x00\r\n") &&
		filepath.Clean(r.Fetch) == r.Fetch && filepath.Dir(r.Fetch) == "/private/tmp" &&
		fmt.Sprintf("%x", sha256.Sum256([]byte(r.Fetch))) == p.Target.Destination
}

func (r Request) valid(p Pin) bool {
	if !id(r.ID, 64) || r.Expires <= 0 || !id(r.Tip, gitraw.ObjectFormat(p.Target.Inner).HexWidth()) {
		return false
	}
	switch r.Mode {
	case Manual:
		return r.Decision == "" && (r.Action == Reuse || r.Action == Refresh || r.Action == Integrate || r.Action == Publish || r.Action == Synchronize)
	case Automatic:
		return r.Decision == "" && r.Action == Synchronize
	case Guarded:
		return id(r.Decision, 32) && (r.Action == Publish || r.Action == Synchronize)
	}
	return false
}

func missing(v any) bool {
	value := reflect.ValueOf(v)
	switch value.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Pointer, reflect.Func, reflect.Map, reflect.Slice, reflect.Chan:
		return value.IsNil()
	}
	return false
}

func (g Gate) resolve(ctx context.Context) error {
	routes, err := g.Host.Resolve(ctx, g.Pin.Alias)
	if err != nil || !g.Pin.matches(routes) {
		return ErrBinding
	}
	return nil
}

func (g Gate) run(ctx context.Context, step Step, r Request) error {
	if ctx == nil || missing(g.Host) || missing(g.Anchor) || missing(g.Store) || (step != Revocation && g.Provider == nil) {
		return ErrCapability
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if !g.Pin.valid() {
		return ErrBinding
	}
	s, err := g.open(ctx, step == Enrollment)
	if err != nil {
		return err
	}
	if err = s.allowed(step, r); err != nil {
		return err
	}
	c := Check{g.Pin, step, r}
	if step == Revocation {
		if g.Host.Authorize(ctx, c) != nil {
			return ErrDenied
		}
		s.lookup(r.ID).Status = revoked
		return s.commit(ctx, g)
	}
	if err = s.clock(ctx, g, r.Expires); err != nil {
		return err
	}
	physical, err := inspect(ctx, g.Pin, r.Tip)
	if err != nil || step != Enrollment && physical.installation != s.Physical {
		return ErrBinding
	}
	if step == Use {
		grant := s.lookup(r.ID)
		if grant.Request.Tip == r.Tip && grant.Branch != physical.branch {
			return ErrBinding
		}
	}
	if err = g.resolve(ctx); err != nil {
		return err
	}
	if g.Provider(ctx, g.Pin) != nil {
		return ErrCapability
	}
	if g.Host.Authorize(ctx, c) != nil {
		return ErrDenied
	}
	// Recheck after potentially blocking provider and authorization calls.
	if err = g.resolve(ctx); err != nil {
		return err
	}
	again, err := inspect(ctx, g.Pin, r.Tip)
	if err != nil || again != physical {
		return ErrBinding
	}
	if step == Use {
		return s.final(ctx, g, r.Expires)
	}
	if err = s.clock(ctx, g, r.Expires); err != nil {
		return err
	}
	switch step {
	case Enrollment:
		s.Physical = physical.installation
	case Issuance:
		s.Permissions = append(s.Permissions, permission{storedRequest(r), physical.branch, active})
	default:
		return ErrDenied
	}
	return s.commit(ctx, g)
}
