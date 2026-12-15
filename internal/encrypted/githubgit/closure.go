package githubgit

import (
	"bytes"
	"context"
	"strconv"
	"strings"

	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/gitraw"
)

// Keep slices into the bounded cat-file output. Each database is indexed
// separately so a reused ID cannot conceal an extra transmitted object.
type batch struct {
	frames        []byte
	objects       map[string]object
	size, commits int
}

type object struct {
	kind  gitraw.ObjectType
	data  []byte
	links []edge
}

type edge struct {
	id   string
	kind gitraw.ObjectType
	name string
}

func (b *batch) inspect(ctx context.Context, count int) error {
	frames := b.frames
	for range count {
		if err := ctx.Err(); err != nil {
			return err
		}
		i := bytes.IndexByte(frames[:min(128, len(frames))], '\n')
		if i < 0 {
			return outergit.ErrInvalid
		}
		id, meta, _ := strings.Cut(string(frames[:i]), " ")
		kind, length, _ := strings.Cut(meta, " ")
		n, err := strconv.Atoi(length)
		_, duplicate := b.objects[id]
		frames = frames[i+1:]
		if !validID(id) || duplicate || err != nil || n < 0 || n >= len(frames) || frames[n] != '\n' {
			return outergit.ErrInvalid
		}
		if n > min(maxData-b.size, maxBlob) {
			return outergit.ErrLimit
		}
		o := object{kind: gitraw.ObjectType(kind), data: frames[:n]}
		frames = frames[n+1:]
		b.size += n
		switch o.kind {
		case gitraw.TypeCommit:
			b.commits++
			if n > 512 || b.commits > maxCommits {
				return outergit.ErrLimit
			}
			c, err := gitraw.ParseCommit(gitraw.SHA1, o.data)
			if err != nil || len(c.Parents) > 1 {
				return outergit.ErrInvalid
			}
			o.links = append(o.links, edge{id: c.Tree.String(), kind: gitraw.TypeTree})
			for _, parent := range c.Parents {
				o.links = append(o.links, edge{id: parent.String(), kind: gitraw.TypeCommit})
			}
		case gitraw.TypeTree:
			if n > 2048 {
				return outergit.ErrLimit
			}
			tree, err := gitraw.ParseTree(gitraw.SHA1, o.data)
			if err != nil {
				return outergit.ErrInvalid
			}
			for _, entry := range tree {
				want := gitraw.TypeBlob
				switch entry.Mode {
				case gitraw.ModeGitlink:
					return outergit.ErrInvalid
				case gitraw.ModeDirectory:
					want = gitraw.TypeTree
				}
				o.links = append(o.links, edge{entry.OID.String(), want, string(entry.Name)})
			}
		case gitraw.TypeBlob:
		default:
			return outergit.ErrInvalid
		}
		b.objects[id] = o
	}
	if len(frames) != 0 {
		return outergit.ErrInvalid
	}
	return ctx.Err()
}

// Check raw reachability without requiring canonical envelope semantics
// here. Receive must be able to retain a valid restriction before a later
// invalid record or transition. outergit rehashes and audits all frames.
func (b *batch) closure(ctx context.Context, tip string) error {
	if b.objects[tip].kind != gitraw.TypeCommit {
		return outergit.ErrInvalid
	}
	seen := map[string]bool{tip: true}
	queue := []string{tip}
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		o := b.objects[queue[0]]
		queue = queue[1:]
		for _, link := range o.links {
			if b.objects[link.id].kind != link.kind {
				return outergit.ErrInvalid
			}
			if !seen[link.id] {
				seen[link.id] = true
				queue = append(queue, link.id)
			}
		}
	}
	if len(seen) != len(b.objects) {
		return outergit.ErrInvalid
	}
	return ctx.Err()
}

// Validate precisely the unit handed off by outergit. Profile transitions,
// signatures and authority belong to the controller and its outergit client.
// A local client configured for a particular history would inadvertently
// impose that history's genesis and authorization rules on every caller.
func validate(ctx context.Context, u outergit.Update, base, increment *batch) error {
	if base.size+increment.size > maxData || base.commits+increment.commits > maxCommits ||
		len(base.objects)+len(increment.objects) > maxObjects {
		return outergit.ErrLimit
	}
	if increment.objects[u.Tip].kind != gitraw.TypeCommit {
		return outergit.ErrInvalid
	}
	joined := batch{objects: make(map[string]object, len(base.objects)+len(increment.objects))}
	for id, o := range base.objects {
		joined.objects[id] = o
	}
	for id, o := range increment.objects {
		if _, duplicate := base.objects[id]; duplicate {
			return outergit.ErrInvalid
		}
		joined.objects[id] = o
	}
	if err := joined.closure(ctx, u.Tip); err != nil {
		return err
	}
	afterAuthorizationRoot := base.commits == 1 && base.matches(u.Expected, "", outergit.Authorize)
	if u.Intermediate == "" {
		if afterAuthorizationRoot || (u.Expected == "" && u.Kind == outergit.Policy) ||
			increment.commits != 1 || !joined.matches(u.Tip, u.Expected, u.Kind) {
			return outergit.ErrInvalid
		}
	} else {
		// The original P1/D1 release is the only two-commit operation.
		if !afterAuthorizationRoot || increment.commits != 2 || u.Kind != outergit.Policy ||
			!joined.matches(u.Intermediate, u.Expected, u.Kind) ||
			!joined.matches(u.Tip, u.Intermediate, outergit.Data) {
			return outergit.ErrInvalid
		}
	}
	return ctx.Err()
}

// Rebuild only the proposed commit identities with outergit's canonical
// encoder. This binds the claimed kind, exact parent, names, modes and
// bytes without interpreting the record, recipients or ciphertext.
func (b *batch) matches(id, parent string, kind outergit.Kind) bool {
	c := b.objects[id]
	if c.kind != gitraw.TypeCommit {
		return false
	}
	if (parent == "" && len(c.links) != 1) ||
		(parent != "" && (len(c.links) != 2 || c.links[1].id != parent)) {
		return false
	}
	e := outergit.Envelope{Kind: kind, Payloads: make(map[string][]byte)}
	for _, file := range b.objects[c.links[0].id].links {
		o := b.objects[file.id]
		switch {
		case file.kind == gitraw.TypeTree:
			for _, part := range o.links {
				if part.kind != gitraw.TypeBlob {
					return false
				}
				e.Payloads[file.name+"/"+part.name] = b.objects[part.id].data
			}
		case file.name == "record":
			e.Record = o.data
		case file.name == "signature":
			e.Signature = o.data
		default:
			e.Payloads[file.name] = o.data
		}
	}
	actual, err := outergit.CommitID(gitraw.SHA1, parent, e)
	return err == nil && actual == id
}
