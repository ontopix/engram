//go:build !darwin && !linux

package keyfile

import "errors"

var errUnsupported = errors.New("private key files are not supported on this platform")

func Read(string) ([]byte, error)      { return nil, errUnsupported }
func Write(string, []byte, bool) error { return errUnsupported }
