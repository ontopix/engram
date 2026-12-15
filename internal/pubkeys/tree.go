package pubkeys

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strings"
)

const maxEffective = 256

var (
	keyDir   = regexp.MustCompile(`(^|/)\.engram/pubkeys(/|$)`)
	keyFile  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}\.pub$`)
	errPath  = errors.New("pubkeys: expected a direct, correctly named .pub file")
	errReuse = errors.New("pubkeys: key component belongs to another pair")
	errLimit = errors.New("pubkeys: effective set exceeds 256 pairs")
)

// IsKeyPath recognizes a well-formed declaration path. Pass the entire
// namespace to Build so malformed entries cannot disappear during filtering.
func IsKeyPath(path string) bool {
	_, ok, err := declaration(path)
	return ok && err == nil
}

func validPath(path string) bool {
	return path != "." && fs.ValidPath(path) && !strings.ContainsRune(path, 0)
}

// Match the first reserved directory, even if a nested entry itself ends
// in a valid-looking declaration path.
func declaration(path string) (string, bool, error) {
	if !strings.Contains(path, ".engram/pubkeys") {
		return "", false, nil
	}
	loc := keyDir.FindStringIndex(path)
	if loc == nil {
		return "", false, nil
	}
	if !validPath(path) || !keyFile.MatchString(path[loc[1]:]) {
		return "", false, errPath
	}
	return path[:loc[0]], true, nil
}

// Tree stores immutable effective sets, indexed only at real additions.
type Tree struct {
	keys  map[string]Key
	byDir map[string][]string
}

// Build takes root-relative POSIX paths to regular files. Callers must
// reject links and non-regular entries before projecting a snapshot into
// this map. A tree with no root keys is valid for local inspection.
func Build(files map[string][]byte) (*Tree, error) {
	t := &Tree{keys: make(map[string]Key), byDir: make(map[string][]string)}
	declared := make(map[string]map[string]bool)
	recipients := make(map[string]bool)
	signers := make(map[[ed25519.PublicKeySize]byte]bool)
	for path, data := range files {
		dir, ok, err := declaration(path)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		k, err := Parse(data)
		if err != nil {
			return nil, err
		}
		id := fingerprint(data)
		if old, known := t.keys[id]; known {
			if old.Recipient != k.Recipient || !old.Signing.Equal(k.Signing) {
				return nil, errReuse
			}
		} else {
			signer := [ed25519.PublicKeySize]byte(k.Signing)
			if recipients[k.Recipient] || signers[signer] {
				return nil, errReuse
			}
			recipients[k.Recipient], signers[signer] = true, true
			t.keys[id] = k
		}
		if declared[dir] == nil {
			declared[dir] = make(map[string]bool)
		}
		declared[dir][id] = true
		if len(declared[dir]) > maxEffective {
			return nil, errLimit
		}
	}

	// Lexical order visits each ancestor before its descendants. A repeated
	// declaration alone must not create another encryption scope.
	for _, dir := range slices.Sorted(maps.Keys(declared)) {
		set := declared[dir]
		_, inherited := t.lookup(dir)
		for _, id := range inherited {
			set[id] = true
		}
		if len(set) > maxEffective {
			return nil, errLimit
		}
		if len(set) > len(inherited) {
			t.byDir[dir] = slices.Sorted(maps.Keys(set))
		}
	}
	return t, nil
}

// Effective returns the union for dir in fingerprint order. The root is "".
// Returned signing keys are independent copies.
func (t *Tree) Effective(dir string) []Key {
	_, ids := t.lookup(dir)
	var out []Key
	for _, id := range ids {
		k := t.keys[id]
		k.Signing = bytes.Clone(k.Signing)
		out = append(out, k)
	}
	return out
}

// Scopes returns directories with effective additions in lexical order.
func (t *Tree) Scopes() []string {
	return slices.Sorted(maps.Keys(t.byDir))
}

// Scope returns the nearest directory adding keys, including dir itself.
// The empty string denotes either the root scope or no applicable keys.
// Use Effective to distinguish them.
func (t *Tree) Scope(dir string) string {
	scope, _ := t.lookup(dir)
	return scope
}

func (t *Tree) lookup(dir string) (string, []string) {
	if dir != "" && !validPath(dir) {
		return "", nil
	}
	for {
		if ids := t.byDir[dir]; len(ids) != 0 || dir == "" {
			return dir, ids
		}
		if i := strings.LastIndexByte(dir, '/'); i >= 0 {
			dir = dir[:i]
		} else {
			dir = ""
		}
	}
}
