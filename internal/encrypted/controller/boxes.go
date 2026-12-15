//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path"
	"slices"
	"strings"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/pubkeys"
	"github.com/ontopix/engram/internal/snapshot"
)

// Only the root box contains Git objects. Each additional box contains a
// disjoint projection of regular files. It never contains an ancestor map,
// Git tree, delta base, commit message, or blob in another scope.
type projection struct {
	Channel string
	Number  int
	Scope   string
	Files   map[string][]byte
}

type image struct {
	keys    *pubkeys.Tree
	files   map[string][]byte
	byScope map[string]map[string][]byte
}

func materialize(ctx context.Context, v *bundle.Verified) (*image, error) {
	tip := v.Range().Tip
	raw, err := v.ReadObject(ctx, tip)
	if err != nil || raw.Type != gitraw.TypeCommit {
		return nil, ErrTrust
	}
	c, err := gitraw.ParseCommit(tip.Format(), raw.Data)
	if err != nil {
		return nil, ErrTrust
	}
	tree, err := snapshot.Load(gitraw.NewTreeSource(ctx, v, c.Tree))
	if err != nil {
		return nil, ErrTrust
	}
	keys, err := parseKeys(tree)
	if err != nil || len(keys.Effective("")) == 0 {
		return nil, ErrTrust
	}
	if len(keys.Scopes()) > maxBoxes {
		return nil, ErrLimit
	}
	m := &image{keys: keys, files: make(map[string][]byte), byScope: make(map[string]map[string][]byte)}
	for p, f := range tree.Files {
		m.files[p] = f.Data
		d := path.Dir(p)
		if d == "." {
			d = ""
		}
		scope := keys.Scope(d)
		if scope == "" {
			continue
		}
		if m.byScope[scope] == nil {
			m.byScope[scope] = make(map[string][]byte)
		}
		m.byScope[scope][p] = f.Data
	}
	return m, nil
}

// A ring wraps only data identities for this one scope, never any
// environment private key. Chapter numbers and indexes are secret too.
// A new publication gets a fresh data key even after a removal or move.
// New members can recover previous ciphertext without repacking Git.
type chapter struct {
	Number, Box int
	Secret      []byte
}
type ring struct {
	Channel, Scope string
	Members        []string
	History        []chapter
}
type rings map[string]*ring

func (rs rings) clear() {
	for _, r := range rs {
		for _, ch := range r.History {
			clear(ch.Secret)
		}
	}
}

func members(keys []pubkeys.Key) []string {
	ids := make([]string, len(keys))
	for i, k := range keys {
		ids[i] = k.Fingerprint()
	}
	return ids
}

func (s *session) wrap(ctx context.Context, r *ring, keys []pubkeys.Key) ([]byte, error) {
	recipients := make([]string, len(keys))
	for i, k := range keys {
		if s.profile.ValidatePublic(ctx, k.Signing) != nil {
			return nil, ErrTrust
		}
		recipients[i] = k.Recipient
	}
	r.Members = members(keys)
	plain, err := json.Marshal(r)
	if err != nil {
		return nil, ErrTrust
	}
	defer clear(plain)
	return s.age.Encrypt(ctx, ageprovider.Keyring, recipients, io.NopCloser(bytes.NewReader(plain)))
}

func (s *session) unwrap(ctx context.Context, h history, i int) (*ring, error) {
	last := h.last()
	raw := last.boxes[i].ring
	count, err := ageprovider.StanzaCount(raw)
	if err != nil {
		return nil, ErrTrust
	}
	plain, err := s.age.Decrypt(ctx, ageprovider.Keyring, count, s.keys.Identity, io.NopCloser(bytes.NewReader(raw)))
	if errors.Is(err, ageprovider.ErrAuthentication) {
		return nil, ErrAccess
	}
	if err != nil {
		return nil, ErrTrust
	}
	defer clear(plain)
	var r ring
	if !canonical(plain, &r) || r.Channel != last.Channel || len(r.Members) != count || !slices.Contains(r.Members, s.member().Pair) ||
		len(r.History) == 0 || len(r.History) > len(h) || (i == 0) != (r.Scope == "") {
		return nil, ErrTrust
	}
	if d, err := directory(r.Scope); err != nil || d != r.Scope {
		return nil, ErrTrust
	}
	for j, m := range r.Members {
		if !identifier(m, 64) || j > 0 && r.Members[j-1] >= m {
			return nil, ErrTrust
		}
	}
	if i == 0 && len(r.History) != len(h) {
		return nil, ErrTrust
	}
	for j, ch := range r.History {
		n := len(h) - len(r.History) + j + 1
		if ch.Number != n || len(ch.Secret) != 77 || ch.Box < 0 || ch.Box >= len(h[n-1].boxes) || (ch.Box == 0) != (i == 0) {
			return nil, ErrTrust
		}
	}
	if r.History[len(r.History)-1].Box != i {
		return nil, ErrTrust
	}
	return &r, nil
}

func (s *session) seal(ctx context.Context, r record, m *image, v *bundle.Verified, prior rings) (outergit.Envelope, error) {
	var boxes []box
	for i, scope := range m.keys.Scopes() {
		secret, recipient, err := s.age.Generate(ctx)
		if err != nil {
			return outergit.Envelope{}, ErrCapability
		}
		defer clear(secret)
		kr := &ring{Channel: r.Channel, Scope: scope}
		if old := prior[scope]; old != nil {
			kr.History = old.History
		}
		kr.History = append(kr.History, chapter{r.Number, i, secret})
		wrapped, err := s.wrap(ctx, kr, m.keys.Effective(scope))
		if err != nil {
			return outergit.Envelope{}, err
		}
		encrypt := func(ctx context.Context, src io.Reader) ([]byte, error) {
			return s.age.Encrypt(ctx, ageprovider.Data, []string{recipient}, io.NopCloser(src))
		}
		var data []byte
		if i == 0 {
			sealed, err := s.codec.Seal(ctx, v, r.binding(), func(ctx context.Context, in io.Reader, out io.Writer) error {
				encrypted, err := encrypt(ctx, in)
				if err != nil {
					return err
				}
				_, err = out.Write(encrypted)
				return err
			})
			if err != nil {
				return outergit.Envelope{}, err
			}
			for _, p := range sealed.Parts {
				data = append(data, p.Data...)
			}
		} else {
			plain, err := json.Marshal(projection{r.Channel, r.Number, scope, m.byScope[scope]})
			if err != nil || len(plain) > 64<<20 {
				return outergit.Envelope{}, ErrLimit
			}
			data, err = encrypt(ctx, bytes.NewReader(plain))
			clear(plain)
			if err != nil {
				return outergit.Envelope{}, err
			}
		}
		boxes = append(boxes, box{wrapped, data})
	}
	return s.sign(r, boxes)
}

func split(raw []byte) []bundle.Part {
	var parts []bundle.Part
	for len(raw) > 0 {
		n := min(chunkSize, len(raw))
		parts = append(parts, bundle.Part{Path: part(len(parts)), Length: int64(n), Digest: hash(raw[:n]), Data: raw[:n:n]})
		raw = raw[n:]
	}
	return parts
}

func (s *session) openRange(ctx context.Context, p publication, key []byte, prev *bundle.Verified) (*bundle.Verified, *image, error) {
	opened, err := s.codec.Open(ctx, p.binding(), split(p.boxes[0].data), func(ctx context.Context, in io.Reader, out io.Writer) error {
		plain, err := s.age.Decrypt(ctx, ageprovider.Data, 1, key, io.NopCloser(in))
		if err != nil {
			return err
		}
		defer clear(plain)
		_, err = out.Write(plain)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	v, err := s.codec.Verify(ctx, opened, prev, nil)
	if err != nil {
		return nil, nil, err
	}
	m, err := materialize(ctx, v)
	if err != nil || !slices.Equal(writers(m.keys), p.Roots) || len(m.keys.Scopes()) != len(p.boxes) {
		return nil, nil, ErrTrust
	}
	return v, m, nil
}

// Rebuild every accepted range, including intermediate trees. The public
// signer list is only an authenticated routing header until compared with
// the declarations inside the corresponding accepted Git history.
func (s *session) full(ctx context.Context, h history, rs rings, at int) (*bundle.Verified, *image, error) {
	if len(h) == 0 || !slices.Contains(h.last().Roots, s.member()) {
		return nil, nil, ErrAccess
	}
	root, err := s.unwrap(ctx, h, 0)
	if err != nil {
		return nil, nil, err
	}
	rs[""] = root
	var current, selected *bundle.Verified
	var view, atView *image
	for i, p := range h {
		current, view, err = s.openRange(ctx, p, root.History[i].Secret, current)
		if err != nil {
			return nil, nil, err
		}
		if i == at {
			selected, atView = current, view
		}
	}
	for i, scope := range view.keys.Scopes() {
		if i > 0 {
			r, err := s.unwrap(ctx, h, i)
			if err != nil || r.Scope != scope {
				return nil, nil, ErrTrust
			}
			rs[scope] = r
		}
		if !slices.Equal(rs[scope].Members, members(view.keys.Effective(scope))) {
			return nil, nil, ErrTrust
		}
		if i > 0 {
			data, err := s.projection(ctx, h, rs[scope], len(h)-1)
			if err != nil || !sameFiles(data, view.byScope[scope]) {
				return nil, nil, ErrTrust
			}
		}
	}
	if selected == nil {
		return nil, nil, ErrConflict
	}
	return selected, atView, nil
}

func sameFiles(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for k, x := range a {
		if y, ok := b[k]; !ok || !bytes.Equal(x, y) {
			return false
		}
	}
	return true
}

func (s *session) projection(ctx context.Context, h history, r *ring, at int) (map[string][]byte, error) {
	j := at + len(r.History) - len(h)
	if j < 0 {
		return nil, ErrAccess
	}
	ch := r.History[j]
	raw := h[at].boxes[ch.Box].data
	plain, err := s.age.Decrypt(ctx, ageprovider.Data, 1, ch.Secret, io.NopCloser(bytes.NewReader(raw)))
	if err != nil {
		return nil, ErrTrust
	}
	defer clear(plain)
	var p projection
	if !canonical(plain, &p) || p.Channel != r.Channel || p.Number != at+1 || p.Scope != r.Scope || len(p.Files) == 0 {
		return nil, ErrTrust
	}
	for name := range p.Files {
		if !strings.HasPrefix(name, p.Scope+"/") || !safeFile(name) {
			return nil, ErrTrust
		}
	}
	return p.Files, nil
}
