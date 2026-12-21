// Package syncgrant keeps the controller-owned grants that authorize
// automatic synchronization of one clone. A grant lives outside every store,
// in the sync member of the clone's entry in trust.json, and is bound to the
// checkout identifier, the physical checkout, its Git administration
// directory, the local branch, and one exact destination. Store content,
// repository configuration, and a clone's remote can therefore never grant,
// widen, or redirect automatic synchronization.
package syncgrant

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/hooks"
	"github.com/ontopix/engram/internal/userconfig"
)

// FileName is the trust file name inside the controller configuration
// directory. Grants share it with hook trust and the default key.
const FileName = userconfig.TrustFileName

// LegacyFileName is the rc.12 and rc.13 grant registry, migrated into
// trust.json on first use.
const LegacyFileName = userconfig.LegacySyncGrantsFileName

// DefaultMaxAttempts bounds fetch-integrate-publish attempts when a grant or
// invocation does not choose a value.
const DefaultMaxAttempts = 3

// MaxAttemptsLimit is the largest accepted attempt bound.
const MaxAttemptsLimit = 10

var (
	// ErrMalformed means the trust file is not a valid version 1 document.
	ErrMalformed = userconfig.ErrTrustMalformed
	// ErrInsideStore means the trust file would live inside the store it
	// governs.
	ErrInsideStore = userconfig.ErrTrustInsideStore
)

// Binding is the physical identity one grant is bound to.
type Binding struct {
	Store  hooks.StoreIdentity `json:"store"`
	GitDir hooks.StoreIdentity `json:"git_dir"`
	Branch string              `json:"branch"`
	// Checkout is a random identifier created in the checkout's own Git
	// administration directory by init, clone or the first grant. Paths and
	// file identifiers can be reused by a checkout recreated at the same
	// place, for example when a file system recycles inode numbers; this
	// cannot.
	Checkout string `json:"checkout"`
}

func (b Binding) clone() userconfig.Clone {
	return userconfig.Clone{Checkout: b.Checkout, Store: b.Store, GitDir: b.GitDir}
}

// Destination is the exact remote branch a grant authorizes.
type Destination struct {
	Remote    string `json:"remote"`
	RemoteRef string `json:"remote_ref"`
	URL       string `json:"url"`
}

// ID binds evidence to the exact URL and ref without disclosing the URL.
// It is a comparison key, never a credential or proof of authorization.
func (d Destination) ID() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte("engram-shared-v1\x00"+d.URL+"\x00"+d.RemoteRef)))
}

// Grant authorizes synchronization after every accepted commit of one
// checkout branch with one exact destination.
type Grant struct {
	Binding
	Destination
	MaxAttempts int    `json:"max_attempts"`
	GrantedAt   string `json:"granted_at"`
}

func (g Grant) stored() userconfig.SyncGrant {
	return userconfig.SyncGrant{Branch: g.Branch, Remote: g.Remote, RemoteRef: g.RemoteRef, URL: g.URL,
		MaxAttempts: g.MaxAttempts, GrantedAt: g.GrantedAt}
}

// Registry is the grant view of the trust file at one controller-owned path.
type Registry struct {
	trust *userconfig.Trust
}

// New returns the registry at path, which must be absolute.
func New(path string) (*Registry, error) {
	if path == "" || !filepath.IsAbs(path) {
		return nil, fmt.Errorf("sync grant registry path must be absolute")
	}
	trust, err := userconfig.OpenTrust(path)
	if err != nil {
		return nil, err
	}
	return &Registry{trust: trust}, nil
}

// Path returns the trust file path.
func (r *Registry) Path() string { return r.trust.Path() }

// Identify resolves the binding of repository's checkout and accepted
// branch.
func Identify(repository *gitraw.Repository) (Binding, error) {
	if repository == nil {
		return Binding{}, errors.New("nil repository")
	}
	if !strings.HasPrefix(repository.HeadRef, "refs/heads/") {
		return Binding{}, fmt.Errorf("HEAD does not name a local branch")
	}
	store, err := hooks.ResolveStoreIdentity(repository.Root)
	if err != nil {
		return Binding{}, fmt.Errorf("resolve checkout identity: %w", err)
	}
	gitDir, err := hooks.ResolveStoreIdentity(repository.CommonGitDir)
	if err != nil {
		return Binding{}, fmt.Errorf("resolve Git directory identity: %w", err)
	}
	checkout, err := userconfig.ReadCheckoutID(repository.GitDir)
	if err != nil {
		return Binding{}, err
	}
	return Binding{Store: store, GitDir: gitDir, Branch: repository.HeadRef, Checkout: checkout}, nil
}

// Establish is Identify for granting: it first creates the checkout's random
// identifier when the checkout has none.
func Establish(repository *gitraw.Repository) (Binding, error) {
	if repository == nil {
		return Binding{}, errors.New("nil repository")
	}
	if _, err := userconfig.CreateCheckoutID(repository.GitDir); err != nil {
		return Binding{}, err
	}
	return Identify(repository)
}

// Lookup returns the grant for binding, or nil when there is none. A
// checkout without an identifier has no grant.
func (r *Registry) Lookup(binding Binding) (*Grant, error) {
	if err := r.ensureExternal(binding); err != nil {
		return nil, err
	}
	document, err := r.trust.Read()
	if err != nil {
		return nil, err
	}
	if binding.Checkout == "" {
		return nil, nil
	}
	index := document.Find(binding.clone())
	if index < 0 {
		return nil, nil
	}
	for _, stored := range document.Clones[index].Sync {
		if stored.Branch == binding.Branch {
			grant := Grant{
				Binding:     binding,
				Destination: Destination{Remote: stored.Remote, RemoteRef: stored.RemoteRef, URL: stored.URL},
				MaxAttempts: stored.MaxAttempts, GrantedAt: stored.GrantedAt,
			}
			return &grant, nil
		}
	}
	return nil, nil
}

// Put records grant, replacing any grant for the same binding. It reports
// whether the registry changed.
func (r *Registry) Put(ctx context.Context, grant Grant) (bool, error) {
	if err := grant.Validate(); err != nil {
		return false, err
	}
	if err := r.ensureExternal(grant.Binding); err != nil {
		return false, err
	}
	stored := grant.stored()
	return r.trust.Update(ctx, func(document *userconfig.TrustDocument) (bool, error) {
		entry := document.Entry(grant.clone(), time.Now())
		for index, existing := range entry.Sync {
			if existing.Branch != grant.Branch {
				continue
			}
			if existing.Remote == stored.Remote && existing.RemoteRef == stored.RemoteRef && existing.URL == stored.URL && existing.MaxAttempts == stored.MaxAttempts {
				return false, nil
			}
			entry.Sync[index] = stored
			return true, nil
		}
		entry.Sync = append(entry.Sync, stored)
		return true, nil
	})
}

// Remove deletes the grant for binding. It reports whether one existed.
func (r *Registry) Remove(ctx context.Context, binding Binding) (bool, error) {
	if err := r.ensureExternal(binding); err != nil {
		return false, err
	}
	if binding.Checkout == "" {
		_, err := r.trust.Read()
		return false, err
	}
	return r.trust.Update(ctx, func(document *userconfig.TrustDocument) (bool, error) {
		index := document.Find(binding.clone())
		if index < 0 {
			return false, nil
		}
		entry := &document.Clones[index]
		for position, existing := range entry.Sync {
			if existing.Branch == binding.Branch {
				entry.Sync = append(entry.Sync[:position], entry.Sync[position+1:]...)
				return true, nil
			}
		}
		return false, nil
	})
}

// Validate checks one grant's closed shape.
func (g Grant) Validate() error {
	switch {
	case !validIdentity(g.Store) || !validIdentity(g.GitDir) || !userconfig.ValidCheckoutID(g.Checkout):
		return fmt.Errorf("%w: invalid physical identity", ErrMalformed)
	case !validRef(g.Branch, "refs/heads/"):
		return fmt.Errorf("%w: invalid branch", ErrMalformed)
	}
	return g.stored().Validate()
}

func validIdentity(identity hooks.StoreIdentity) bool {
	return identity.Path != "" && filepath.IsAbs(identity.Path) && filepath.Clean(identity.Path) == identity.Path && len(identity.FileID) == 64
}

func validRef(ref, prefix string) bool {
	return strings.HasPrefix(ref, prefix) && len(ref) > len(prefix) && !strings.ContainsAny(ref, "\x00\r\n ")
}

func (r *Registry) ensureExternal(binding Binding) error {
	return r.trust.EnsureOutside(binding.Store.Path, binding.GitDir.Path)
}
