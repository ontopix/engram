package userconfig

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Names of the rc.12 and rc.13 registries that trust.json replaces.
const (
	LegacyHookTrustFileName  = "hook-trust-v1.json"
	LegacySyncGrantsFileName = "sync-grants-v1.json"
	// MigratedSuffix is appended to a legacy registry once it has been
	// converted. Engram never reads a renamed file for authorization again.
	MigratedSuffix = ".migrated-rc14"
	// MigrationReportFileName records what the automatic migration kept and
	// dropped, so doctor can report it after the command that migrated.
	MigrationReportFileName = "trust-migration-rc14.json"
)

// Migration reports one conversion of legacy registries into trust.json.
// It never includes a remote URL, which may carry credentials.
type Migration struct {
	DryRun          bool            `json:"dry_run"`
	Needed          bool            `json:"needed"`
	Sources         []string        `json:"sources"`
	Kept            []MigratedGrant `json:"kept"`
	Dropped         []MigratedGrant `json:"dropped"`
	CheckoutCreated []string        `json:"checkout_created"`
	Renamed         []string        `json:"renamed"`
	// Ignored lists legacy registries left beside an existing trust.json.
	// They are never read.
	Ignored []string `json:"ignored"`
}

// MigratedGrant is one legacy authorization. Kind is "hooks" (Detail is the
// set digest) or "sync" (Detail is the branch, remote and remote ref).
type MigratedGrant struct {
	Kind   string `json:"kind"`
	Store  string `json:"store"`
	Detail string `json:"detail"`
	Reason string `json:"reason,omitempty"`
}

func newMigration(dryRun bool) Migration {
	return Migration{DryRun: dryRun, Sources: []string{}, Kept: []MigratedGrant{}, Dropped: []MigratedGrant{},
		CheckoutCreated: []string{}, Renamed: []string{}, Ignored: []string{}}
}

type legacyHookDocument struct {
	Version int                `json:"version"`
	Stores  []legacyHookStores `json:"stores"`
}

type legacyHookStores struct {
	Identity FileIdentity      `json:"identity"`
	Grants   []legacyHookGrant `json:"grants"`
}

type legacyHookGrant struct {
	SHA256 string        `json:"sha256"`
	Hooks  []HookProgram `json:"hooks"`
}

type legacySyncDocument struct {
	Version int               `json:"version"`
	Grants  []legacySyncGrant `json:"grants"`
}

type legacySyncGrant struct {
	Store       FileIdentity `json:"store"`
	GitDir      FileIdentity `json:"git_dir"`
	Branch      string       `json:"branch"`
	Checkout    string       `json:"checkout"`
	Remote      string       `json:"remote"`
	RemoteRef   string       `json:"remote_ref"`
	URL         string       `json:"url"`
	MaxAttempts int          `json:"max_attempts"`
	GrantedAt   string       `json:"granted_at"`
}

// legacyFiles returns the existing, not yet migrated legacy registries in
// every legacy directory, hook trust first.
func (t *Trust) legacyFiles() []string {
	found := []string{}
	for _, directory := range t.legacyDirs {
		for _, name := range []string{LegacyHookTrustFileName, LegacySyncGrantsFileName} {
			candidate := filepath.Join(directory, name)
			if candidate == t.path {
				continue
			}
			if info, err := os.Lstat(candidate); err == nil && !info.IsDir() {
				found = append(found, candidate)
			}
		}
	}
	return found
}

// Migrate converts legacy registries into trust.json when trust.json is
// absent. With dryRun it reports the same conversion without creating a
// checkout identifier, writing trust.json or renaming anything.
func (t *Trust) Migrate(ctx context.Context, dryRun bool) (Migration, error) {
	if t == nil {
		return Migration{}, fmt.Errorf("trust.json handle is nil")
	}
	snapshot, err := readTrustFile(t.path)
	if err != nil {
		return Migration{}, err
	}
	legacy := t.legacyFiles()
	if snapshot.info != nil || len(legacy) == 0 {
		result := newMigration(dryRun)
		if snapshot.info != nil {
			result.Ignored = append(result.Ignored, legacy...)
		}
		return result, nil
	}
	if dryRun {
		result, _, err := t.convert(legacy, true)
		return result, err
	}
	_, migration, err := t.update(ctx, func(*TrustDocument) (bool, error) { return false, nil })
	if err != nil {
		return Migration{}, err
	}
	if migration == nil {
		// Another process migrated first; trust.json now exists.
		return newMigration(false), nil
	}
	return *migration, nil
}

func (t *Trust) convert(legacy []string, dryRun bool) (Migration, TrustDocument, error) {
	result := newMigration(dryRun)
	result.Needed = true
	document := emptyDocument()
	now := t.now()
	created := map[string]bool{}
	for _, source := range legacy {
		result.Sources = append(result.Sources, source)
		content, err := readLegacy(source)
		if err != nil {
			return Migration{}, TrustDocument{}, err
		}
		switch filepath.Base(source) {
		case LegacyHookTrustFileName:
			var old legacyHookDocument
			if err := decodeLegacy(content, &old); err != nil || old.Version != 1 || old.Stores == nil {
				return Migration{}, TrustDocument{}, fmt.Errorf("%w: legacy registry %s cannot be migrated: %v", ErrTrustMalformed, source, err)
			}
			for _, stored := range old.Stores {
				clone, reason := legacyClone(stored.Identity.Path, func(current Clone) bool { return current.Store == stored.Identity }, true, dryRun, created)
				for _, grant := range stored.Grants {
					set := HookSet{SHA256: grant.SHA256, Hooks: grant.Hooks, TrustedAt: timestamp(now)}
					if err := set.Validate(); err != nil {
						return Migration{}, TrustDocument{}, fmt.Errorf("legacy registry %s: %w", source, err)
					}
					item := MigratedGrant{Kind: "hooks", Store: stored.Identity.Path, Detail: grant.SHA256}
					if reason != "" {
						item.Reason = reason
						result.Dropped = append(result.Dropped, item)
						continue
					}
					result.Kept = append(result.Kept, item)
					if dryRun {
						continue
					}
					entry := document.Entry(clone, now)
					if !containsHookSet(entry.Hooks, set.SHA256) {
						entry.Hooks = append(entry.Hooks, set)
					}
				}
			}
		case LegacySyncGrantsFileName:
			var old legacySyncDocument
			if err := decodeLegacy(content, &old); err != nil || old.Version != 1 || old.Grants == nil {
				return Migration{}, TrustDocument{}, fmt.Errorf("%w: legacy registry %s cannot be migrated: %v", ErrTrustMalformed, source, err)
			}
			for _, grant := range old.Grants {
				moved := SyncGrant{Branch: grant.Branch, Remote: grant.Remote, RemoteRef: grant.RemoteRef, URL: grant.URL,
					MaxAttempts: grant.MaxAttempts, GrantedAt: grant.GrantedAt}
				if err := moved.Validate(); err != nil {
					return Migration{}, TrustDocument{}, fmt.Errorf("legacy registry %s: %w", source, err)
				}
				item := MigratedGrant{Kind: "sync", Store: grant.Store.Path, Detail: grant.Branch + " -> " + grant.Remote + " " + grant.RemoteRef}
				clone, reason := legacyClone(grant.Store.Path, func(current Clone) bool {
					return current.Checkout == grant.Checkout && current.Store == grant.Store && current.GitDir == grant.GitDir
				}, false, dryRun, created)
				if reason != "" {
					item.Reason = reason
					result.Dropped = append(result.Dropped, item)
					continue
				}
				result.Kept = append(result.Kept, item)
				if dryRun {
					continue
				}
				entry := document.Entry(clone, now)
				replaced := false
				for index := range entry.Sync {
					if entry.Sync[index].Branch == moved.Branch {
						entry.Sync[index], replaced = moved, true
					}
				}
				if !replaced {
					entry.Sync = append(entry.Sync, moved)
				}
			}
		}
	}
	for store := range created {
		result.CheckoutCreated = append(result.CheckoutCreated, store)
	}
	sort.Strings(result.CheckoutCreated)
	document.normalize()
	return result, document, nil
}

// legacyClone identifies the clone at storePath and reports why a legacy
// grant for it must be dropped, or "" when matches accepts it. With create,
// a missing checkout identifier is created first; a dry run only records
// that it would be, and matches then ignores the identifier.
func legacyClone(storePath string, matches func(Clone) bool, create, dryRun bool, created map[string]bool) (Clone, string) {
	store, err := ResolveFileIdentity(storePath)
	if err != nil {
		return Clone{}, "store no longer exists"
	}
	if _, _, err := GitDirs(store.Path); err != nil {
		return Clone{}, "store is not a Git checkout"
	}
	if create && !matches(Clone{Store: store}) {
		// Never write a checkout identifier into an unrelated checkout.
		return Clone{}, "store no longer matches"
	}
	if create && !dryRun {
		made, err := EnsureCheckoutID(store.Path)
		if err != nil {
			return Clone{}, "checkout identifier cannot be created"
		}
		if made {
			created[store.Path] = true
		}
	}
	clone, err := ResolveClone(store.Path)
	if err != nil {
		return Clone{}, "store identity is unavailable"
	}
	if clone.Checkout == "" {
		if !create {
			return Clone{}, "checkout identifier no longer matches"
		}
		// Only a dry run reaches this point.
		created[store.Path] = true
		if !matches(clone) {
			return Clone{}, "store no longer matches"
		}
		return clone, ""
	}
	if !matches(clone) {
		return Clone{}, "store no longer matches"
	}
	return clone, ""
}

func containsHookSet(sets []HookSet, digest string) bool {
	for _, set := range sets {
		if set.SHA256 == digest {
			return true
		}
	}
	return false
}

// readLegacy reads a legacy registry with the rules of trust.json itself:
// its directory must not be writable by other accounts, the file must be a
// real regular file (no symlink), private to its owner, and the opened file
// must be the one inspected. Any failure refuses the whole migration with
// ErrTrustUnsafe rather than importing grants from an untrusted file.
func readLegacy(name string) ([]byte, error) {
	directory := filepath.Dir(name)
	directoryInfo, err := os.Stat(directory)
	if err != nil {
		return nil, err
	}
	if !directoryInfo.IsDir() || !safeDirectoryMode(directoryInfo.Mode()) {
		return nil, fmt.Errorf("%w: legacy registry directory %s is writable by other accounts", ErrTrustUnsafe, directory)
	}
	before, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: legacy registry %s is not a real regular file", ErrTrustUnsafe, name)
	}
	if !privateFileMode(before.Mode()) {
		return nil, fmt.Errorf("%w: legacy registry %s is accessible to other accounts", ErrTrustUnsafe, name)
	}
	file, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(before, opened) || !opened.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: legacy registry %s changed while it was opened", ErrTrustUnsafe, name)
	}
	content, err := io.ReadAll(io.LimitReader(file, 8<<20+1))
	if err != nil {
		return nil, err
	}
	if len(content) > 8<<20 {
		return nil, fmt.Errorf("%w: legacy registry %s is too large", ErrTrustMalformed, name)
	}
	return content, nil
}

func decodeLegacy(content []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}

// retireLegacy renames every converted registry and records the report.
func (t *Trust) retireLegacy(migration *Migration) error {
	var failures []error
	for _, source := range migration.Sources {
		target := source + MigratedSuffix
		for attempt := 2; ; attempt++ {
			if _, err := os.Lstat(target); errors.Is(err, os.ErrNotExist) {
				break
			}
			target = source + MigratedSuffix + "." + strconv.Itoa(attempt)
		}
		if err := os.Rename(source, target); err != nil {
			failures = append(failures, fmt.Errorf("retire legacy registry %s: %w", source, err))
			continue
		}
		migration.Renamed = append(migration.Renamed, target)
		_ = syncDirectory(filepath.Dir(source))
	}
	report, err := json.MarshalIndent(migration, "", "  ")
	if err == nil {
		err = writePrivateFile(filepath.Join(filepath.Dir(t.path), MigrationReportFileName), append(report, '\n'))
	}
	if err != nil {
		failures = append(failures, fmt.Errorf("record migration report: %w", err))
	}
	return errors.Join(failures...)
}

func writePrivateFile(name string, content []byte) error {
	staging, err := os.CreateTemp(filepath.Dir(name), ".engram-*")
	if err != nil {
		return err
	}
	stagingName := staging.Name()
	defer os.Remove(stagingName)
	if err := staging.Chmod(0o600); err != nil {
		staging.Close()
		return err
	}
	if _, err := staging.Write(content); err != nil {
		staging.Close()
		return err
	}
	if err := staging.Sync(); err != nil {
		staging.Close()
		return err
	}
	if err := staging.Close(); err != nil {
		return err
	}
	if err := os.Rename(stagingName, name); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(name))
}

// Leftovers lists migration residue in every legacy directory: legacy
// registries that were never converted because trust.json already existed,
// renamed registries, and the migration report. It also returns the grants
// the recorded migration dropped.
func (t *Trust) Leftovers() (files []string, dropped []MigratedGrant, err error) {
	files = []string{}
	dropped = []MigratedGrant{}
	for _, directory := range t.legacyDirs {
		entries, readErr := os.ReadDir(directory)
		if errors.Is(readErr, os.ErrNotExist) {
			continue
		}
		if readErr != nil {
			return nil, nil, readErr
		}
		for _, entry := range entries {
			name := entry.Name()
			for _, legacy := range []string{LegacyHookTrustFileName, LegacySyncGrantsFileName} {
				if name == legacy || strings.HasPrefix(name, legacy+MigratedSuffix) {
					files = append(files, filepath.Join(directory, name))
				}
			}
			if name == MigrationReportFileName {
				files = append(files, filepath.Join(directory, name))
			}
		}
	}
	reportName := filepath.Join(filepath.Dir(t.path), MigrationReportFileName)
	if content, readErr := readSmallFile(reportName, maxTrustBytes); readErr == nil {
		var report Migration
		if json.Unmarshal(content, &report) == nil {
			dropped = append(dropped, report.Dropped...)
		}
	}
	sort.Strings(files)
	return files, dropped, nil
}
