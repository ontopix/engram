package outergit

import (
	"bytes"
	"context"
	"fmt"
	"slices"

	"github.com/ontopix/engram/internal/gitraw"
)

// Kind denotes the Git layout. The verifier must match it to the signed kind.
type Kind string

// ScopedProfile uses one self-contained signed data record per update.
// The prefix distinguishes it from the two-stage draft.2 protocol. This
// discriminator is framing only. The caller must validate the signed line.
const ScopedProfile = "engram-scoped/v1"

func IsScoped(e Envelope) bool {
	return e.Kind == Data && bytes.HasPrefix(e.Record, []byte(ScopedProfile+"\n"))
}

const (
	Authorize Kind = "authorize"
	Policy    Kind = "policy"
	Data      Kind = "data"

	maxRecord  = 64 << 10
	maxControl = 2 << 20
	partSize   = 32 << 20
	maxParts   = 32
)

// Envelope contains only external bytes. Payloads excludes record and signature.
type Envelope struct {
	Kind      Kind
	Record    []byte
	Signature []byte
	Payloads  map[string][]byte
}

// Entry identifies an outer commit. Parent is empty only at genesis.
type Entry struct {
	ID, Parent string
	Envelope
}

func part(i int) string { return fmt.Sprintf("parts/%08d", i) }

func (e Envelope) size() (int, error) {
	if len(e.Record) == 0 || len(e.Record) > maxRecord || len(e.Signature) != 64 {
		return 0, ErrInvalid
	}
	n := len(e.Record) + len(e.Signature)
	files := e.Payloads
	switch e.Kind {
	case Authorize:
		if len(files) != 0 {
			return 0, ErrInvalid
		}
	case Policy:
		if len(files) != 2 {
			return 0, ErrInvalid
		}
		for _, path := range []string{"access.age", "keys.age"} {
			size := len(files[path])
			if size == 0 || size > maxControl {
				return 0, ErrInvalid
			}
			n += size
		}
	case Data:
		if len(files) == 0 || len(files) > maxParts {
			return 0, ErrInvalid
		}
		for i := range len(files) {
			size := len(files[part(i)])
			if size == 0 || size > partSize || (i+1 < len(files) && size != partSize) {
				return 0, ErrInvalid
			}
			n += size
		}
	default:
		return 0, ErrInvalid
	}
	if n > maxBytes {
		return 0, ErrLimit
	}
	return n, nil
}

// Check the complete publication units before ordinary verification. On
// reception a restrictive verifier may already have stopped use (§5).
func checkLine(line []Entry) error {
	if len(line) > maxCommits && !IsScoped(line[0].Envelope) {
		return ErrLimit
	}
	scoped := len(line) > 0 && IsScoped(line[0].Envelope)
	if !scoped && (len(line) == 0 || line[0].Kind != Authorize || len(line) == 2 ||
		(len(line) >= 3 && (line[1].Kind != Policy || line[2].Kind != Data))) {
		return ErrInvalid
	}
	remaining := maxBytes
	for i, entry := range line {
		if IsScoped(entry.Envelope) != scoped {
			return ErrInvalid
		}
		n, err := entry.size()
		if err != nil {
			return err
		}
		// Scoped pages budget repeated references at decode, before joining.
		if scoped {
			continue
		}
		if n > remaining {
			return ErrLimit
		}
		remaining -= n
		if i >= 3 {
			pending := line[i-1].Kind == Authorize
			if (pending && entry.Kind == Data) || (!pending && entry.Kind == Policy) {
				return ErrInvalid
			}
		}
	}
	return nil
}

func commitBytes(tree, parent string) []byte {
	const identity = "Engram <transport@example.invalid> 946684800 +0000\n"
	header := "tree " + tree + "\n"
	if parent != "" {
		header += "parent " + parent + "\n"
	}
	return []byte(header + "author " + identity + "committer " + identity + "\nEngram encrypted transport\n")
}

// CommitID computes an outer Git ID without I/O, for instance to bind D1 to
// the proposed P1. It only checks framing; it grants no authority to send.
func CommitID(format gitraw.ObjectFormat, parent string, e Envelope) (string, error) {
	if format.RawWidth() == 0 || (parent != "" && !validID(format, parent)) {
		return "", ErrInvalid
	}
	if _, err := e.size(); err != nil {
		return "", err
	}
	return make(objectSet).build(format, parent, e)
}

// build emits entries in canonical order by construction; caller checked size.
func (s objectSet) build(format gitraw.ObjectFormat, parent string, e Envelope) (string, error) {
	var root, parts bytes.Buffer
	var err error
	add := func(tree *bytes.Buffer, name string, kind gitraw.ObjectType, data []byte) {
		if err != nil {
			return
		}
		var oid gitraw.OID
		oid, err = s.put(format, kind, data)
		mode := "100644"
		if kind == gitraw.TypeTree {
			mode = "40000"
		}
		tree.WriteString(mode + " " + name + "\x00")
		tree.Write(oid.Raw())
	}
	switch e.Kind {
	case Policy:
		for _, path := range []string{"access.age", "keys.age"} {
			add(&root, path, gitraw.TypeBlob, e.Payloads[path])
		}
	case Data:
		for i := range len(e.Payloads) {
			path := part(i)
			add(&parts, path[len("parts/"):], gitraw.TypeBlob, e.Payloads[path])
		}
		add(&root, "parts", gitraw.TypeTree, parts.Bytes())
	}
	add(&root, "record", gitraw.TypeBlob, e.Record)
	add(&root, "signature", gitraw.TypeBlob, e.Signature)
	if err != nil {
		return "", err
	}
	tree, err := s.put(format, gitraw.TypeTree, root.Bytes())
	if err != nil {
		return "", err
	}
	commit, err := s.put(format, gitraw.TypeCommit, commitBytes(tree.String(), parent))
	return commit.String(), err
}

// walk is the pure local construction path. stop is the previously verified
// parent when checking an isolated outgoing increment.
func (s objectSet) walk(ctx context.Context, format gitraw.ObjectFormat, tip, stop string) ([]Entry, error) {
	path, err := s.ancestry(ctx, format, tip, stop)
	if err != nil {
		return nil, err
	}
	return s.entries(ctx, path, nil)
}

type link struct {
	ID, parent string
	tree       gitraw.OID
}

// ancestry requires a bounded, identity-checked object stream and a complete
// unambiguous raw parent path to the root (or local stop). A missing or
// unparseable commit, cycle, merge or exhausted budget precludes that proof.
// A bad tree or noncanonical author does not obscure a parseable parent.
func (s objectSet) ancestry(ctx context.Context, format gitraw.ObjectFormat, tip, stop string) ([]link, error) {
	seen := make(map[string]bool)
	var path []link
	for tip != stop {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(path) >= maxCommits {
			return nil, ErrLimit
		}
		obj := s[tip]
		if seen[tip] || obj.Type != gitraw.TypeCommit {
			return nil, ErrInvalid
		}
		seen[tip] = true
		commit, err := gitraw.ParseCommit(format, obj.Data)
		if err != nil || len(commit.Parents) > 1 {
			return nil, ErrInvalid
		}
		var parent string
		if len(commit.Parents) == 1 {
			parent = commit.Parents[0].String()
		}
		path = append(path, link{tip, parent, commit.Tree})
		tip = parent
	}
	if len(path) == 0 {
		return nil, ErrInvalid
	}
	slices.Reverse(path)
	return path, nil
}

func (s objectSet) entries(ctx context.Context, path []link, step Step) ([]Entry, error) {
	return s.entriesAfter(ctx, path, step, nil)
}

func (s objectSet) entriesAfter(ctx context.Context, path []link, step Step, prior objectSet) ([]Entry, error) {
	seen := make(map[string]bool, len(prior))
	for id := range prior {
		seen[id] = true
	}
	line := make([]Entry, 0, len(path))
	remaining := maxBytes
	for _, l := range path {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !bytes.Equal(s[l.ID].Data, commitBytes(l.tree.String(), l.parent)) {
			return nil, ErrInvalid
		}
		seen[l.ID] = true
		e, err := s.envelope(l.tree, seen)
		if err != nil {
			return nil, err
		}
		n, err := e.size()
		if err != nil {
			return nil, err
		}
		if n > remaining {
			return nil, ErrLimit
		}
		remaining -= n
		entry := Entry{ID: l.ID, Parent: l.parent, Envelope: e}
		if step != nil {
			if err := step(ctx, entry.detached()); err != nil {
				return nil, failure(ctx, ErrRestriction)
			}
		}
		line = append(line, entry)
	}
	if len(seen) != len(s) {
		return nil, ErrInvalid
	}
	return line, nil
}

// Keep callback mutations out of subsequent entries, even for deduplicated
// Git blobs, and out of the side-effect-free full verifier.
func (e Entry) detached() Entry {
	e.Record = bytes.Clone(e.Record)
	e.Signature = bytes.Clone(e.Signature)
	files := make(map[string][]byte, len(e.Payloads))
	for name, data := range e.Payloads {
		files[name] = bytes.Clone(data)
	}
	e.Payloads = files
	return e
}

func (s objectSet) envelope(root gitraw.OID, seen map[string]bool) (Envelope, error) {
	tree := func(id gitraw.OID) ([]gitraw.TreeEntry, error) {
		obj := s[id.String()]
		if obj.Type != gitraw.TypeTree {
			return nil, ErrInvalid
		}
		seen[id.String()] = true
		return gitraw.ParseTree(id.Format(), obj.Data)
	}
	entries, err := tree(root)
	if err != nil || len(entries) < 2 || len(entries) > 4 {
		return Envelope{}, ErrInvalid
	}
	e := Envelope{Kind: Authorize, Payloads: make(map[string][]byte)}
	for _, file := range entries {
		name, id := string(file.Name), file.OID.String()
		if name == "parts" && file.Mode == gitraw.ModeDirectory {
			parts, err := tree(file.OID)
			if err != nil || len(parts) == 0 || len(parts) > maxParts {
				return Envelope{}, ErrInvalid
			}
			e.Kind = Data
			for i, p := range parts {
				pid := p.OID.String()
				if p.Mode != gitraw.ModeRegular || "parts/"+string(p.Name) != part(i) || s[pid].Type != gitraw.TypeBlob {
					return Envelope{}, ErrInvalid
				}
				seen[pid] = true
				e.Payloads[part(i)] = s[pid].Data
			}
			continue
		}
		if file.Mode != gitraw.ModeRegular || s[id].Type != gitraw.TypeBlob {
			return Envelope{}, ErrInvalid
		}
		seen[id] = true
		switch name {
		case "record":
			e.Record = s[id].Data
		case "signature":
			e.Signature = s[id].Data
		case "access.age", "keys.age":
			e.Kind = Policy
			e.Payloads[name] = s[id].Data
		default:
			return Envelope{}, ErrInvalid
		}
	}
	return e, nil
}
