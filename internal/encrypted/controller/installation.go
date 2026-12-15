//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"unicode/utf8"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/checkout/host"
	"github.com/ontopix/engram/internal/encrypted/plainblock"
	"github.com/ontopix/engram/internal/pullflow"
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
	prepared, err := checkout.Stage(ctx, v, v.Range(), st.Root, st.Branch)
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

// Each write is bracketed by a sealed intent and a new physical receipt.
// If the write won but saving its receipt did not, admit only the precise
// planned change. Partial writes and unrelated changes remain pending.
func (s *session) advanceInstall(ctx context.Context, v *bundle.Verified) error {
	st := &s.state
	i := st.Install
	if (i.Name == "") != (i.Email == "") {
		return ErrPending
	}
	if i.Step == verifyReader {
		if st.Checkout != "" || st.Marker != "" ||
			checkout.VerifyInstalled(ctx, st.Root, st.Branch, v.Range(), i.Before.Receipt) != nil {
			return ErrPending
		}
	} else if st.Checkout == "" || st.Checkout != identity(st.Root) {
		return ErrPending
	}
	inspect := func() (checkout.Enrollment, error) {
		return checkout.InspectEnrollment(ctx, st.Root, i.Before.Receipt)
	}
	now, err := inspect()
	if err != nil {
		return ErrPending
	}
	switch i.Step {
	case verifyReader:
		if now.Receipt != i.Before.Receipt || now.Guard || now.Marked {
			return ErrPending
		}
		st.Checkout = identity(st.Root)
		if st.Checkout == "" {
			return ErrPending
		}
		if i.Name != "" {
			i.WriterConfig, err = pullflow.EncryptedWriterDigest(ctx, st.Root, i.Name, i.Email)
			if err != nil {
				return ErrPending
			}
			i.Step = prepareWriter
		} else {
			i.Step = markCheckout
		}
	case prepareWriter:
		if i.Name == "" || i.Before.Guard || i.Before.Marked || st.Marker != "" {
			return ErrPending
		}
		if now == i.Before {
			if pullflow.PrepareEncryptedWriter(ctx, st.Root, i.Name, i.Email) != nil {
				return ErrPending
			}
			now, err = inspect()
		}
		// Activation always renames a fresh config over the reader config.
		// An in-place edit cannot be the result of that operation.
		if err != nil || now.Fixed != i.Before.Fixed || !now.Guard || now.Marked ||
			now.Config != i.WriterConfig || now.ConfigID == i.Before.ConfigID {
			return ErrPending
		}
		i.Step = markCheckout
	case markCheckout:
		if i.Before.Marked || i.Before.Guard != (i.Name != "") || !identifier(st.Marker, 64) {
			return ErrPending
		}
		if now == i.Before {
			if plainblock.Mark(ctx, st.Root, st.Marker) != nil {
				return ErrPending
			}
			now, err = inspect()
		}
		if err != nil || !now.Marked || now.Fixed != i.Before.Fixed || now.Writer != i.Before.Writer || !s.bound(ctx) {
			return ErrPending
		}
		i.Step = confirmCheckout
	case confirmCheckout:
		if now != i.Before || !now.Marked || now.Guard != (i.Name != "") || !s.bound(ctx) {
			return ErrPending
		}
		st.Install = nil
		if err := s.save(); err != nil {
			st.Install = i
			return err
		}
		return nil
	default:
		return ErrPending
	}
	if i.Step == markCheckout {
		var random [32]byte
		rand.Read(random[:])
		st.Marker = hex.EncodeToString(random[:])
	}
	i.Before = now
	return s.save()
}
