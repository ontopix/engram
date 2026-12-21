//go:build !(darwin && arm64) && !(linux && (amd64 || arm64))

package localbare

import (
	"context"

	"github.com/ontopix/engram/internal/encrypted/outergit"
)

func create(context.Context, string, outergit.Binding, mode) (Identity, error) {
	return Identity{}, outergit.ErrUnavailable
}

func open(context.Context, string, outergit.Binding, Identity, mode) (outergit.Transport, error) {
	return nil, outergit.ErrUnavailable
}
