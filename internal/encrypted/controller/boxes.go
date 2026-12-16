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
	"github.com/ontopix/engram/internal/encrypted/wire"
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

// A ring wraps only data identities for the permitted subtree, never any
// environment private key. Chapter numbers and indexes are secret too.
// A new publication gets a fresh data key even after a removal or move.
// New members can recover previous ciphertext without repacking Git.
type section struct {
	Scope  string
	Box    int
	Secret []byte
}

// A chapter names the exact scopes present at this revision. A later
// split or removal cannot change which boxes a historical export needs.
type chapter struct {
	Number   int
	Sections []section
}
type ring struct {
	Channel, Scope string
	Members        []string
	History        []chapter
	Earlier        *link `json:",omitempty"`
	links          []*link
}
type rings map[string]*ring

func (rs rings) clear() {
	for _, r := range rs {
		for _, l := range r.links {
			clear(l.Key)
		}
		for _, ch := range r.History {
			for _, part := range ch.Sections {
				clear(part.Secret)
			}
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
	points := make([][32]byte, len(keys))
	for i, k := range keys {
		if len(k.Signing) != 32 {
			return nil, ErrTrust
		}
		points[i] = [32]byte(k.Signing)
		recipients[i] = k.Recipient
	}
	if err := s.profile.ValidatePoints(ctx, points); err != nil {
		if err == wire.ErrCapability {
			return nil, capPointMembers
		}
		return nil, ErrTrust
	}
	r.Members = members(keys)
	plain, err := json.Marshal(r)
	if err != nil {
		return nil, ErrTrust
	}
	defer clear(plain)
	sealed, err := s.age.Encrypt(ctx, ageprovider.Keyring, recipients, io.NopCloser(bytes.NewReader(plain)))
	if errors.Is(err, ageprovider.ErrCapability) {
		return nil, capAgeRing
	}
	return sealed, err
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
		len(r.History) == 0 || len(r.History) > last.Number || (i == 0) != (r.Scope == "") {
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
	if err := r.expand(ctx, h); err != nil {
		return nil, err
	}
	if i == 0 && len(r.History) < len(h) {
		return nil, ErrTrust
	}
	links := make(map[int]int, len(r.links))
	for _, l := range r.links {
		links[l.Number] = l.Box
	}
	for j, ch := range r.History {
		n := len(h) - len(r.History) + j
		// Earlier sections are checked against the sealed digest.
		if n < 0 {
			continue
		}
		if ch.Number != h[n].Number || len(ch.Sections) == 0 || len(ch.Sections) > len(h[n].boxes) || ch.Sections[0].Scope != r.Scope ||
			i == 0 && len(ch.Sections) != 1 {
			return nil, ErrTrust
		}
		// An archive at this scope's own index must be the exact
		// carrier of one authenticated link, even at a cached boundary.
		own := ch.Sections[0].Box
		index, linked := links[ch.Number]
		if own < 0 || own >= len(h[n].boxes) || linked != (len(h[n].boxes[own].archive) > 0) || linked && index != own {
			return nil, ErrTrust
		}
		for k, part := range ch.Sections {
			if len(part.Secret) != 77 || part.Box < 0 || part.Box >= len(h[n].boxes) || (part.Box == 0) != (i == 0) {
				return nil, ErrTrust
			}
			if k != 0 && (ch.Sections[k-1].Box >= part.Box || ch.Sections[k-1].Scope >= part.Scope || !strings.HasPrefix(part.Scope, r.Scope+"/")) {
				return nil, ErrTrust
			}
		}
	}
	if r.History[len(r.History)-1].Sections[0].Box != i {
		return nil, ErrTrust
	}
	return &r, nil
}

func (s *session) seal(ctx context.Context, r record, m *image, v *bundle.Verified, prior rings) (outergit.Envelope, error) {
	scopes := m.keys.Scopes()
	boxes := make([]box, len(scopes))
	sections := make([]section, len(scopes))
	s.candidate = &checkedPrefix{Chapters: make(map[string]string)}
	used := 4
	for i, scope := range scopes {
		secret, recipient, err := s.age.Generate(ctx)
		if err != nil {
			return outergit.Envelope{}, capAgeGenerate
		}
		defer clear(secret)
		sections[i] = section{scope, i, secret}
		encrypt := func(ctx context.Context, src io.Reader) ([]byte, error) {
			return s.age.Encrypt(ctx, ageprovider.Data, []string{recipient}, io.NopCloser(src))
		}
		var data []byte
		if i == 0 {
			// Bundle deliberately hides callback errors. Preserve only this
			// local capability failure, never an arbitrary provider result.
			var ageUnavailable bool
			sealed, err := s.codec.Seal(ctx, v, r.binding(), func(ctx context.Context, in io.Reader, out io.Writer) error {
				encrypted, err := encrypt(ctx, in)
				if err != nil {
					ageUnavailable = errors.Is(err, ageprovider.ErrCapability)
					return err
				}
				_, err = out.Write(encrypted)
				return err
			})
			if ageUnavailable && errors.Is(err, bundle.ErrAuthentication) {
				return outergit.Envelope{}, capAgeData
			}
			if err != nil {
				return outergit.Envelope{}, err
			}
			s.candidate.Proof, err = v.OutgoingReceipt(r.binding(), sealed.OperationID(), s.previous)
			if err != nil {
				return outergit.Envelope{}, err
			}
			for _, p := range sealed.Parts {
				data = append(data, p.Data...)
			}
		} else {
			plain, err := encodeProjection(projection{r.Channel, r.Number, scope, m.byScope[scope]}, deltaBase(scope, scopes, s.baseline))
			if err != nil || len(plain) > 64<<20 {
				return outergit.Envelope{}, ErrLimit
			}
			data, err = encrypt(ctx, bytes.NewReader(plain))
			clear(plain)
			if errors.Is(err, ageprovider.ErrCapability) {
				return outergit.Envelope{}, capAgeData
			}
			if err != nil {
				return outergit.Envelope{}, err
			}
		}
		used += len(data) + 8
		if used > maxPacket {
			return outergit.Envelope{}, ErrLimit
		}
		boxes[i].data = data
	}
	for i, scope := range scopes {
		kr := &ring{Channel: r.Channel, Scope: scope}
		ch := chapter{Number: r.Number, Sections: []section{sections[i]}}
		if i > 0 {
			for _, sub := range sections[i+1:] {
				if strings.HasPrefix(sub.Scope, scope+"/") {
					ch.Sections = append(ch.Sections, sub)
				}
			}
		}
		archive, err := kr.appendChapter(ch, prior[scope])
		if err != nil {
			return outergit.Envelope{}, err
		}
		if len(archive) > 0 {
			defer clear(kr.Earlier.Key)
			boxes[i].archive = archive
			used += 8 + len(archive)
		}
		s.candidate.Chapters[scope] = kr.through(len(kr.History))
		wrapped, err := s.wrap(ctx, kr, m.keys.Effective(scope))
		if err != nil {
			return outergit.Envelope{}, err
		}
		used += len(wrapped)
		if used > maxPacket {
			return outergit.Envelope{}, ErrLimit
		}
		boxes[i].ring = wrapped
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

func (s *session) openPacket(ctx context.Context, binding bundle.Binding, packet, key []byte, prev *bundle.Verified) (*bundle.Verified, error) {
	opened, err := s.codec.Open(ctx, binding, split(packet), func(ctx context.Context, in io.Reader, out io.Writer) error {
		plain, err := s.age.Decrypt(ctx, ageprovider.Data, 1, key, io.NopCloser(in))
		if err != nil {
			return err
		}
		defer clear(plain)
		_, err = out.Write(plain)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.codec.Verify(ctx, opened, prev, nil)
}

func (s *session) openRange(ctx context.Context, p publication, key []byte, prev *bundle.Verified) (*bundle.Verified, *image, error) {
	v, err := s.openPacket(ctx, p.binding(), p.boxes[0].data, key, prev)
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
	for i := 1; i < len(h.last().boxes); i++ {
		r, err := s.unwrap(ctx, h, i)
		if err != nil || rs[r.Scope] != nil {
			return nil, nil, ErrTrust
		}
		rs[r.Scope] = r
	}
	start, current, view := s.resume(ctx, h, rs, at)
	if start == 0 && h[0].Number > 1 {
		// A checkpoint is disposable. If we cannot authenticate the
		// corresponding inner bytes, restart at genesis on the exact signed tip.
		if at != len(h)-1 {
			return nil, nil, ErrTrust
		}
		rs.clear()
		clear(rs)
		cold, err := s.reacquire(ctx, h.last())
		if err != nil {
			return nil, nil, err
		}
		return s.full(ctx, cold, rs, len(cold)-1)
	}
	s.reusedTip = start == len(h)
	var selected *bundle.Verified
	var atView *image
	if start == at+1 {
		selected, atView = current, view
	}
	for i := start; i < len(h); i++ {
		p := h[i]
		previous := view
		current, view, err = s.openRange(ctx, p, root.History[len(root.History)-len(h)+i].Sections[0].Secret, current)
		if err != nil {
			return nil, nil, err
		}
		// A queued writer must never silently select a different audience.
		// Inspect even transient changes inside a multi-commit publication.
		if s.batch != nil && p.Number > s.batch.after && !current.UnchangedKeys(ctx, s.batch.keys) {
			return nil, nil, ErrConflict
		}
		if err = s.validateIncrement(ctx, h, rs, view, previous, i); err != nil {
			return nil, nil, err
		}
		if i == at {
			selected, atView = current, view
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

// Verify every secret that could be forwarded, including keys for a
// descendant that no longer has a separate scope. Each box is decrypted
// once per revision, even if several ancestors refer to it.
func (s *session) validateChapters(ctx context.Context, h history, rs rings, view *image, at int) error {
	return s.validateIncrement(ctx, h, rs, view, nil, at)
}
func (s *session) validateIncrement(ctx context.Context, h history, rs rings, view, previous *image, at int) error {
	scopes := view.keys.Scopes()
	checked := map[int][]byte{}
	if at == len(h)-1 && len(rs) != len(scopes) {
		return ErrTrust
	}
	for scope, r := range rs {
		if at == len(h)-1 && !slices.Equal(r.Members, members(view.keys.Effective(scope))) {
			return ErrTrust
		}
		if scope == "" {
			continue
		}
		start := len(h) - len(r.History)
		if at < start {
			if at+1 == start && slices.Contains(scopes, scope) {
				return ErrTrust
			}
			continue
		}
		ch := r.History[at-start]
		count := 0
		for i, name := range scopes {
			if name != scope && !strings.HasPrefix(name, scope+"/") {
				continue
			}
			if count >= len(ch.Sections) {
				return ErrTrust
			}
			sec := ch.Sections[count]
			if sec.Scope != name || sec.Box != i {
				return ErrTrust
			}
			count++
			if key, ok := checked[i]; ok {
				if !bytes.Equal(key, sec.Secret) {
					return ErrTrust
				}
				continue
			}
			files, err := s.openSection(ctx, h[at], sec, deltaBase(name, scopes, previous))
			if err != nil || !sameFiles(files, view.byScope[name]) {
				return ErrTrust
			}
			checked[i] = sec.Secret
		}
		if count == 0 || count != len(ch.Sections) {
			return ErrTrust
		}
	}
	return nil
}

func (s *session) openSection(ctx context.Context, p publication, sec section, base map[string][]byte) (map[string][]byte, error) {
	if sec.Box <= 0 || sec.Box >= len(p.boxes) {
		return nil, ErrTrust
	}
	raw := p.boxes[sec.Box].data
	plain, err := s.age.Decrypt(ctx, ageprovider.Data, 1, sec.Secret, io.NopCloser(bytes.NewReader(raw)))
	if err != nil {
		return nil, ErrTrust
	}
	defer clear(plain)
	return decodeProjection(plain, p.Channel, p.Number, sec.Scope, base)
}

func (s *session) projection(ctx context.Context, h history, r *ring, at int) (map[string][]byte, error) {
	j := at + len(r.History) - len(h)
	if j < 0 {
		return nil, ErrAccess
	}
	previous := make(map[string]map[string][]byte)
	for _, ch := range r.History[:j+1] {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		next := make(map[string]map[string][]byte)
		left := 128 << 20
		for _, sec := range ch.Sections {
			subset, err := s.openSection(ctx, h[ch.Number-1], sec, previous[sec.Scope])
			if err != nil {
				return nil, err
			}
			for path, data := range subset {
				left -= len(path) + len(data)
				if left < 0 {
					return nil, ErrLimit
				}
			}
			next[sec.Scope] = subset
		}
		previous = next
	}
	files := make(map[string][]byte)
	for _, subset := range previous {
		for name, data := range subset {
			if _, exists := files[name]; exists {
				return nil, ErrTrust
			}
			files[name] = data
		}
	}
	return files, nil
}
