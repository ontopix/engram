//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"context"
	"crypto/sha256"
	"errors"
	"path/filepath"
	"strings"

	"github.com/ontopix/engram/internal/encrypted/githubgit"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/gitraw"
)

func githubRemote(remote string) bool {
	_, ok := githubgit.CanonicalRemote(remote)
	return ok
}

func (s *session) binding() outergit.Binding {
	format := gitraw.SHA1
	if s.state.OuterSHA256 {
		format = gitraw.SHA256
	}
	remote := s.state.Remote
	if canonical, ok := githubgit.CanonicalRemote(remote); ok {
		remote = canonical
	}
	return outergit.Binding{Destination: sha256.Sum256([]byte(remote)), Ref: s.state.Ref, Format: format}
}

func (s *session) connect(ctx context.Context, create bool) error {
	b := s.binding()
	var tr outergit.Transport
	var err error
	remote := s.state.Remote
	switch {
	case filepath.IsAbs(remote) && filepath.Clean(remote) == remote:
		if create {
			s.state.Physical, err = localbare.CreatePersistent(ctx, remote, b)
			if errors.Is(err, outergit.ErrUnavailable) {
				return capLocalCreate
			}
		} else if s.old == nil {
			s.state.Physical, err = localbare.IdentifyPersistent(ctx, remote, b)
		}
		if err == nil {
			tr, err = localbare.OpenPersistent(ctx, remote, b, s.state.Physical)
		}
		if errors.Is(err, outergit.ErrUnavailable) {
			return capLocalOpen
		}
	case strings.HasPrefix(remote, "git@github.com:"), strings.HasPrefix(remote, "https://"):
		if s.closeTransport != nil {
			if create || s.client.Binding != b {
				return ErrTrust
			}
			return ctx.Err()
		}
		tr, s.closeTransport, err = githubgit.OpenOperation(ctx, remote, b, create)
		if errors.Is(err, githubgit.ErrProxyConfig) {
			return capProxy
		}
		if errors.Is(err, outergit.ErrUnavailable) {
			if strings.HasPrefix(remote, "https://") {
				return capHTTPS
			}
			return capSSH
		}
	default:
		return ErrConflict
	}
	if err != nil {
		return err
	}
	s.client = outergit.Client{Binding: b, Transport: tr, Verify: func(c context.Context, b outergit.Binding, line []outergit.Entry) error {
		_, err := s.verifyIncoming(c, b, line)
		return err
	}}
	return nil
}

func (s *session) verifyIncoming(ctx context.Context, b outergit.Binding, entries []outergit.Entry) (history, error) {
	if s.base != nil && (!s.base.BoundTo(b) || !s.base.Matches(entries) || len(s.base.Entries()) != len(s.line)) {
		return nil, ErrTrust
	}
	h, err := s.verifyAfter(ctx, b, entries, s.line, false)
	s.verifyErr = err
	return h, err
}

func (s *session) observe(ctx context.Context, floor string) (history, error) {
	if floor == s.state.Pin && s.req.Action != "encrypted.export" && s.req.Action != "encrypted.clone" {
		s.restoreOuter(ctx)
	}
	h := s.line
	client := s.client
	client.Verify = func(c context.Context, b outergit.Binding, line []outergit.Entry) error {
		var err error
		h, err = s.verifyIncoming(c, b, line)
		return err
	}
	base, err := client.ObserveScoped(ctx, floor, s.base)
	if err != nil {
		return nil, err
	}
	if len(h) == 0 || base.Tip() != h.last().id {
		return nil, ErrTrust
	}
	if s.state.Pin != "" {
		idx := h.index(s.state.Pin)
		if idx < 0 || h[idx].digest != s.state.Digest {
			return nil, ErrTrust
		}
	}
	s.base, s.line = base, h
	return h, nil
}

func (s *session) pin(p publication) error {
	if s.state.Pin == p.id && s.state.Digest == p.digest {
		return nil
	}
	s.state.Pin = p.id
	s.state.Digest = p.digest
	return s.save()
}

func (s *session) reacquire(ctx context.Context, want publication) (history, error) {
	c := s.client
	var cold history
	c.Verify = func(call context.Context, b outergit.Binding, entries []outergit.Entry) error {
		var err error
		cold, err = s.verify(call, b, entries)
		return err
	}
	head, err := c.ObserveScoped(ctx, want.id, nil)
	if err != nil {
		return nil, err
	}
	if len(cold) == 0 || cold[0].Number != 1 || head.Tip() != want.id || cold.last().digest != want.digest {
		return nil, ErrConflict
	}
	return cold, nil
}
