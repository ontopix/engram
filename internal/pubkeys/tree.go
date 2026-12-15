package pubkeys

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"io/fs"
	"maps"
	"path"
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
	dir := path[:loc[0]]
	if !validPath(path) || !keyFile.MatchString(path[loc[1]:]) {
		return dir, false, errPath
	}
	return dir, true, nil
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
	tree, diagnostics := BuildWithDiagnostics(files)
	if len(diagnostics) != 0 {
		return nil, diagnostics[0].Err
	}
	return tree, nil
}

// Diagnostic identifies one E111 subject. Err never contains declaration bytes.
type Diagnostic struct {
	Path string
	Err  error
}

// BuildWithDiagnostics applies the same checks as Build and reports every
// independently evaluable violation, once per path in lexical order. It
// returns no tree when any diagnostic is present.
func BuildWithDiagnostics(files map[string][]byte) (*Tree, []Diagnostic) {
	t := &Tree{keys: make(map[string]Key), byDir: make(map[string][]string)}
	declared := make(map[string]map[string]bool)
	recipients := make(map[string]string)
	signers := make(map[[ed25519.PublicKeySize]byte]string)
	reused := make(map[string]bool)
	byFile := make(map[string]string)
	issues := make(map[string]error)
	for name, data := range files {
		dir, ok, err := declaration(name)
		if err != nil {
			issues[path.Join(dir, ".engram/pubkeys")] = err
			continue
		}
		if !ok {
			continue
		}
		k, err := Parse(data)
		if err != nil {
			issues[name] = err
			continue
		}
		id := fingerprint(data)
		byFile[name] = id
		if old, known := t.keys[id]; known {
			if old.Recipient != k.Recipient || !old.Signing.Equal(k.Signing) {
				reused[id] = true
			}
		} else {
			t.keys[id] = k
		}
		recordComponent(recipients, k.Recipient, id, reused)
		recordComponent(signers, [ed25519.PublicKeySize]byte(k.Signing), id, reused)
		if declared[dir] == nil {
			declared[dir] = make(map[string]bool)
		}
		// One excess pair proves overflow. Keep checking every file for
		// reuse without building an unbounded local set to sort later.
		if len(declared[dir]) <= maxEffective {
			declared[dir][id] = true
		}
	}

	// Report all aliases, including copies in unrelated branches. A parsed
	// pair still counts towards the limit even when a component is reused.
	for name, id := range byFile {
		if reused[id] {
			issues[name] = errReuse
		}
	}

	// Lexical order visits each ancestor before its descendants. A repeated
	// declaration alone must not create another encryption scope.
	for _, dir := range slices.Sorted(maps.Keys(declared)) {
		set := declared[dir]
		_, inherited := t.lookup(dir)
		// The first overflowing ancestor already accounts for this branch.
		if len(inherited) > maxEffective {
			continue
		}
		for _, id := range inherited {
			set[id] = true
		}
		if len(set) > maxEffective {
			issues[path.Join(dir, ".engram/pubkeys")] = errLimit
		}
		if len(set) > len(inherited) {
			t.byDir[dir] = slices.Sorted(maps.Keys(set))
		}
	}
	if len(issues) != 0 {
		diagnostics := make([]Diagnostic, 0, len(issues))
		for _, name := range slices.Sorted(maps.Keys(issues)) {
			diagnostics = append(diagnostics, Diagnostic{Path: name, Err: issues[name]})
		}
		return nil, diagnostics
	}
	return t, nil
}

func recordComponent[T comparable](owners map[T]string, component T, id string, reused map[string]bool) {
	if previous, found := owners[component]; found && previous != id {
		reused[previous], reused[id] = true, true
	}
	owners[component] = id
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
