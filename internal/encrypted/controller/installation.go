//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"context"
	"fmt"
	"unicode/utf8"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/checkout/host"
)

// The sealed checkpoint owns the original request and the physical evidence
// for the next step. Recovery never takes writer details from a new request.
type installation struct {
	Name, Email  string
	Range        string
	Step         string
	Before       checkout.Enrollment
	WriterConfig [32]byte
}

const (
	verifyReader    = "verify-reader"
	prepareWriter   = "prepare-writer"
	markCheckout    = "mark-checkout"
	confirmCheckout = "confirm-checkout"
)

func installRange(v *bundle.Verified) string {
	r := v.Range()
	return hash([]byte(fmt.Sprintf("%q %q %q %q %d %q", v.OperationID(), r.Format(),
		r.Base.String(), r.Tip.String(), r.Length, r.Digest)))
}

func (s *session) install(ctx context.Context, v *bundle.Verified) (Result, error) {
	if err := s.placeCheckout(ctx, v); err != nil {
		return Result{}, err
	}
	return s.finishInstall(ctx, v)
}

// Only the original request can publish a stage. After intent is durable,
// a missing or ambiguous destination always requires reconciliation.
func (s *session) placeCheckout(ctx context.Context, v *bundle.Verified) error {
	if v == nil || s.state.Install != nil || (s.req.Name == "") != (s.req.Email == "") ||
		!utf8.ValidString(s.req.Name) || !utf8.ValidString(s.req.Email) {
		return ErrConflict
	}
	st := &s.state
	st.Root = s.req.To
	st.Branch = "refs/heads/main"
	prepared, err := checkout.StageScoped(ctx, v, v.Range(), st.Root, st.Branch)
	if err != nil {
		return ErrConflict
	}
	st.Install = &installation{
		Name: s.req.Name, Email: s.req.Email, Range: installRange(v), Step: verifyReader,
		Before: checkout.Enrollment{Receipt: prepared.Receipt()},
	}
	if s.save() != nil {
		_ = prepared.Abort(ctx)
		return ErrPending
	}
	if prepared.Install(ctx) != nil {
		return ErrPending
	}
	return nil
}

func (s *session) finishInstall(ctx context.Context, v *bundle.Verified) (Result, error) {
	st := &s.state
	if st.Install == nil || st.Pending != nil || st.Branch != "refs/heads/main" ||
		v == nil || v.OperationID() == "" || st.Install.Range != installRange(v) || !host.TrustedGit() {
		return Result{}, ErrPending
	}
	for st.Install != nil {
		if ctx.Err() != nil || s.advanceInstall(ctx, v) != nil {
			return Result{}, ErrPending
		}
	}
	return s.status("cloned"), nil
}
