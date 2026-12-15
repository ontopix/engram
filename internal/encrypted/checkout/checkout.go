// Package checkout materializes synthetic E4 receiver evidence on a private
// local host. It cannot observe a channel or grant authority.
package checkout

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout/host"
	"github.com/ontopix/engram/internal/fsatomic"
)

// Error deliberately excludes paths, refs, object IDs and subprocess output.
type Error string

func (e Error) Error() string { return string(e) }

const (
	ErrCapability Error = "checkout: unavailable capability"
	ErrInvalid    Error = "checkout: invalid input or history"
	ErrChanged    Error = "checkout: occupied, changed or busy"
	ErrLimit      Error = "checkout: local budget exhausted"
	ErrCanceled   Error = "checkout: operation canceled"
	ErrCleanup    Error = "checkout: private cleanup incomplete"
	ErrUncertain  Error = "checkout: installation needs reconciliation"
)

func failure(ctx context.Context, fallback Error) error {
	switch ctx.Err() {
	case context.Canceled:
		return ErrCanceled
	case context.DeadlineExceeded:
		return ErrLimit
	}
	return fallback
}

const (
	timeout = time.Minute
	prefix  = ".engram-e4-"
)

// Receipt is private cleanup evidence for the controller's protected
// journal. It cannot reopen an installable handle.
type Receipt struct {
	Name   string
	Digest [sha256.Size]byte
}

// Prepared is a one-shot, process-local installation. Copies share state.
type Prepared struct{ state *stage }

func (Prepared) Format(f fmt.State, _ rune) { io.WriteString(f, "checkout.Prepared") }
func (Receipt) Format(f fmt.State, _ rune)  { io.WriteString(f, "checkout.Receipt") }

type stage struct {
	mu          sync.Mutex
	used        bool
	abortErr    error
	destination string
	parent      string   // physical identity, stable across child creation and rename
	dir         *os.File // keeps the original inode pinned and exclusively locked
	receipt     Receipt
	installed   bool // read-only inspection after the exclusive move
}

func (s *stage) path() string {
	if s.installed {
		return s.destination
	}
	return filepath.Join(filepath.Dir(s.destination), s.receipt.Name)
}

// Receipt returns private discard evidence, stable even after installation.
func (p *Prepared) Receipt() Receipt {
	if p == nil || p.state == nil {
		return Receipt{}
	}
	return p.state.receipt
}

// Stage prepares the complete lineage of the final received range. The
// controller supplies its independently expected range, absent absolute
// destination and full local refs/heads/... name. It must own the parent
// and serialize the operation, including journal writes and recovery.
func Stage(ctx context.Context, received *bundle.Verified, expected bundle.Range, destination, branch string) (*Prepared, error) {
	return stageReceived(ctx, received, expected, destination, branch, false)
}

// StageScoped uses locally reconstructed, self-contained packs for the
// scoped CLI. It has the same custody and receipt rules as Stage.
func StageScoped(ctx context.Context, received *bundle.Verified, expected bundle.Range, destination, branch string) (*Prepared, error) {
	return stageReceived(ctx, received, expected, destination, branch, true)
}

func stageReceived(ctx context.Context, received *bundle.Verified, expected bundle.Range, destination, branch string, packed bool) (*Prepared, error) {
	if ctx == nil || received == nil || received.OperationID() == "" || received.Range() != expected ||
		!expected.Tip.Valid() || !strings.HasPrefix(branch, "refs/heads/") || len(branch) > 1024 ||
		!utf8.ValidString(branch) || strings.ContainsAny(branch, "\x00\r\n") {
		return nil, ErrInvalid
	}
	// A large verified range may require tens of thousands of durable
	// loose writes or a cold audit. Keep the range deadline for this phase.
	ctx, cancel := context.WithTimeout(ctx, bundle.ScopedLimits().Timeout)
	defer cancel()
	if ctx.Err() != nil {
		return nil, failure(ctx, ErrCanceled)
	}
	parent, err := privateParent(destination)
	if err != nil {
		return nil, err
	}
	if err := absent(destination); err != nil {
		return nil, err
	}
	if !host.TrustedGit() {
		return nil, ErrCapability
	}
	plan, err := inventoryLayout(ctx, received, expected, bundle.ScopedLimits(), packed)
	if err != nil {
		return nil, err
	}
	if plan.reserve > maxDisk && !host.SpaceFor(filepath.Dir(destination), plan.reserve) {
		return nil, ErrLimit
	}
	s := &stage{destination: destination, parent: parent, receipt: Receipt{Name: prefix + rand.Text()[:26]}}
	if err := s.acquire(true); err != nil {
		return nil, err
	}
	if err := s.prepare(ctx, plan, branch); err != nil {
		defer s.close()
		// No other writer is admitted to this fresh private directory.
		// Retain ambiguous or substituted state for operator inspection.
		cleanup, stop := context.WithTimeout(context.Background(), timeout)
		defer stop()
		if s.remove(cleanup, plan) != nil {
			return nil, ErrCleanup
		}
		return nil, err
	}
	return &Prepared{state: s}, nil
}

func (s *stage) prepare(ctx context.Context, plan *inventoryPlan, branch string) error {
	if err := plan.write(ctx, s.path(), branch); err != nil {
		return err
	}
	sum, _, err := s.inspect(ctx, plan, true)
	if err != nil {
		return err
	}
	s.receipt.Digest = sum
	if err := plan.audit(ctx, s.path(), branch); err != nil {
		return err
	}
	if _, err := s.match(ctx, nil); err != nil {
		return err
	}
	if err := syncParent(s.destination); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return failure(ctx, ErrCanceled)
	}
	return absent(s.destination)
}

// Install may be attempted once, after the controller's final revalidation
// and durable intent. On ErrUncertain the destination may be visible. Never
// roll it back or infer integration from its presence.
func (p *Prepared) Install(ctx context.Context) error {
	return p.install(ctx, syncParent)
}

func (p *Prepared) install(ctx context.Context, barrier func(string) error) error {
	if ctx == nil || p == nil || p.state == nil {
		return ErrInvalid
	}
	s := p.state
	if !s.mu.TryLock() {
		return ErrChanged
	}
	defer s.mu.Unlock()
	if s.used || s.dir == nil {
		return ErrChanged
	}
	s.used = true
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if _, err := s.match(ctx, nil); err != nil {
		return err
	}
	if err := absent(s.destination); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return failure(ctx, ErrCanceled)
	}
	moved, err := fsatomic.RenameNoReplace(s.path(), s.destination)
	if !moved {
		if !s.sameLocation(s.path()) {
			s.close()
			return ErrUncertain
		}
		if errors.Is(err, os.ErrExist) {
			return ErrChanged
		}
		return ErrCapability
	}
	defer s.close()
	// Finish the durability barrier even when cancellation races the move.
	if barrier(s.destination) != nil || err != nil || !s.sameLocation(s.destination) {
		return ErrUncertain
	}
	return nil
}

// Abort consumes the handle and removes only an unchanged private stage.
// It is harmless after a completed move and never targets the destination.
func (p *Prepared) Abort(ctx context.Context) error {
	if ctx == nil || p == nil || p.state == nil {
		return ErrInvalid
	}
	s := p.state
	if !s.mu.TryLock() {
		return ErrChanged
	}
	defer s.mu.Unlock()
	if s.dir == nil {
		return s.abortErr
	}
	defer s.close()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	s.abortErr = s.remove(ctx, nil)
	return s.abortErr
}

func (r Receipt) valid() bool {
	name, ok := strings.CutPrefix(r.Name, prefix)
	return ok && len(name) == 26 && strings.Trim(name, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") == "" &&
		r.Digest != ([sha256.Size]byte{})
}

// Discard removes an abandoned stage only with the exact protected journal
// receipt and destination. Missing or changed evidence needs reconciliation.
func Discard(ctx context.Context, destination string, receipt Receipt) error {
	if ctx == nil || !receipt.valid() {
		return ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if ctx.Err() != nil {
		return failure(ctx, ErrCanceled)
	}
	parent, err := privateParent(destination)
	if err != nil {
		return err
	}
	s := &stage{destination: destination, parent: parent, receipt: receipt}
	if err := s.acquire(false); err != nil {
		return err
	}
	defer s.close()
	return s.remove(ctx, nil)
}
