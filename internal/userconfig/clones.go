package userconfig

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// SetEncryption records privateKey, made absolute, and passwordEnv as the
// default key of the clone rooted at storeRoot, in the default trust.json.
func SetEncryption(storeRoot, privateKey, passwordEnv string) error {
	trust, err := DefaultTrust()
	if err != nil {
		return err
	}
	_, err = trust.SetEncryption(context.Background(), storeRoot, privateKey, passwordEnv)
	return err
}

// Encryption returns the per-clone default key of the clone rooted at
// storeRoot from the default trust.json. ok is false when the clone has
// none. config.yaml is not consulted.
func Encryption(storeRoot string) (privateKey, passwordEnv string, ok bool, err error) {
	trust, err := DefaultTrust()
	if err != nil {
		return "", "", false, err
	}
	setting, err := trust.Encryption(storeRoot)
	if err != nil || setting == nil {
		return "", "", false, err
	}
	return setting.PrivateKey, setting.PasswordEnv, true, nil
}

// UnsetEncryption removes the per-clone default key of the clone rooted at
// storeRoot from the default trust.json.
func UnsetEncryption(storeRoot string) error {
	trust, err := DefaultTrust()
	if err != nil {
		return err
	}
	_, err = trust.UnsetEncryption(context.Background(), storeRoot)
	return err
}

// DefaultEncryption resolves the default key of the clone rooted at
// storeRoot below flags and environment, which the caller handles: the
// per-clone setting in trust.json (source "clone"), else config.yaml
// (source "user"), else nothing (source ""). passwordEnv comes from the same
// source as privateKey, except that a per-clone key without a variable
// takes the variable from config.yaml.
func DefaultEncryption(storeRoot string) (privateKey, passwordEnv, source string, err error) {
	trust, err := DefaultTrust()
	if err != nil {
		return "", "", "", err
	}
	preferences, err := LoadPreferences()
	if err != nil {
		return "", "", "", err
	}
	return trust.DefaultEncryption(storeRoot, preferences)
}

// DefaultEncryption is the package-level DefaultEncryption against this
// trust file and the given preferences.
func (t *Trust) DefaultEncryption(storeRoot string, preferences Preferences) (privateKey, passwordEnv, source string, err error) {
	setting, err := t.Encryption(storeRoot)
	if err != nil {
		return "", "", "", err
	}
	if setting != nil {
		passwordEnv = setting.PasswordEnv
		if passwordEnv == "" {
			passwordEnv = preferences.EncryptionPasswordEnv.Value
		}
		return setting.PrivateKey, passwordEnv, SourceClone, nil
	}
	if preferences.EncryptionPrivateKey.Set() {
		return preferences.EncryptionPrivateKey.Value, preferences.EncryptionPasswordEnv.Value, SourceUser, nil
	}
	return "", "", "", nil
}

// SetEncryption records the clone's default key and reports whether
// trust.json changed. It creates the checkout identifier when missing.
func (t *Trust) SetEncryption(ctx context.Context, storeRoot, privateKey, passwordEnv string) (bool, error) {
	if privateKey == "" {
		return false, errors.New("private key path is empty")
	}
	if home, err := os.UserHomeDir(); err == nil {
		if expanded, expandErr := ExpandHome(privateKey, home); expandErr == nil {
			privateKey = expanded
		}
	}
	absolute, err := filepath.Abs(privateKey)
	if err != nil {
		return false, err
	}
	absolute = filepath.Clean(absolute)
	if passwordEnv != "" {
		if err := ValidatePasswordEnv(passwordEnv); err != nil {
			return false, err
		}
	}
	clone, err := EstablishClone(storeRoot)
	if err != nil {
		return false, err
	}
	if err := t.ensureOutsideClone(clone); err != nil {
		return false, err
	}
	setting := EncryptionDefault{PrivateKey: absolute, PasswordEnv: passwordEnv, SetAt: timestamp(t.now())}
	if err := setting.Validate(); err != nil {
		return false, err
	}
	return t.Update(ctx, func(document *TrustDocument) (bool, error) {
		entry := document.Entry(clone, t.now())
		if current := entry.Encryption; current != nil && current.PrivateKey == setting.PrivateKey && current.PasswordEnv == setting.PasswordEnv {
			return false, nil
		}
		entry.Encryption = &setting
		return true, nil
	})
}

// Encryption returns the clone's per-clone default key, or nil.
func (t *Trust) Encryption(storeRoot string) (*EncryptionDefault, error) {
	entry, err := t.Lookup(storeRoot)
	if err != nil || entry == nil || entry.Encryption == nil {
		return nil, err
	}
	setting := *entry.Encryption
	return &setting, nil
}

// UnsetEncryption removes the clone's default key and reports whether one
// existed.
func (t *Trust) UnsetEncryption(ctx context.Context, storeRoot string) (bool, error) {
	clone, err := t.resolveExternal(storeRoot)
	if err != nil || clone.Checkout == "" {
		return false, err
	}
	return t.Update(ctx, func(document *TrustDocument) (bool, error) {
		index := document.Find(clone)
		if index < 0 || document.Clones[index].Encryption == nil {
			return false, nil
		}
		document.Clones[index].Encryption = nil
		return true, nil
	})
}

// Lookup returns a copy of the entry of the clone rooted at storeRoot, or
// nil. It writes nothing except a pending migration.
func (t *Trust) Lookup(storeRoot string) (*CloneEntry, error) {
	// Read first: a pending migration may create this clone's checkout
	// identifier.
	if _, err := t.Read(); err != nil {
		return nil, err
	}
	clone, err := t.resolveExternal(storeRoot)
	if err != nil {
		return nil, err
	}
	return t.LookupClone(clone)
}

// LookupClone returns a copy of clone's entry, or nil.
func (t *Trust) LookupClone(clone Clone) (*CloneEntry, error) {
	if err := t.ensureOutsideClone(clone); err != nil {
		return nil, err
	}
	document, err := t.Read()
	if err != nil {
		return nil, err
	}
	if clone.Checkout == "" {
		return nil, nil
	}
	index := document.Find(clone)
	if index < 0 {
		return nil, nil
	}
	entry := document.Clones[index]
	return &entry, nil
}

func (t *Trust) resolveExternal(storeRoot string) (Clone, error) {
	clone, err := ResolveClone(storeRoot)
	if err != nil {
		return Clone{}, err
	}
	if err := t.ensureOutsideClone(clone); err != nil {
		return Clone{}, err
	}
	return clone, nil
}

// RevokeClone removes the whole entry of the clone rooted at storeRoot:
// hook trust, synchronization grants and default key. It returns the
// removed entry, or nil when there was none.
func (t *Trust) RevokeClone(ctx context.Context, storeRoot string) (*CloneEntry, error) {
	clone, err := t.resolveExternal(storeRoot)
	if err != nil || clone.Checkout == "" {
		return nil, err
	}
	var removed *CloneEntry
	_, err = t.Update(ctx, func(document *TrustDocument) (bool, error) {
		index := document.Find(clone)
		if index < 0 {
			return false, nil
		}
		entry := document.Clones[index]
		removed = &entry
		document.Clones = append(document.Clones[:index], document.Clones[index+1:]...)
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	return removed, nil
}

// EntryStatus is one trust.json entry with whether its clone still
// matches. Stale entries apply to nothing and can be pruned.
type EntryStatus struct {
	Entry  CloneEntry
	Stale  bool
	Reason string
}

// Inspect reports every entry and whether its clone still matches: the
// store path exists with the same file_id, the Git directory is the same
// object, and the checkout identifier is the recorded one.
func (t *Trust) Inspect() ([]EntryStatus, error) {
	document, err := t.Read()
	if err != nil {
		return nil, err
	}
	statuses := make([]EntryStatus, 0, len(document.Clones))
	for _, entry := range document.Clones {
		reason := staleReason(entry)
		statuses = append(statuses, EntryStatus{Entry: entry, Stale: reason != "", Reason: reason})
	}
	return statuses, nil
}

func staleReason(entry CloneEntry) string {
	if _, err := os.Lstat(entry.Store.Path); errors.Is(err, os.ErrNotExist) {
		return "store no longer exists"
	}
	clone, err := ResolveClone(entry.Store.Path)
	switch {
	case errors.Is(err, ErrNotCheckout):
		return "store is no longer a Git checkout"
	case err != nil:
		return "store identity is unavailable"
	case clone.Store != entry.Store:
		return "store was replaced (file_id changed)"
	case clone.GitDir != entry.GitDir:
		return "Git directory changed"
	case clone.Checkout != entry.Checkout:
		return "checkout identifier changed"
	}
	return ""
}

// PruneResult lists the entries Prune removed (or would remove).
type PruneResult struct {
	DryRun  bool
	Removed []EntryStatus
	Kept    int
}

// Prune removes every entry whose clone no longer matches. It never removes
// an entry whose clone still matches.
func (t *Trust) Prune(ctx context.Context, dryRun bool) (PruneResult, error) {
	result := PruneResult{DryRun: dryRun, Removed: []EntryStatus{}}
	statuses, err := t.Inspect()
	if err != nil {
		return PruneResult{}, err
	}
	stale := map[string]EntryStatus{}
	for _, status := range statuses {
		if status.Stale {
			stale[cloneKey(status.Entry)] = status
		}
	}
	if dryRun {
		for _, status := range statuses {
			if status.Stale {
				result.Removed = append(result.Removed, status)
			} else {
				result.Kept++
			}
		}
		return result, nil
	}
	_, err = t.Update(ctx, func(document *TrustDocument) (bool, error) {
		kept := document.Clones[:0]
		for _, entry := range document.Clones {
			status, wasStale := stale[cloneKey(entry)]
			// Re-check under the lock: a clone that matches again is kept.
			if wasStale && staleReason(entry) != "" {
				result.Removed = append(result.Removed, status)
				continue
			}
			kept = append(kept, entry)
		}
		result.Kept = len(kept)
		document.Clones = kept
		return len(result.Removed) > 0, nil
	})
	if err != nil {
		return PruneResult{}, err
	}
	sort.Slice(result.Removed, func(i, j int) bool { return cloneKey(result.Removed[i].Entry) < cloneKey(result.Removed[j].Entry) })
	return result, nil
}

// Describe is a one-line summary of what an entry authorizes, without
// remote URLs.
func (entry CloneEntry) Describe() string {
	parts := []string{}
	if count := len(entry.Hooks); count > 0 {
		parts = append(parts, fmt.Sprintf("%d hook set(s)", count))
	}
	for _, grant := range entry.Sync {
		parts = append(parts, fmt.Sprintf("sync %s -> %s %s", grant.Branch, grant.Remote, grant.RemoteRef))
	}
	if entry.Encryption != nil {
		parts = append(parts, "default key")
	}
	return strings.Join(parts, ", ")
}
