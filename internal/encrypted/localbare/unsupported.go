//go:build !darwin || !arm64

package localbare

import (
	"context"

	"github.com/ontopix/engram/internal/encrypted/outergit"
)

func create(context.Context, string, outergit.Binding) (Identity, error) {
	return Identity{}, outergit.ErrUnavailable
}

func open(context.Context, string, outergit.Binding, Identity) (outergit.Transport, error) {
	return nil, outergit.ErrUnavailable
}
