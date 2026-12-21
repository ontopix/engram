package commands

import (
	"context"
	"path/filepath"

	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/transport"
)

func (b encryptedBlock) clone(ctx context.Context, inv *cli.Invocation) cli.Result {
	if len(inv.Arguments) == 0 || transport.ValidateLocation(inv.Arguments[0]) != nil {
		return b.inner.Run(ctx, inv)
	}
	location := inv.Arguments[0]
	var destination string
	if len(inv.Arguments) == 2 {
		destination, _ = filepath.Abs(inv.Arguments[1])
	} else {
		destination, _ = transport.DefaultDestination(location)
	}
	if err := transport.CheckPlaintext(ctx, location, destination); err != nil {
		return plaintextDenied(ctx)
	}
	return b.inner.Run(ctx, inv)
}
