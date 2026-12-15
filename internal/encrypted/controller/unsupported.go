//go:build !((darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64)))

package controller

import "context"

func private(context.Context, Request, []byte) (Result, error) { return Result{}, ErrCapability }
