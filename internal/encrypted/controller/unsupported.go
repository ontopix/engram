//go:build !((darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64)))

package controller

import "context"

func private(context.Context, Request, []byte) (Result, error) { return Result{}, ErrCapability }

func ApproveKeys(context.Context, string, string, []byte, bool) (KeyApproval, error) {
	return nil, ErrCapability
}
