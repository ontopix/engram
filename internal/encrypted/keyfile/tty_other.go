//go:build !darwin && !linux

package keyfile

import (
	"errors"
	"os"
)

func noEcho(*os.File) (func(), error) { return nil, errors.New("no terminal support") }
