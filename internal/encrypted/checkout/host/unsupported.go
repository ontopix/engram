//go:build !(darwin && arm64) && !(linux && (amd64 || arm64))

package host

import "os"

const Git = ""

func Local(*os.File) bool                   { return false }
func TryLock(*os.File) error                { return os.ErrInvalid }
func Owned(os.FileInfo) bool                { return false }
func Identity(*os.File, os.FileInfo) string { return "" }

func SpaceFor(string, int64) bool { return false }
