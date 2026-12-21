package userconfig

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ontopix/engram/internal/advisorylock"
)

const (
	trustVersion      = 1
	maxTrustBytes     = 4 << 20
	trustLockSuffix   = ".lock"
	trustStagePattern = ".trust-*.json"
	maxSyncAttempts   = 10
)

// trustLockWait bounds the wait for another command's update of trust.json.
var trustLockWait = 10 * time.Second

var (
	// ErrTrustMalformed means trust.json is not a valid version 1 document.
	// A malformed file blocks every authorization until it is repaired.
	ErrTrustMalformed = errors.New("trust.json is malformed")
	// ErrTrustConcurrent identifies a cooperating update or an observed
	// change to trust.json while an operation was in progress.
	ErrTrustConcurrent = errors.New("trust state changed concurrently")
	// ErrTrustUnsafe identifies trust state writable by another host account
	// or readable outside its owner.
	ErrTrustUnsafe = errors.New("unsafe trust.json permissions")
	// ErrTrustInsideStore means trust.json would live inside a store or its
	// Git directory, where repository content could grant itself authority.
	ErrTrustInsideStore = errors.New("trust.json must be outside the store and its Git directory")
)

// TrustDocument is the closed trust.json schema.
type TrustDocument struct {
	Version int          `json:"version"`
	Clones  []CloneEntry `json:"clones"`
}

// CloneEntry holds every authorization of one clone. It applies only when
// the checkout identifier, the store identity and the Git directory identity
// all match.
type CloneEntry struct {
	Checkout   string             `json:"checkout"`
	Store      FileIdentity       `json:"store"`
	GitDir     FileIdentity       `json:"git_dir"`
	AddedAt    string             `json:"added_at"`
	Hooks      []HookSet          `json:"hooks"`
	Sync       []SyncGrant        `json:"sync"`
	Encryption *EncryptionDefault `json:"encryption,omitempty"`
}

// HookSet is one complete trusted hook set: the digest of the ordered set
// and the path, interpreter and digest of every program. Program bytes are
// never stored.
type HookSet struct {
	SHA256    string        `json:"sha256"`
	Hooks     []HookProgram `json:"hooks"`
	TrustedAt string        `json:"trusted_at"`
}

// HookProgram describes one trusted program.
type HookProgram struct {
	Path        string `json:"path"`
	Interpreter string `json:"interpreter"`
	SHA256      string `json:"sha256"`
}

// SyncGrant authorizes synchronization after every accepted commit of one
// local branch with one exact destination.
type SyncGrant struct {
	Branch      string `json:"branch"`
	Remote      string `json:"remote"`
	RemoteRef   string `json:"remote_ref"`
	URL         string `json:"url"`
	MaxAttempts int    `json:"max_attempts"`
	GrantedAt   string `json:"granted_at"`
}

// EncryptionDefault is a clone's default private key. It names a key file
// and a password variable; it never holds a key or a password.
type EncryptionDefault struct {
	PrivateKey  string `json:"private_key"`
	PasswordEnv string `json:"password_env,omitempty"`
	SetAt       string `json:"set_at"`
}

func (entry CloneEntry) identity() Clone {
	return Clone{Checkout: entry.Checkout, Store: entry.Store, GitDir: entry.GitDir}
}

func (entry CloneEntry) empty() bool {
	return len(entry.Hooks) == 0 && len(entry.Sync) == 0 && entry.Encryption == nil
}

// Find returns the index of clone's entry, or -1.
func (document *TrustDocument) Find(clone Clone) int {
	for index, entry := range document.Clones {
		if clone.Matches(entry) {
			return index
		}
	}
	return -1
}

// Entry returns clone's entry, creating an empty one when it has none.
func (document *TrustDocument) Entry(clone Clone, now time.Time) *CloneEntry {
	if index := document.Find(clone); index >= 0 {
		return &document.Clones[index]
	}
	document.Clones = append(document.Clones, CloneEntry{
		Checkout: clone.Checkout, Store: clone.Store, GitDir: clone.GitDir,
		AddedAt: timestamp(now), Hooks: []HookSet{}, Sync: []SyncGrant{},
	})
	return &document.Clones[len(document.Clones)-1]
}

// normalize drops empty entries and sorts every list into the canonical
// order.
func (document *TrustDocument) normalize() {
	kept := document.Clones[:0]
	for _, entry := range document.Clones {
		if entry.Hooks == nil {
			entry.Hooks = []HookSet{}
		}
		if entry.Sync == nil {
			entry.Sync = []SyncGrant{}
		}
		if !entry.empty() {
			sort.Slice(entry.Hooks, func(i, j int) bool { return entry.Hooks[i].SHA256 < entry.Hooks[j].SHA256 })
			sort.Slice(entry.Sync, func(i, j int) bool { return entry.Sync[i].Branch < entry.Sync[j].Branch })
			kept = append(kept, entry)
		}
	}
	document.Clones = kept
	sort.Slice(document.Clones, func(i, j int) bool { return cloneKey(document.Clones[i]) < cloneKey(document.Clones[j]) })
}

func cloneKey(entry CloneEntry) string {
	return strings.Join([]string{entry.Store.Path, entry.Checkout, entry.Store.FileID, entry.GitDir.Path, entry.GitDir.FileID}, "\x00")
}

func emptyDocument() TrustDocument {
	return TrustDocument{Version: trustVersion, Clones: []CloneEntry{}}
}

func timestamp(now time.Time) string {
	return now.UTC().Truncate(time.Second).Format(time.RFC3339)
}

// Validate checks the closed shape of the whole document.
func (document TrustDocument) Validate() error {
	if document.Version != trustVersion {
		return fmt.Errorf("%w: unsupported version %d", ErrTrustMalformed, document.Version)
	}
	if document.Clones == nil {
		return fmt.Errorf("%w: clones is missing", ErrTrustMalformed)
	}
	for index, entry := range document.Clones {
		if err := entry.validate(); err != nil {
			return fmt.Errorf("clone %d: %w", index, err)
		}
		if index > 0 && cloneKey(document.Clones[index-1]) >= cloneKey(entry) {
			return fmt.Errorf("%w: duplicate or unordered clone entries", ErrTrustMalformed)
		}
	}
	return nil
}

func (entry CloneEntry) validate() error {
	switch {
	case !ValidCheckoutID(entry.Checkout):
		return fmt.Errorf("%w: invalid checkout identifier", ErrTrustMalformed)
	case !entry.Store.valid() || !entry.GitDir.valid():
		return fmt.Errorf("%w: invalid physical identity", ErrTrustMalformed)
	case !validTimestamp(entry.AddedAt):
		return fmt.Errorf("%w: invalid added_at", ErrTrustMalformed)
	case entry.Hooks == nil || entry.Sync == nil:
		return fmt.Errorf("%w: hooks and sync must be present", ErrTrustMalformed)
	case entry.empty():
		return fmt.Errorf("%w: clone entry grants nothing", ErrTrustMalformed)
	}
	for index, set := range entry.Hooks {
		if err := set.Validate(); err != nil {
			return err
		}
		if index > 0 && entry.Hooks[index-1].SHA256 >= set.SHA256 {
			return fmt.Errorf("%w: duplicate or unordered hook sets", ErrTrustMalformed)
		}
	}
	for index, grant := range entry.Sync {
		if err := grant.Validate(); err != nil {
			return err
		}
		if index > 0 && entry.Sync[index-1].Branch >= grant.Branch {
			return fmt.Errorf("%w: duplicate or unordered synchronization grants", ErrTrustMalformed)
		}
	}
	if entry.Encryption != nil {
		if err := entry.Encryption.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// Validate checks one hook set's shape and that its digest is the digest of
// its ordered program descriptions.
func (set HookSet) Validate() error {
	if !validHexDigest(set.SHA256) || len(set.Hooks) == 0 || !validTimestamp(set.TrustedAt) {
		return fmt.Errorf("%w: invalid hook set", ErrTrustMalformed)
	}
	for _, program := range set.Hooks {
		if program.Path == "" || !utf8.ValidString(program.Path) || path.Clean(program.Path) != program.Path ||
			strings.HasPrefix(program.Path, "/") || strings.ContainsAny(program.Path, "\\\x00") ||
			!validInterpreter(program.Interpreter) || !validHexDigest(program.SHA256) {
			return fmt.Errorf("%w: invalid hook program description", ErrTrustMalformed)
		}
	}
	if HookSetDigest(set.Hooks) != set.SHA256 {
		return fmt.Errorf("%w: inconsistent hook set digest", ErrTrustMalformed)
	}
	return nil
}

// HookSetDigest is the set identity digest over the ordered program paths
// and program digests. It matches the hook selection's canonical bytes.
func HookSetDigest(programs []HookProgram) string {
	type item struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
	}
	identity := struct {
		Version int    `json:"version"`
		Hooks   []item `json:"hooks"`
	}{Version: 1, Hooks: make([]item, len(programs))}
	for index, program := range programs {
		identity.Hooks[index] = item{Path: program.Path, SHA256: program.SHA256}
	}
	encoded, err := json.Marshal(identity)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

// Validate checks one synchronization grant's closed shape.
func (grant SyncGrant) Validate() error {
	switch {
	case !validRef(grant.Branch) || !validRef(grant.RemoteRef):
		return fmt.Errorf("%w: invalid branch", ErrTrustMalformed)
	case grant.Remote == "" || !utf8.ValidString(grant.Remote) || strings.ContainsAny(grant.Remote, "\x00\r\n") || strings.HasPrefix(grant.Remote, "-"):
		return fmt.Errorf("%w: invalid remote name", ErrTrustMalformed)
	case grant.URL == "" || !utf8.ValidString(grant.URL) || strings.ContainsAny(grant.URL, "\x00\r\n"):
		return fmt.Errorf("%w: invalid remote URL", ErrTrustMalformed)
	case grant.MaxAttempts < 1 || grant.MaxAttempts > maxSyncAttempts:
		return fmt.Errorf("%w: max_attempts must be between 1 and %d", ErrTrustMalformed, maxSyncAttempts)
	case !validTimestamp(grant.GrantedAt):
		return fmt.Errorf("%w: invalid granted_at", ErrTrustMalformed)
	}
	return nil
}

// Validate checks the default key's closed shape.
func (setting EncryptionDefault) Validate() error {
	if setting.PrivateKey == "" || !utf8.ValidString(setting.PrivateKey) || !filepath.IsAbs(setting.PrivateKey) ||
		filepath.Clean(setting.PrivateKey) != setting.PrivateKey || strings.ContainsAny(setting.PrivateKey, "\x00\r\n") {
		return fmt.Errorf("%w: encryption private_key must be a clean absolute path", ErrTrustMalformed)
	}
	if setting.PasswordEnv != "" {
		if err := ValidatePasswordEnv(setting.PasswordEnv); err != nil {
			return fmt.Errorf("%w: %v", ErrTrustMalformed, err)
		}
	}
	if !validTimestamp(setting.SetAt) {
		return fmt.Errorf("%w: invalid set_at", ErrTrustMalformed)
	}
	return nil
}

func validRef(ref string) bool {
	const prefix = "refs/heads/"
	return strings.HasPrefix(ref, prefix) && len(ref) > len(prefix) && utf8.ValidString(ref) && !strings.ContainsAny(ref, "\x00\r\n ")
}

func validTimestamp(value string) bool {
	_, err := time.Parse(time.RFC3339, value)
	return err == nil
}

func validInterpreter(token string) bool {
	if token == "" {
		return false
	}
	for index := 0; index < len(token); index++ {
		character := token[index]
		if character != '.' && character != '_' && character != '+' && character != '-' &&
			(character < 'a' || character > 'z') && (character < 'A' || character > 'Z') &&
			(character < '0' || character > '9') {
			return false
		}
	}
	return true
}

// EncodeTrust returns the canonical serialization of document.
func EncodeTrust(document TrustDocument) ([]byte, error) {
	if err := document.Validate(); err != nil {
		return nil, err
	}
	var output bytes.Buffer
	encoder := json.NewEncoder(&output)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(document); err != nil {
		return nil, err
	}
	if output.Len() > maxTrustBytes {
		return nil, fmt.Errorf("%w: document exceeds %d bytes", ErrTrustMalformed, maxTrustBytes)
	}
	return output.Bytes(), nil
}

// DecodeTrust parses trust.json strictly: unknown members, trailing data,
// duplicate or unordered entries and any non-canonical serialization make
// it malformed. The canonical check also rules out duplicate JSON members.
func DecodeTrust(content []byte) (TrustDocument, error) {
	if len(content) > maxTrustBytes {
		return TrustDocument{}, fmt.Errorf("%w: file exceeds %d bytes", ErrTrustMalformed, maxTrustBytes)
	}
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	var document TrustDocument
	if err := decoder.Decode(&document); err != nil {
		return TrustDocument{}, fmt.Errorf("%w: %v", ErrTrustMalformed, err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return TrustDocument{}, fmt.Errorf("%w: trailing data", ErrTrustMalformed)
	}
	if err := document.Validate(); err != nil {
		return TrustDocument{}, err
	}
	canonical, err := EncodeTrust(document)
	if err != nil {
		return TrustDocument{}, err
	}
	if !bytes.Equal(canonical, content) {
		return TrustDocument{}, fmt.Errorf("%w: not in canonical serialization", ErrTrustMalformed)
	}
	return document, nil
}

// Effect is the evidence attached to a failed update whose publication may
// already be visible. Durable is false when the rename completed but the
// directory could not be synchronized. RecoveryRequired is kept for the
// hook protocol; the advisory lock never leaves residual state behind.
type Effect struct {
	Durable          bool
	RecoveryRequired bool
}

// EffectError reports an update failure after trust.json was published.
type EffectError struct {
	Effect Effect
	Err    error
}

func (e *EffectError) Error() string {
	if e == nil || e.Err == nil {
		return "trust.json update failed after publication"
	}
	return e.Err.Error()
}

func (e *EffectError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// EffectOf returns the publication evidence carried by err.
func EffectOf(err error) (Effect, bool) {
	var typed *EffectError
	if !errors.As(err, &typed) || typed == nil {
		return Effect{}, false
	}
	return typed.Effect, true
}

// Trust is trust.json at one canonical path, with its lock beside it.
type Trust struct {
	path string
	// legacyDirs are the directories searched for rc.12 and rc.13
	// registries when trust.json is absent.
	legacyDirs []string
	now        func() time.Time

	// Test seams. Production handles leave them nil.
	beforePublish func()
	afterRename   func(string) error
	afterSync     func(string) error
}

// OpenTrust returns the trust file at name, canonicalized through every
// existing ancestor. It creates and writes nothing. When name is the default
// trust path, the migration also searches the rc.13 configuration
// directory.
func OpenTrust(name string) (*Trust, error) {
	if name == "" {
		return nil, fmt.Errorf("trust.json path is empty")
	}
	canonical, err := canonicalFuturePath(name)
	if err != nil {
		return nil, err
	}
	base := filepath.Base(canonical)
	if base == "." || base == string(filepath.Separator) {
		return nil, fmt.Errorf("trust.json path names a directory")
	}
	trust := &Trust{path: canonical, legacyDirs: []string{filepath.Dir(canonical)}, now: time.Now}
	if defaultPath, err := TrustPath(); err == nil {
		if resolved, err := canonicalFuturePath(defaultPath); err == nil && resolved == canonical {
			if former, ok := formerConfigDir(); ok {
				if resolvedFormer, err := canonicalFuturePath(former); err == nil && resolvedFormer != filepath.Dir(canonical) {
					trust.legacyDirs = append(trust.legacyDirs, resolvedFormer)
				}
			}
		}
	}
	return trust, nil
}

// DefaultTrust opens TrustPath().
func DefaultTrust() (*Trust, error) {
	name, err := TrustPath()
	if err != nil {
		return nil, err
	}
	return OpenTrust(name)
}

// Path returns the canonical trust.json path.
func (t *Trust) Path() string {
	if t == nil {
		return ""
	}
	return t.path
}

// EnsureOutside refuses a trust file inside any of roots.
func (t *Trust) EnsureOutside(roots ...string) error {
	current, err := canonicalFuturePath(t.path)
	if err != nil {
		return err
	}
	if current != t.path {
		return fmt.Errorf("%w: trust.json path changed identity", ErrTrustConcurrent)
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		inside, err := within(root, t.path)
		if err != nil {
			continue
		}
		if inside {
			return ErrTrustInsideStore
		}
	}
	return nil
}

func (t *Trust) ensureOutsideClone(clone Clone) error {
	return t.EnsureOutside(clone.Store.Path, clone.GitDir.Path, clone.AdminDir)
}

// Read returns the current document. An absent file is the empty document,
// except that rc.12 and rc.13 registries found beside it are first migrated
// under the lock.
func (t *Trust) Read() (TrustDocument, error) {
	if t == nil {
		return TrustDocument{}, fmt.Errorf("trust.json handle is nil")
	}
	snapshot, err := readTrustFile(t.path)
	if err != nil {
		return TrustDocument{}, err
	}
	if snapshot.info == nil {
		if len(t.legacyFiles()) == 0 {
			return emptyDocument(), nil
		}
		if _, _, err := t.update(context.Background(), func(*TrustDocument) (bool, error) { return false, nil }); err != nil {
			return TrustDocument{}, err
		}
		snapshot, err = readTrustFile(t.path)
		if err != nil {
			return TrustDocument{}, err
		}
		if snapshot.info == nil {
			return emptyDocument(), nil
		}
	}
	return DecodeTrust(snapshot.bytes)
}

// Update applies mutate to the current document under the lock and
// publishes the result atomically when mutate reports a change. It reports
// whether trust.json changed.
func (t *Trust) Update(ctx context.Context, mutate func(*TrustDocument) (bool, error)) (bool, error) {
	if t == nil {
		return false, fmt.Errorf("trust.json handle is nil")
	}
	changed, _, err := t.update(ctx, mutate)
	return changed, err
}

type trustSnapshot struct {
	bytes []byte
	info  os.FileInfo
}

func (t *Trust) update(ctx context.Context, mutate func(*TrustDocument) (bool, error)) (changed bool, migration *Migration, resultErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	directory := filepath.Dir(t.path)
	if err := ensurePrivateDirectory(directory); err != nil {
		return false, nil, err
	}
	lock, err := advisorylock.Acquire(ctx, t.path+trustLockSuffix, "trust update", trustLockWait)
	if err != nil {
		if errors.Is(err, advisorylock.ErrBusy) {
			return false, nil, fmt.Errorf("%w: %w", ErrTrustConcurrent, err)
		}
		return false, nil, err
	}
	defer func() {
		if releaseErr := lock.Release(); releaseErr != nil && resultErr == nil {
			resultErr = fmt.Errorf("release trust.json lock: %w", releaseErr)
		}
	}()

	original, err := readTrustFile(t.path)
	if err != nil {
		return false, nil, err
	}
	var document TrustDocument
	migrated := false
	if original.info == nil {
		document = emptyDocument()
		if legacy := t.legacyFiles(); len(legacy) > 0 {
			result, converted, err := t.convert(legacy, false)
			if err != nil {
				return false, nil, err
			}
			document, migration, migrated = converted, &result, true
		}
	} else if document, err = DecodeTrust(original.bytes); err != nil {
		return false, nil, err
	}
	changed, err = mutate(&document)
	if err != nil {
		return false, nil, err
	}
	if !changed && !migrated {
		return false, nil, nil
	}
	document.normalize()
	encoded, err := EncodeTrust(document)
	if err != nil {
		return false, nil, err
	}
	if t.beforePublish != nil {
		t.beforePublish()
	}
	durable, err := t.publish(original, encoded)
	if err != nil {
		return false, nil, err
	}
	if migration != nil {
		if err := t.retireLegacy(migration); err != nil {
			return false, migration, &EffectError{Effect: Effect{Durable: durable}, Err: err}
		}
	}
	return changed || migrated, migration, nil
}

func (t *Trust) publish(original trustSnapshot, encoded []byte) (bool, error) {
	if current, err := readTrustFile(t.path); err != nil {
		return false, err
	} else if !sameSnapshot(original, current) {
		return false, ErrTrustConcurrent
	}
	directory := filepath.Dir(t.path)
	staging, err := os.CreateTemp(directory, trustStagePattern)
	if err != nil {
		return false, err
	}
	stagingName := staging.Name()
	defer os.Remove(stagingName)
	if err := staging.Chmod(0o600); err != nil {
		staging.Close()
		return false, err
	}
	if _, err := staging.Write(encoded); err != nil {
		staging.Close()
		return false, err
	}
	if err := staging.Sync(); err != nil {
		staging.Close()
		return false, err
	}
	if err := staging.Close(); err != nil {
		return false, err
	}
	if current, err := readTrustFile(t.path); err != nil {
		return false, err
	} else if !sameSnapshot(original, current) {
		return false, ErrTrustConcurrent
	}
	if err := os.Rename(stagingName, t.path); err != nil {
		return false, err
	}
	if t.afterRename != nil {
		if err := t.afterRename(t.path); err != nil {
			return false, &EffectError{Effect: Effect{Durable: false}, Err: err}
		}
	}
	if err := syncDirectory(directory); err != nil {
		return false, &EffectError{Effect: Effect{Durable: false}, Err: err}
	}
	if t.afterSync != nil {
		if err := t.afterSync(t.path); err != nil {
			return true, &EffectError{Effect: Effect{Durable: true}, Err: err}
		}
	}
	return true, nil
}

func sameSnapshot(left, right trustSnapshot) bool {
	if !bytes.Equal(left.bytes, right.bytes) || (left.info == nil) != (right.info == nil) {
		return false
	}
	if left.info == nil {
		return true
	}
	return os.SameFile(left.info, right.info) && left.info.Mode().Perm() == right.info.Mode().Perm()
}

func readTrustFile(name string) (trustSnapshot, error) {
	before, err := os.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return trustSnapshot{}, nil
	}
	if err != nil {
		return trustSnapshot{}, err
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
		return trustSnapshot{}, fmt.Errorf("%w: %s is not a real regular file", ErrTrustMalformed, name)
	}
	if !privateFileMode(before.Mode()) {
		return trustSnapshot{}, fmt.Errorf("%w: %s must not be accessible to other accounts", ErrTrustUnsafe, name)
	}
	file, err := os.Open(name)
	if err != nil {
		return trustSnapshot{}, err
	}
	opened, err := file.Stat()
	if err != nil {
		file.Close()
		return trustSnapshot{}, err
	}
	if !os.SameFile(before, opened) {
		file.Close()
		return trustSnapshot{}, ErrTrustConcurrent
	}
	content, readErr := io.ReadAll(io.LimitReader(file, maxTrustBytes+1))
	closeErr := file.Close()
	if readErr != nil {
		return trustSnapshot{}, readErr
	}
	if closeErr != nil {
		return trustSnapshot{}, closeErr
	}
	if len(content) > maxTrustBytes {
		return trustSnapshot{}, fmt.Errorf("%w: file exceeds %d bytes", ErrTrustMalformed, maxTrustBytes)
	}
	after, err := os.Lstat(name)
	if err != nil || after.Mode()&os.ModeSymlink != 0 || !os.SameFile(opened, after) || before.Mode().Perm() != after.Mode().Perm() {
		return trustSnapshot{}, ErrTrustConcurrent
	}
	return trustSnapshot{bytes: content, info: opened}, nil
}

func ensurePrivateDirectory(directory string) error {
	missing := []string{}
	current := filepath.Clean(directory)
	for {
		info, err := os.Lstat(current)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("trust.json parent %s is not a directory", current)
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		missing = append(missing, current)
		parent := filepath.Dir(current)
		if parent == current {
			return err
		}
		current = parent
	}
	for index := len(missing) - 1; index >= 0; index-- {
		name := missing[index]
		if err := os.Mkdir(name, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		// trust.json cannot be durable unless every newly created ancestor
		// is durable too.
		if err := syncDirectory(filepath.Dir(name)); err != nil {
			return err
		}
	}
	info, err := os.Lstat(directory)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("trust.json parent %s is not a real directory", directory)
	}
	if !safeDirectoryMode(info.Mode()) {
		return fmt.Errorf("%w: %s is writable by other accounts", ErrTrustUnsafe, directory)
	}
	return nil
}
