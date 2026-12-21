package hooks

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/userconfig"
)

var (
	// ErrCorruptRegistry identifies trust state which is malformed,
	// ambiguous, internally inconsistent, or from an unsupported version.
	ErrCorruptRegistry = userconfig.ErrTrustMalformed
	// ErrConcurrent identifies a cooperating update or an observed change to
	// trust state while an operation was in progress.
	ErrConcurrent = userconfig.ErrTrustConcurrent
	// ErrUnsafePermissions identifies trust state writable by another host
	// account or readable outside its owner.
	ErrUnsafePermissions = userconfig.ErrTrustUnsafe
	// ErrInvalidName identifies a caller-supplied hook logical path which
	// cannot be addressed by the revoke operation.
	ErrInvalidName = errors.New("invalid hook logical path")
)

// Registry keeps complete-set grants in the hooks member of the clone
// entries of trust.json. A grant applies only to the clone whose checkout
// identifier, store identity and Git directory identity all match, so a
// moved, recreated or copied checkout inherits no trust. Construction
// resolves existing path aliases but creates and writes nothing.
type Registry struct {
	trust *userconfig.Trust
}

// Effect is the closed protocol evidence attached to a failed registry update.
type Effect = userconfig.Effect

// EffectError reports an update failure after registry publication.
type EffectError = userconfig.EffectError

// EffectOf returns the persistent evidence carried by err.
func EffectOf(err error) (Effect, bool) { return userconfig.EffectOf(err) }

// Selection reports one complete selected set and its local trust state.
// Changed is true only for Trust when a new grant was durably published.
type Selection struct {
	Changed bool   `json:"changed"`
	SHA256  string `json:"sha256"`
	Trusted bool   `json:"trusted"`
	Hooks   []Hook `json:"hooks"`
}

// RevokeResult reports every historical complete-set digest removed, in
// ASCII order.
type RevokeResult struct {
	Changed     bool     `json:"changed"`
	RevokedSets []string `json:"revoked_sets"`
}

// NewRegistry returns a handle for the controller-owned trust file at name.
// The path is canonicalized through every existing ancestor so a repository
// symlink cannot disguise in-store configuration.
func NewRegistry(name string) (*Registry, error) {
	if name == "" {
		return nil, fmt.Errorf("hook trust registry path is empty")
	}
	trust, err := userconfig.OpenTrust(name)
	if err != nil {
		return nil, err
	}
	return &Registry{trust: trust}, nil
}

// Path returns the canonical external configuration path.
func (r *Registry) Path() string {
	if r == nil {
		return ""
	}
	return r.trust.Path()
}

// List reports whether the exact complete selected set is trusted for the
// current clone. It never executes a hook and writes nothing except a
// pending migration of legacy registries. The empty set is trusted
// intrinsically after store identity validation.
func (r *Registry) List(store string, set Set) (Selection, error) {
	selection, err := r.prepare(store, set)
	if err != nil {
		return Selection{}, err
	}
	// Read first: the empty set needs no grant, but a malformed trust file
	// still blocks the operation, and a pending migration may create this
	// clone's checkout identifier.
	document, err := r.trust.Read()
	if err != nil {
		return Selection{}, err
	}
	if err := validateDocument(document); err != nil {
		return Selection{}, err
	}
	if len(set.Hooks) == 0 {
		selection.Trusted = true
		return selection, nil
	}
	clone, err := userconfig.ResolveClone(store)
	if errors.Is(err, userconfig.ErrNotCheckout) {
		return selection, nil
	}
	if err != nil {
		return Selection{}, err
	}
	if err := r.trust.EnsureOutside(clone.Store.Path, clone.GitDir.Path, clone.AdminDir); err != nil {
		return Selection{}, err
	}
	if clone.Checkout != "" {
		if index := document.Find(clone); index >= 0 {
			selection.Trusted = trusted(document.Clones[index].Hooks, set)
		}
	}
	return selection, nil
}

// Trust explicitly authorizes one complete non-empty selected set for the
// current clone, creating its checkout identifier when it has none.
// Trusting an already trusted set, or the intrinsically trusted empty set,
// is an unchanged success.
func (r *Registry) Trust(store string, set Set) (Selection, error) {
	selection, err := r.prepare(store, set)
	if err != nil {
		return Selection{}, err
	}
	selection.Trusted = true
	if len(set.Hooks) == 0 {
		return selection, nil
	}
	clone, err := userconfig.EstablishClone(store)
	if errors.Is(err, userconfig.ErrNotCheckout) {
		return Selection{}, fmt.Errorf("%w: %w", ErrPhysicalIdentity, err)
	}
	if err != nil {
		return Selection{}, err
	}
	if err := r.trust.EnsureOutside(clone.Store.Path, clone.GitDir.Path, clone.AdminDir); err != nil {
		return Selection{}, err
	}
	changed, err := r.trust.Update(context.Background(), func(document *userconfig.TrustDocument) (bool, error) {
		if err := validateDocument(*document); err != nil {
			return false, err
		}
		if index := document.Find(clone); index >= 0 {
			if trusted(document.Clones[index].Hooks, set) {
				return false, nil
			}
			for _, existing := range document.Clones[index].Hooks {
				if existing.SHA256 == set.SHA256 {
					return false, fmt.Errorf("%w: set digest collision", ErrCorruptRegistry)
				}
			}
		}
		entry := document.Entry(clone, time.Now())
		entry.Hooks = append(entry.Hooks, hookSetFrom(set, time.Now()))
		return true, nil
	})
	if err != nil {
		return Selection{}, err
	}
	selection.Changed = changed
	return selection, nil
}

// Revoke removes every historical grant for the current clone which
// contains any named hook logical path. A direct filename remains a
// compatibility spelling for the corresponding root hook. With no names it
// removes all grants for the clone. Duplicate names collapse. It never
// executes a hook.
func (r *Registry) Revoke(store string, names ...string) (RevokeResult, error) {
	if r == nil {
		return RevokeResult{}, fmt.Errorf("hook trust registry is nil")
	}
	if _, err := ResolveStoreIdentity(store); err != nil {
		return RevokeResult{}, err
	}
	wanted := make(map[string]struct{}, len(names))
	for _, name := range names {
		logicalPath := name
		if !strings.Contains(name, "/") && !strings.Contains(name, "\\") && validFilename(name) {
			logicalPath = programDirectory + "/" + name
		}
		if _, ok := programScope(logicalPath); !ok || !validFilename(path.Base(logicalPath)) || strings.Contains(logicalPath, "\\") {
			return RevokeResult{}, fmt.Errorf("%w: %q", ErrInvalidName, name)
		}
		wanted[logicalPath] = struct{}{}
	}
	result := RevokeResult{RevokedSets: []string{}}
	clone, err := userconfig.ResolveClone(store)
	if errors.Is(err, userconfig.ErrNotCheckout) {
		return result, nil
	}
	if err != nil {
		return RevokeResult{}, err
	}
	if err := r.trust.EnsureOutside(clone.Store.Path, clone.GitDir.Path, clone.AdminDir); err != nil {
		return RevokeResult{}, err
	}
	if clone.Checkout == "" {
		// A checkout that was never trusted has no identifier; reading
		// still validates the file.
		document, err := r.trust.Read()
		if err != nil {
			return RevokeResult{}, err
		}
		return result, validateDocument(document)
	}
	changed, err := r.trust.Update(context.Background(), func(document *userconfig.TrustDocument) (bool, error) {
		if err := validateDocument(*document); err != nil {
			return false, err
		}
		index := document.Find(clone)
		if index < 0 {
			return false, nil
		}
		kept := make([]userconfig.HookSet, 0, len(document.Clones[index].Hooks))
		for _, existing := range document.Clones[index].Hooks {
			if len(wanted) == 0 || setContains(existing, wanted) {
				result.RevokedSets = append(result.RevokedSets, existing.SHA256)
			} else {
				kept = append(kept, existing)
			}
		}
		if len(result.RevokedSets) == 0 {
			return false, nil
		}
		document.Clones[index].Hooks = kept
		sort.Strings(result.RevokedSets)
		return true, nil
	})
	if err != nil {
		return RevokeResult{}, err
	}
	result.Changed = changed
	return result, nil
}

func (r *Registry) prepare(store string, set Set) (Selection, error) {
	if r == nil {
		return Selection{}, fmt.Errorf("hook trust registry is nil")
	}
	if err := set.Valid(); err != nil {
		return Selection{}, err
	}
	identity, err := ResolveStoreIdentity(store)
	if err != nil {
		return Selection{}, err
	}
	if err := r.trust.EnsureOutside(identity.Path); err != nil {
		return Selection{}, err
	}
	return Selection{SHA256: set.SHA256, Hooks: cloneHooks(set.Hooks)}, nil
}

// validateDocument applies the hook selection's own rules to every stored
// set, beyond the shape trust.json itself checks. A set that a selection
// could never produce makes the whole file corrupt.
func validateDocument(document userconfig.TrustDocument) error {
	for _, entry := range document.Clones {
		for _, set := range entry.Hooks {
			for index, program := range set.Hooks {
				hook := Hook{Path: program.Path, Interpreter: program.Interpreter, SHA256: program.SHA256}
				if _, ok := programScope(hook.Path); !ok || !validFilename(path.Base(hook.Path)) {
					return fmt.Errorf("%w: invalid stored hook description", ErrCorruptRegistry)
				}
				if index != 0 {
					previous := set.Hooks[index-1]
					if !hookLess(Hook{Path: previous.Path}, hook) {
						return fmt.Errorf("%w: duplicate or unordered stored hooks", ErrCorruptRegistry)
					}
				}
			}
		}
	}
	return nil
}

func trusted(sets []userconfig.HookSet, set Set) bool {
	for _, existing := range sets {
		if existing.SHA256 == set.SHA256 && sameDescriptions(existing.Hooks, set.Hooks) {
			return true
		}
	}
	return false
}

func hookSetFrom(set Set, now time.Time) userconfig.HookSet {
	programs := make([]userconfig.HookProgram, len(set.Hooks))
	for index, hook := range set.Hooks {
		programs[index] = userconfig.HookProgram{Path: hook.Path, Interpreter: hook.Interpreter, SHA256: hook.SHA256}
	}
	return userconfig.HookSet{SHA256: set.SHA256, Hooks: programs, TrustedAt: now.UTC().Truncate(time.Second).Format(time.RFC3339)}
}

func sameDescriptions(stored []userconfig.HookProgram, selected []Hook) bool {
	if len(stored) != len(selected) {
		return false
	}
	for index := range stored {
		if stored[index].Path != selected[index].Path || stored[index].Interpreter != selected[index].Interpreter || stored[index].SHA256 != selected[index].SHA256 {
			return false
		}
	}
	return true
}

func setContains(existing userconfig.HookSet, wanted map[string]struct{}) bool {
	for _, hook := range existing.Hooks {
		if _, found := wanted[hook.Path]; found {
			return true
		}
	}
	return false
}
