package hooks

import "github.com/ontopix/engram/internal/userconfig"

var (
	// ErrPhysicalIdentity means the selected store could not be bound to a
	// stable host filesystem object.
	ErrPhysicalIdentity = userconfig.ErrPhysicalIdentity
	// ErrConfigInsideStore prevents repository-controlled bytes from granting
	// authority to repository hook programs.
	ErrConfigInsideStore = userconfig.ErrTrustInsideStore
)

// StoreIdentity binds trust to both the canonical physical location and the
// directory object at that location. Path changes (moves/copies) and object
// replacement therefore require a fresh grant, while symlink aliases resolve
// to the same binding.
type StoreIdentity = userconfig.FileIdentity

// ResolveStoreIdentity resolves aliases, proves the target is a real
// directory, and captures its persistent filesystem identity.
func ResolveStoreIdentity(name string) (StoreIdentity, error) {
	return userconfig.ResolveFileIdentity(name)
}
