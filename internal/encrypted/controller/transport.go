//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"context"
	"crypto/sha256"
	"path/filepath"
	"strings"

	"github.com/ontopix/engram/internal/encrypted/githubgit"
	"github.com/ontopix/engram/internal/encrypted/localbare"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/gitraw"
)

func (s *session) binding() outergit.Binding {
	format := gitraw.SHA1
	if s.state.OuterSHA256 {
		format = gitraw.SHA256
	}
	return outergit.Binding{Destination: sha256.Sum256([]byte(s.state.Remote)), Ref: s.state.Ref, Format: format}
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
		} else if s.old == nil {
			s.state.Physical, err = localbare.IdentifyPersistent(ctx, remote, b)
		}
		if err == nil {
			tr, err = localbare.OpenPersistent(ctx, remote, b, s.state.Physical)
		}
	case strings.HasPrefix(remote, "git@github.com:"):
		tr, err = githubgit.Open(ctx, remote, b, create)
	default:
		return ErrConflict
	}
	if err != nil {
		return err
	}
	s.client = outergit.Client{Binding: b, Transport: tr, Verify: func(c context.Context, b outergit.Binding, line []outergit.Entry) error {
		_, err := s.verify(c, b, line)
		return err
	}}
	return nil
}

// Capture only verified, detached values. Observe can still reject the
// final ref recheck, in which case every temporary result is discarded.
func (s *session) observe(ctx context.Context, floor string) (history, error) {
	var h history
	client := s.client
	client.Verify = func(c context.Context, b outergit.Binding, line []outergit.Entry) error {
		var err error
		h, err = s.verify(c, b, line)
		return err
	}
	id, err := client.Observe(ctx, floor)
	if err != nil {
		return nil, err
	}
	if len(h) == 0 || id != h.last().id {
		return nil, ErrTrust
	}
	if s.state.Pin != "" {
		idx := h.index(s.state.Pin)
		if idx < 0 || h[idx].digest != s.state.Digest {
			return nil, ErrTrust
		}
	}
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
