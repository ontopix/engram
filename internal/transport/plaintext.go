package transport

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ontopix/engram/internal/encrypted/plainblock"
)

var ErrPlaintext = errors.New("cannot authorize plaintext transport for this checkout")

// CheckPlaintext checks a validated transport location and, for acquisition,
// the local destination. Resolve file URLs only for the marker check. The
// caller keeps the original URL as the exact transport and grant identity.
func CheckPlaintext(ctx context.Context, location, destination string) error {
	if ctx == nil {
		return ErrPlaintext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if destination != "" && !unmarkedPath(ctx, destination) {
		return ErrPlaintext
	}
	if !strings.HasPrefix(location, "file://") {
		return nil
	}
	u, err := url.Parse(location)
	if err != nil || strings.ContainsAny(location, "?#") || strings.ContainsRune(u.Path, 0) || strings.HasPrefix(u.Path, "/~") {
		return ErrPlaintext
	}
	name := filepath.FromSlash(u.Path)
	if runtime.GOOS == "windows" {
		name = strings.TrimPrefix(name, "\\")
	}
	// Git can also resolve a local endpoint with an implicit .git suffix.
	if !unmarkedPath(ctx, name) || !unmarkedPath(ctx, strings.TrimRight(name, string(filepath.Separator))+".git") {
		return ErrPlaintext
	}
	return nil
}

func unmarkedPath(ctx context.Context, name string) bool {
	info, err := os.Stat(name)
	if os.IsNotExist(err) {
		return true
	}
	if err != nil {
		return false
	}
	// A non-repository directory retains acquisition's normal diagnostic.
	// Preserve the kernel's resolution of symlink/.. when probing children.
	// filepath.Join would clean the path before the symlink is resolved.
	if info.IsDir() {
		prefix := name + string(filepath.Separator)
		_, control := os.Lstat(prefix + ".git")
		_, head := os.Lstat(prefix + "HEAD")
		if os.IsNotExist(control) && os.IsNotExist(head) {
			return true
		}
	}
	marked, err := plainblock.IsMarked(ctx, name)
	return !marked && err == nil
}
