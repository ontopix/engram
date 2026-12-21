package userconfig

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

var (
	// ErrPhysicalIdentity means a store or Git directory could not be bound to
	// a stable host filesystem object.
	ErrPhysicalIdentity = errors.New("physical store identity unavailable")
	// ErrNotCheckout means the store root has no Git directory of its own, so
	// no clone identity exists for it.
	ErrNotCheckout = errors.New("store is not a Git checkout")
)

// FileIdentity binds a canonical physical location to the directory object
// at that location. A move changes Path; a copy or recreation changes
// FileID. Symlink aliases resolve to the same identity.
type FileIdentity struct {
	Path   string `json:"path"`
	FileID string `json:"file_id"`
}

// ResolveFileIdentity resolves aliases, proves the target is a real
// directory, and captures its persistent filesystem identity.
func ResolveFileIdentity(name string) (FileIdentity, error) {
	if name == "" {
		return FileIdentity{}, fmt.Errorf("%w: empty path", ErrPhysicalIdentity)
	}
	absolute, err := filepath.Abs(name)
	if err != nil {
		return FileIdentity{}, err
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return FileIdentity{}, err
	}
	canonical = filepath.Clean(canonical)
	if !utf8.ValidString(canonical) {
		return FileIdentity{}, fmt.Errorf("%w: path is not UTF-8", ErrPhysicalIdentity)
	}
	info, err := os.Lstat(canonical)
	if err != nil {
		return FileIdentity{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return FileIdentity{}, fmt.Errorf("%w: %s is not a real directory", ErrPhysicalIdentity, canonical)
	}
	handle, err := os.Open(canonical)
	if err != nil {
		return FileIdentity{}, err
	}
	defer handle.Close()
	opened, err := handle.Stat()
	if err != nil {
		return FileIdentity{}, err
	}
	current, err := os.Stat(canonical)
	if err != nil {
		return FileIdentity{}, err
	}
	if !opened.IsDir() || !os.SameFile(opened, current) {
		return FileIdentity{}, fmt.Errorf("%w: directory changed while resolving identity", ErrTrustConcurrent)
	}
	physical, ok := persistentFileID(handle, opened)
	if !ok {
		return FileIdentity{}, ErrPhysicalIdentity
	}
	digest := sha256.Sum256([]byte(physical))
	return FileIdentity{Path: canonical, FileID: hex.EncodeToString(digest[:])}, nil
}

func (identity FileIdentity) valid() bool {
	return identity.Path != "" && utf8.ValidString(identity.Path) && filepath.IsAbs(identity.Path) &&
		filepath.Clean(identity.Path) == identity.Path && validHexDigest(identity.FileID)
}

// Clone is the identity of one checkout: its random checkout identifier, the
// physical store directory and the physical common Git directory. A trust
// entry applies only when all three match.
type Clone struct {
	Checkout string
	Store    FileIdentity
	GitDir   FileIdentity
	// AdminDir is the checkout's own Git directory, where the checkout
	// identifier lives. It equals GitDir.Path except in a linked worktree.
	AdminDir string
}

// ResolveClone identifies the checkout rooted at storeRoot without writing
// anything. Checkout is empty when the checkout has no identifier yet.
func ResolveClone(storeRoot string) (Clone, error) {
	store, err := ResolveFileIdentity(storeRoot)
	if err != nil {
		return Clone{}, fmt.Errorf("resolve store identity: %w", err)
	}
	admin, common, err := GitDirs(store.Path)
	if err != nil {
		return Clone{}, err
	}
	gitDir, err := ResolveFileIdentity(common)
	if err != nil {
		return Clone{}, fmt.Errorf("resolve Git directory identity: %w", err)
	}
	checkout, err := ReadCheckoutID(admin)
	if err != nil {
		return Clone{}, err
	}
	return Clone{Checkout: checkout, Store: store, GitDir: gitDir, AdminDir: admin}, nil
}

// EstablishClone is ResolveClone for granting: it first creates the
// checkout identifier when the checkout has none.
func EstablishClone(storeRoot string) (Clone, error) {
	if _, err := EnsureCheckoutID(storeRoot); err != nil {
		return Clone{}, err
	}
	return ResolveClone(storeRoot)
}

// EnsureCheckoutID creates the checkout identifier of the checkout rooted
// at storeRoot when it has none, and reports whether it created one.
func EnsureCheckoutID(storeRoot string) (bool, error) {
	absolute, err := filepath.Abs(storeRoot)
	if err != nil {
		return false, err
	}
	admin, _, err := GitDirs(absolute)
	if err != nil {
		return false, err
	}
	return CreateCheckoutID(admin)
}

// Matches reports whether entry belongs to exactly this clone.
func (c Clone) Matches(entry CloneEntry) bool {
	return c.Checkout != "" && entry.Checkout == c.Checkout && entry.Store == c.Store && entry.GitDir == c.GitDir
}

// GitDirs returns the checkout's own Git directory and its common Git
// directory for the worktree rooted at storeRoot. It reads the filesystem
// as Git does: a .git directory, or a .git file naming the directory, whose
// commondir file names the common directory of a linked worktree.
func GitDirs(storeRoot string) (admin, common string, err error) {
	dotGit := filepath.Join(storeRoot, ".git")
	info, err := os.Lstat(dotGit)
	if errors.Is(err, os.ErrNotExist) {
		return "", "", fmt.Errorf("%w: %s has no .git", ErrNotCheckout, storeRoot)
	}
	if err != nil {
		return "", "", err
	}
	switch {
	case info.IsDir():
		admin = dotGit
	case info.Mode().IsRegular():
		target, readErr := readGitLink(dotGit, "gitdir: ")
		if readErr != nil {
			return "", "", readErr
		}
		admin = target
		if !filepath.IsAbs(admin) {
			admin = filepath.Join(storeRoot, admin)
		}
	default:
		return "", "", fmt.Errorf("%w: %s is neither a directory nor a gitdir file", ErrNotCheckout, dotGit)
	}
	admin = filepath.Clean(admin)
	common = admin
	commondir := filepath.Join(admin, "commondir")
	if _, statErr := os.Lstat(commondir); statErr == nil {
		target, readErr := readGitLink(commondir, "")
		if readErr != nil {
			return "", "", readErr
		}
		common = target
		if !filepath.IsAbs(common) {
			common = filepath.Join(admin, common)
		}
		common = filepath.Clean(common)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", "", statErr
	}
	return admin, common, nil
}

func readGitLink(name, prefix string) (string, error) {
	file, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer file.Close()
	line, err := bufio.NewReader(io.LimitReader(file, 8192)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	line = strings.TrimRight(line, "\r\n")
	if !strings.HasPrefix(line, prefix) || len(line) == len(prefix) {
		return "", fmt.Errorf("%w: %s is malformed", ErrNotCheckout, name)
	}
	return line[len(prefix):], nil
}

// CheckoutIDName is the checkout identifier's file below a worktree's own
// Git directory. Git never transfers it, so no clone of the store's history
// can carry it; a cp -r copy carries it but not the directory identities.
var CheckoutIDName = filepath.Join("engram", "sync", "checkout-id")

// ReadCheckoutID returns the checkout identifier stored below adminDir, or
// the empty string when there is none.
func ReadCheckoutID(adminDir string) (string, error) {
	name := filepath.Join(adminDir, CheckoutIDName)
	data, err := readSmallFile(name, 256)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read checkout identifier: %w", err)
	}
	value := strings.TrimSpace(string(data))
	if !ValidCheckoutID(value) {
		return "", fmt.Errorf("checkout identifier %s is malformed", name)
	}
	return value, nil
}

// CreateCheckoutID creates the random checkout identifier below adminDir
// when it is absent, and reports whether it created it.
func CreateCheckoutID(adminDir string) (bool, error) {
	name := filepath.Join(adminDir, CheckoutIDName)
	if _, err := os.Lstat(name); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("inspect checkout identifier: %w", err)
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return false, fmt.Errorf("create checkout identifier: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return false, fmt.Errorf("create checkout identifier: %w", err)
	}
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		// A concurrent command created it first; theirs is as good as ours.
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("create checkout identifier: %w", err)
	}
	_, writeErr := file.WriteString(hex.EncodeToString(random[:]) + "\n")
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		_ = os.Remove(name)
		return false, fmt.Errorf("create checkout identifier: %w", err)
	}
	return true, nil
}

// ValidCheckoutID reports whether value is 64 lowercase hexadecimal digits.
func ValidCheckoutID(value string) bool {
	return validHexDigest(value)
}

func validHexDigest(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	decoded, err := hex.DecodeString(value)
	return err == nil && hex.EncodeToString(decoded) == value
}

func readSmallFile(name string, limit int64) ([]byte, error) {
	file, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", name, limit)
	}
	return data, nil
}

// canonicalFuturePath resolves every existing ancestor of name, so a
// symlink cannot disguise a configuration path inside a store.
func canonicalFuturePath(name string) (string, error) {
	absolute, err := filepath.Abs(name)
	if err != nil {
		return "", err
	}
	absolute = filepath.Clean(absolute)
	cursor := absolute
	var suffix []string
	for {
		_, statErr := os.Lstat(cursor)
		if statErr == nil {
			resolved, resolveErr := filepath.EvalSymlinks(cursor)
			if resolveErr != nil {
				return "", resolveErr
			}
			for index := len(suffix) - 1; index >= 0; index-- {
				resolved = filepath.Join(resolved, suffix[index])
			}
			return filepath.Clean(resolved), nil
		}
		if !errors.Is(statErr, os.ErrNotExist) {
			return "", statErr
		}
		parent := filepath.Dir(cursor)
		if parent == cursor {
			return "", statErr
		}
		suffix = append(suffix, filepath.Base(cursor))
		cursor = parent
	}
}

func within(root, name string) (bool, error) {
	relative, err := filepath.Rel(root, name)
	if err != nil {
		return false, err
	}
	return relative == "." || relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)), nil
}
