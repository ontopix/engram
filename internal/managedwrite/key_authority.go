package managedwrite

import (
	"bytes"
	"context"
	"errors"
	"maps"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/snapshot"
)

type keyAuthorityContextKey struct{}
type keyAuthority func(context.Context, string, string, string, map[string][]byte, map[string][]byte) error

// WithKeyAuthority supplies independent approval for public key changes.
// The callback runs synchronously under the writer locks after validation.
// It receives the captured repository root, full branch ref, accepted commit
// ID (empty for initialization), and private copies of all declarations
// before and after the change, keyed by their exact store-relative paths.
// It must verify the exact transition against previously trusted authority.
// A proposed key cannot authorize itself. Dry runs never consume approval.
func WithKeyAuthority(ctx context.Context, authorize func(ctx context.Context, root, branch, base string, before, after map[string][]byte) error) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, keyAuthorityContextKey{}, keyAuthority(authorize))
}

func keyDeclarations(s *checker.Snapshot) map[string][]byte {
	files := make(map[string][]byte)
	if s != nil {
		for name, file := range s.Tree.Files {
			if file.Role == snapshot.RolePubkey {
				files[name] = file.Data
			}
		}
	}
	return files
}

func authorizeKeyChanges(ctx context.Context, repo *gitraw.Repository, base, initial, final *checker.Snapshot, dryRun bool) error {
	after := keyDeclarations(final)
	// Compare with the declared initial candidate first. This also catches
	// a hook silently restoring the accepted keys or moving an alias.
	if !maps.EqualFunc(keyDeclarations(initial), after, bytes.Equal) {
		return errors.New("preparation changed public key declarations outside the initial candidate")
	}
	if dryRun {
		return nil
	}
	before := keyDeclarations(base)
	if maps.EqualFunc(before, after, bytes.Equal) {
		return nil
	}
	authorize, _ := ctx.Value(keyAuthorityContextKey{}).(keyAuthority)
	if authorize == nil {
		return errors.New("public key changes require explicit authorization")
	}
	// No mutable bytes from a captured snapshot may escape to the callback.
	for _, files := range []map[string][]byte{before, after} {
		for name, data := range files {
			files[name] = bytes.Clone(data)
		}
	}
	var accepted string
	if repo.Head != nil {
		accepted = repo.Head.String()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := authorize(ctx, repo.Root, repo.HeadRef, accepted, before, after); err != nil {
		// The provider's diagnostics may include private key locations.
		return errors.New("public key changes were not authorized")
	}
	return ctx.Err()
}
