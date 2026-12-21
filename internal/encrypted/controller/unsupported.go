//go:build !((darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64)))

package controller

import (
	"context"

	"github.com/ontopix/engram/internal/encrypted/keyfile"
	"github.com/ontopix/engram/internal/pubkeys"
)

func private(context.Context, Request, credential) (Result, error) { return Result{}, ErrCapability }

func ApproveKeys(context.Context, string, string, *keyfile.Material, bool) (KeyApproval, error) {
	return nil, ErrCapability
}

func NewKey(context.Context) (*keyfile.Material, pubkeys.Key, error) {
	return nil, pubkeys.Key{}, ErrCapability
}

func PublicKey(context.Context, *keyfile.Material) (pubkeys.Key, error) {
	return pubkeys.Key{}, ErrCapability
}

type Imported struct {
	Key         pubkeys.Key
	Root, State string
}

func ImportHome(context.Context, string, []byte, string) (*keyfile.Material, Imported, error) {
	return nil, Imported{}, ErrCapability
}
