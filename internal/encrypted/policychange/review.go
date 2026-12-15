//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package policychange

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"io"
	"slices"
	"strings"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

func identifier(s string, n int) bool {
	if n == 0 || len(s) != n || strings.Trim(s, "0") == "" {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f') {
			return false
		}
	}
	return true
}

func (m Mandate) valid() bool {
	return identifier(m.Attempt, 32) && identifier(m.Scope, 64)
}

// Keep the private evidence adapter's conservative ASCII ref subset.
func validRef(ref string) bool {
	if len(ref) > wire.MaxRefBytes || !strings.HasPrefix(ref, "refs/heads/") || strings.Contains(ref, "..") {
		return false
	}
	for part := range strings.SplitSeq(ref, "/") {
		if part == "" || part[0] == '.' || strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
		for _, c := range part {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
				return false
			}
		}
	}
	return true
}

func active(b evidence.Checkpoint) bool {
	return b.Sequence >= 3 && b.Target == "" && b.Deadline == 0 &&
		b.Epoch >= 1 && b.Epoch <= access.MaxEpochs && b.Revision >= b.Epoch && b.Revision <= (b.Sequence-1)/2 &&
		(b.Record == b.Policy && b.Revision > 1 || b.Record != b.Policy && (b.Revision == 1 || b.Sequence >= 2*b.Revision+2)) &&
		identifier(b.Channel, 32) && identifier(b.Destination, 64) && validRef(b.Ref) &&
		identifier(b.Commit, gitraw.ObjectFormat(b.Outer).HexWidth()) &&
		identifier(b.Tip, gitraw.ObjectFormat(b.Inner).HexWidth()) &&
		identifier(b.Record, 64) && identifier(b.Policy, 64)
}

// The controller authenticates every input link, including the closure and
// off-chain retirement inventory. Keep all targets and key fingerprints,
// never just the immediate parent or the last candidate for an epoch.
type history struct {
	targets, retired map[string]bool
	members          map[string]string // member fingerprint -> hex writer key or empty
	recovery         string
}

// Match the lab's 512-record ceiling, reserving A and P.
const maxParent = 512 - 2

func validate(in Input) (history, error) {
	b, d, r := in.Base, in.Active, in.Review
	var zero history
	if len(in.Superseded) > maxParent || b.Sequence > maxParent-int64(len(in.Superseded)) ||
		len(d.Members) > access.MaxMembers || len(r.Epochs) > access.MaxEpochs || in.Limits.Records < 2 || in.Limits.Bytes <= 0 {
		return zero, ErrLimit
	}
	if !active(b) || len(in.Administrator) != ed25519.PublicKeySize || b.Root != digest(in.Administrator) ||
		d.Scope != (access.Scope{Channel: b.Channel, Revision: b.Revision, Epoch: b.Epoch}) || d.Expires < 0 ||
		!r.Mandate.valid() || !identifier(r.Directory, 64) ||
		int64(len(r.Epochs)) < b.Epoch || int64(len(r.Epochs)) > b.Epoch+1 ||
		len(d.Recipient) == 0 || len(d.Recipient) > access.MaxControlBytes || digest([]byte(d.Recipient)) != r.Epochs[b.Epoch-1] ||
		len(d.Recovery) == 0 || len(d.Recovery) > access.MaxControlBytes {
		return zero, ErrInvalid
	}
	h := history{
		targets: make(map[string]bool), retired: make(map[string]bool),
		members: make(map[string]string), recovery: digest([]byte(d.Recovery)),
	}
	// wire keeps superseded targets retired even after the matching P
	// ends a pending run. Only a still-pending run forces rotation.
	if in.RetiredTargets == nil || int64(len(in.RetiredTargets)) > b.Sequence-2*b.Revision-1 ||
		b.Revision == 1 && len(in.RetiredTargets) > 0 {
		return zero, ErrInvalid
	}
	for _, target := range in.RetiredTargets {
		if !identifier(target, 64) || h.targets[target] {
			return zero, ErrInvalid
		}
		h.targets[target] = true
	}
	if err := h.replacements(b, r, in.Superseded); err != nil {
		return zero, err
	}
	budget := access.MaxControlBytes - len(d.Recipient) - len(d.Recovery)
	for _, m := range d.Members {
		if len(m.Recipient) == 0 || len(m.Recipient) > budget || len(m.WriterKey) > 64 {
			return zero, ErrInvalid
		}
		budget -= len(m.Recipient)
		id := digest([]byte(m.Recipient))
		if _, ok := h.members[id]; ok || id == h.recovery {
			return zero, ErrInvalid
		}
		h.members[id] = m.WriterKey
	}
	return h, nil
}

func (h history) replacements(b evidence.Checkpoint, r Review, run []Abandoned) error {
	parent := b
	commits, records := map[string]bool{b.Commit: true}, map[string]bool{b.Record: true, b.Policy: true}
	for n, old := range run {
		a := old.Authorization
		want := parent
		want.Sequence++
		want.Commit, want.Record, want.Target, want.Deadline = a.Commit, a.Record, a.Target, a.Deadline
		if old.Parent != parent || a != want || commits[a.Commit] || records[a.Record] ||
			!identifier(a.Commit, len(b.Commit)) || !identifier(a.Record, 64) || !identifier(a.Target, 64) ||
			a.Deadline <= 0 || h.targets[a.Target] || !identifier(old.Closure, 64) || old.OnAbandon == nil ||
			len(old.OnAbandon) > 2*access.MaxMembers+2 {
			return ErrInvalid
		}
		commits[a.Commit], records[a.Record] = true, true
		h.targets[a.Target] = true
		proposed := b.Epoch
		if len(old.OnAbandon) > 0 {
			proposed = old.OnAbandon[0].Epoch
		}
		if proposed < b.Epoch || proposed > b.Epoch+1 || proposed > access.MaxEpochs || n > 0 && proposed == b.Epoch {
			return ErrInvalid
		}
		epochKeys := int64(0)
		for _, k := range old.OnAbandon {
			switch k.Role {
			case access.EpochKey:
				epochKeys++
			case access.MemberKey, access.RecoveryKey, access.WriterKey:
			default:
				return ErrInvalid
			}
			if !identifier(k.Fingerprint, 64) || k.Epoch != proposed || h.retired[k.Fingerprint] {
				return ErrInvalid
			}
			h.retired[k.Fingerprint] = true
		}
		if epochKeys != proposed-b.Epoch {
			return ErrInvalid
		}
		parent = a
	}
	if r.Parent != parent || len(run) > 0 && int64(len(r.Epochs)) != b.Epoch+1 {
		return ErrInvalid
	}
	for _, fp := range r.Epochs {
		if !identifier(fp, 64) || h.retired[fp] {
			return ErrInvalid
		}
	}
	return nil
}

// Re-derive every identity with the pinned provider. Approval.Stage checks
// the ring manifest, but the manifest alone cannot authenticate its secrets.
type epochCheck struct {
	*ageprovider.Provider
	want  []string
	index int
}

func (p *epochCheck) Recipient(ctx context.Context, secret []byte) (string, error) {
	got, err := p.Provider.Recipient(ctx, secret)
	if err != nil || p.index >= len(p.want) || digest([]byte(got)) != p.want[p.index] {
		return "", access.ErrKey
	}
	p.index++
	return got, nil
}

func (s *staging) controls(ctx context.Context, codec access.Codec, age *epochCheck, h history, epoch string, directory []byte, recipients []string, ring []byte) error {
	i := &s.intent
	scope := access.Scope{Channel: i.Parent.Channel, Revision: i.Parent.Revision + 1, Epoch: int64(len(i.Epochs))}
	if digest(directory) != i.Directory || digest([]byte(epoch)) != i.Epochs[scope.Epoch-1] {
		return ErrInvalid
	}
	d, err := codec.ParseDirectory(ctx, scope, directory)
	if err != nil {
		return failure(ctx, err)
	}
	if d.Recipient != epoch || len(recipients) != len(d.Members)+1 || recipients[len(d.Members)] != d.Recovery {
		return ErrInvalid
	}
	for j, m := range d.Members {
		if recipients[j] != m.Recipient {
			return ErrInvalid
		}
	}
	if err := i.checkChange(d, h); err != nil {
		return err
	}
	s.clock.until = min(s.clock.until, d.Expires)
	if err := s.clock.check(ctx); err != nil {
		return err
	}
	checked, err := codec.ParseRing(ctx, scope, ring)
	if err != nil {
		return failure(ctx, err)
	}
	checked.Destroy()
	if age.index != len(i.Epochs) {
		return ErrInvalid
	}
	s.directory, err = age.Encrypt(ctx, ageprovider.SingleControl, []string{epoch}, io.NopCloser(bytes.NewReader(directory)))
	if err != nil {
		return failure(ctx, err)
	}
	s.keys, err = age.Encrypt(ctx, ageprovider.Keyring, recipients, io.NopCloser(bytes.NewReader(ring)))
	if err != nil {
		return failure(ctx, err)
	}
	return nil
}

// Match Approval.OnAbandon against this particular active directory and
// the staged change. The original access audit owns lifetime role history.
func (i *Intent) checkChange(d access.Directory, h history) error {
	i.PolicyExpires = d.Expires
	previous := len(h.members) + 1
	recovery := digest([]byte(d.Recovery))
	var fresh []access.Retirement
	add := func(role access.KeyRole, fp string) {
		fresh = append(fresh, access.Retirement{Role: role, Epoch: d.Epoch, Fingerprint: fp})
	}
	if d.Epoch != i.Parent.Epoch {
		add(access.EpochKey, i.Epochs[d.Epoch-1])
	}
	if recovery != h.recovery {
		add(access.RecoveryKey, recovery)
		i.Removed = append(i.Removed, h.recovery)
	}
	for _, m := range d.Members {
		fp := digest([]byte(m.Recipient))
		old, ok := h.members[fp]
		if !ok {
			add(access.MemberKey, fp)
		}
		if m.Role == access.Writer {
			key, err := hex.DecodeString(m.WriterKey)
			if err != nil || digest(key) == i.Parent.Root || h.retired[digest(key)] {
				return ErrInvalid
			}
			if old != m.WriterKey {
				add(access.WriterKey, digest(key))
			}
		}
		delete(h.members, fp)
		i.Recipients = append(i.Recipients, fp)
	}
	for fp := range h.members {
		i.Removed = append(i.Removed, fp)
	}
	i.Recipients = append(i.Recipients, recovery)
	slices.Sort(i.Recipients)
	slices.Sort(i.Removed)
	for _, fp := range i.Recipients {
		if h.retired[fp] || slices.Contains(i.Epochs, fp) || slices.Contains(i.Removed, fp) {
			return ErrInvalid
		}
	}
	if !slices.Equal(fresh, i.OnAbandon) || len(i.Removed) > 0 && d.Epoch == i.Parent.Epoch {
		return ErrInvalid
	}
	if len(i.Removed) == previous && !i.Recovery {
		return ErrDenied
	}
	if i.Recovery || h.recovery != recovery {
		if !slices.Contains(i.Recipients, i.Verifier) {
			return ErrDenied
		}
	} else if i.Verifier != "" {
		return ErrInvalid
	}
	return nil
}
