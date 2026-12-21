//go:build windows

package userconfig

import "os"

// Go's synthetic Windows permission bits do not express ACL ownership or
// sharing. Files are created without requesting sharing access; the
// configuration directory's ACL remains the authority boundary.
func privateFileMode(_ os.FileMode) bool { return true }

func safeDirectoryMode(_ os.FileMode) bool { return true }

// Windows does not expose a portable directory-fsync operation through os;
// the file itself is flushed before the atomic replacement.
func syncDirectory(_ string) error { return nil }
