// Package syncgrant keeps the controller-owned grants that authorize
// automatic synchronization of one clone. A grant lives outside every store,
// in the controller's configuration directory, and is bound to the physical
// checkout, its Git administration directory, the local branch, and one exact
// destination. Store content, repository configuration, and a clone's remote
// can therefore never grant, widen, or redirect automatic synchronization.
package syncgrant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ontopix/engram/internal/advisorylock"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/hooks"
)

// FileName is the registry file name inside the controller configuration
// directory.
const FileName = "sync-grants-v1.json"

// DefaultMaxAttempts bounds fetch-integrate-publish attempts when a grant or
// invocation does not choose a value.
const DefaultMaxAttempts = 3

// MaxAttemptsLimit is the largest accepted attempt bound.
const MaxAttemptsLimit = 10

const (
	documentVersion  = 1
	maxRegistryBytes = 4 << 20
	lockWait         = 10 * time.Second
)

var (
	// ErrMalformed means the registry file is not a valid version 1 document.
	ErrMalformed = errors.New("sync grant registry is malformed")
	// ErrInsideStore means the registry would live inside the store it governs.
	ErrInsideStore = errors.New("sync grant registry must be outside the store and its Git directory")
)

// Binding is the physical identity one grant is bound to.
type Binding struct {
	Store  hooks.StoreIdentity `json:"store"`
	GitDir hooks.StoreIdentity `json:"git_dir"`
	Branch string              `json:"branch"`
}

// Destination is the exact remote branch a grant authorizes.
type Destination struct {
	Remote    string `json:"remote"`
	RemoteRef string `json:"remote_ref"`
	URL       string `json:"url"`
}

// Grant authorizes synchronization after every accepted commit of one
// checkout branch with one exact destination.
type Grant struct {
	Binding
	Destination
	MaxAttempts int    `json:"max_attempts"`
	GrantedAt   string `json:"granted_at"`
}

type document struct {
	Version int     `json:"version"`
	Grants  []Grant `json:"grants"`
}

// Registry is the grant file at one controller-owned path.
type Registry struct {
	path string
}

// New returns the registry at path, which must be absolute.
func New(path string) (*Registry, error) {
	if path == "" || !filepath.IsAbs(path) {
		return nil, fmt.Errorf("sync grant registry path must be absolute")
	}
	return &Registry{path: filepath.Clean(path)}, nil
}

// Path returns the registry file path.
func (r *Registry) Path() string { return r.path }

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
	return Binding{Store: store, GitDir: gitDir, Branch: repository.HeadRef}, nil
}

// Lookup returns the grant for binding, or nil when there is none.
func (r *Registry) Lookup(binding Binding) (*Grant, error) {
	if err := r.ensureExternal(binding); err != nil {
		return nil, err
	}
	current, _, err := r.read()
	if err != nil {
		return nil, err
	}
	if index := current.find(binding); index >= 0 {
		grant := current.Grants[index]
		return &grant, nil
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
	return r.update(ctx, func(current *document) bool {
		index := current.find(grant.Binding)
		if index >= 0 {
			existing := current.Grants[index]
			if existing.Destination == grant.Destination && existing.MaxAttempts == grant.MaxAttempts {
				return false
			}
			current.Grants[index] = grant
			return true
		}
		current.Grants = append(current.Grants, grant)
		return true
	})
}

// Remove deletes the grant for binding. It reports whether one existed.
func (r *Registry) Remove(ctx context.Context, binding Binding) (bool, error) {
	if err := r.ensureExternal(binding); err != nil {
		return false, err
	}
	return r.update(ctx, func(current *document) bool {
		index := current.find(binding)
		if index < 0 {
			return false
		}
		current.Grants = append(current.Grants[:index], current.Grants[index+1:]...)
		return true
	})
}

// Validate checks one grant's closed shape.
func (g Grant) Validate() error {
	switch {
	case !validIdentity(g.Store) || !validIdentity(g.GitDir):
		return fmt.Errorf("%w: invalid physical identity", ErrMalformed)
	case !validRef(g.Branch, "refs/heads/") || !validRef(g.RemoteRef, "refs/heads/"):
		return fmt.Errorf("%w: invalid branch", ErrMalformed)
	case g.Remote == "" || !utf8.ValidString(g.Remote) || strings.ContainsAny(g.Remote, "\x00\r\n") || strings.HasPrefix(g.Remote, "-"):
		return fmt.Errorf("%w: invalid remote name", ErrMalformed)
	case g.URL == "" || !utf8.ValidString(g.URL) || strings.ContainsAny(g.URL, "\x00\r\n"):
		return fmt.Errorf("%w: invalid remote URL", ErrMalformed)
	case g.MaxAttempts < 1 || g.MaxAttempts > MaxAttemptsLimit:
		return fmt.Errorf("%w: max_attempts must be between 1 and %d", ErrMalformed, MaxAttemptsLimit)
	}
	if _, err := time.Parse(time.RFC3339, g.GrantedAt); err != nil {
		return fmt.Errorf("%w: invalid granted_at", ErrMalformed)
	}
	return nil
}

func validIdentity(identity hooks.StoreIdentity) bool {
	return identity.Path != "" && filepath.IsAbs(identity.Path) && filepath.Clean(identity.Path) == identity.Path && len(identity.FileID) == 64
}

func validRef(ref, prefix string) bool {
	return strings.HasPrefix(ref, prefix) && len(ref) > len(prefix) && utf8.ValidString(ref) && !strings.ContainsAny(ref, "\x00\r\n ")
}

func (d document) find(binding Binding) int {
	for index, grant := range d.Grants {
		if grant.Binding == binding {
			return index
		}
	}
	return -1
}

func (r *Registry) ensureExternal(binding Binding) error {
	for _, root := range []string{binding.Store.Path, binding.GitDir.Path} {
		if root == "" {
			continue
		}
		relative, err := filepath.Rel(root, r.path)
		if err != nil {
			return err
		}
		if relative == "." || relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return ErrInsideStore
		}
	}
	return nil
}

func (r *Registry) read() (document, []byte, error) {
	data, err := os.ReadFile(r.path)
	if errors.Is(err, os.ErrNotExist) {
		return document{Version: documentVersion, Grants: []Grant{}}, nil, nil
	}
	if err != nil {
		return document{}, nil, err
	}
	if len(data) > maxRegistryBytes {
		return document{}, nil, fmt.Errorf("%w: file is too large", ErrMalformed)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var decoded document
	if err := decoder.Decode(&decoded); err != nil {
		return document{}, nil, fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	if decoder.More() {
		return document{}, nil, fmt.Errorf("%w: trailing data", ErrMalformed)
	}
	if decoded.Version != documentVersion || decoded.Grants == nil {
		return document{}, nil, fmt.Errorf("%w: unsupported version", ErrMalformed)
	}
	seen := make(map[Binding]struct{}, len(decoded.Grants))
	for _, grant := range decoded.Grants {
		if err := grant.Validate(); err != nil {
			return document{}, nil, err
		}
		if _, duplicate := seen[grant.Binding]; duplicate {
			return document{}, nil, fmt.Errorf("%w: duplicate grant", ErrMalformed)
		}
		seen[grant.Binding] = struct{}{}
	}
	return decoded, data, nil
}

func (r *Registry) update(ctx context.Context, mutate func(*document) bool) (bool, error) {
	directory := filepath.Dir(r.path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return false, err
	}
	lock, err := advisorylock.Acquire(ctx, r.path+".lock", "sync grant update", lockWait)
	if err != nil {
		return false, err
	}
	defer lock.Release()
	current, _, err := r.read()
	if err != nil {
		return false, err
	}
	if !mutate(&current) {
		return false, nil
	}
	sort.Slice(current.Grants, func(i, j int) bool {
		left, right := current.Grants[i].Binding, current.Grants[j].Binding
		if left.Store.Path != right.Store.Path {
			return left.Store.Path < right.Store.Path
		}
		return left.Branch < right.Branch
	})
	encoded, err := json.MarshalIndent(current, "", "  ")
	if err != nil {
		return false, err
	}
	encoded = append(encoded, '\n')
	temporary, err := os.CreateTemp(directory, ".engram-sync-grants-*")
	if err != nil {
		return false, err
	}
	name := temporary.Name()
	defer os.Remove(name)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return false, err
	}
	if _, err := temporary.Write(encoded); err != nil {
		temporary.Close()
		return false, err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return false, err
	}
	if err := temporary.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(name, r.path); err != nil {
		return false, err
	}
	syncDirectory(directory)
	return true, nil
}
