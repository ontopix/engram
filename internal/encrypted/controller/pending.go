//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/checkout/host"
	"github.com/ontopix/engram/internal/encrypted/keyvault"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/plainblock"
	"github.com/ontopix/engram/internal/encrypted/securestate"
	"github.com/ontopix/engram/internal/fsatomic"
	"github.com/ontopix/engram/internal/gitraw"
)

// The archive carries no credentials or mutable controller state. Its exact
// verified base must exist in the independently acquired replacement clone.
type pendingManifest struct {
	Outer, Digest string
	Base          bundle.Proof
	Commits       int
	Payload       string
	// Absent for the original single packet. Otherwise every length is
	// authenticated and commits to one complete sequential ciphertext.
	Packets []int `json:",omitempty"`
}

func (s *session) pendingPurpose() string {
	// Bind the logical destination and independent trust root, never the
	// physical path of a checkout or the current (possibly later) tip.
	raw, _ := json.Marshal(struct {
		Binding outergit.Binding
		Anchor  signer
		Channel string
	}{s.binding(), s.state.Anchor, s.state.Checked.Proof.Source.Channel})
	return "engram/pending/v1/" + s.purpose() + "/" + hash(raw)
}

func (s *session) pendingBinding(m pendingManifest) bundle.Binding {
	return bundle.Binding{
		Channel: m.Base.Source.Channel,
		Policy:  hash([]byte(s.pendingPurpose() + "/" + m.Outer + "/" + m.Digest)),
		Writer:  hash(s.keys.Public.Writer),
	}
}

// Exchange files and review copies must survive the loss of the home.
// The storage and checkout packages separately reject Git and path aliases.
func outsideHome(home, path string) bool {
	dir, err := os.Stat(home)
	if err != nil || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	for p := filepath.Dir(path); p != "/"; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err != nil || !info.IsDir() || os.SameFile(dir, info) {
			return false
		}
	}
	return true
}

func (s *session) pendingArchive(ctx context.Context) (Result, error) {
	if _, err := s.queueBlock(); err != nil {
		return Result{}, err
	}
	backup := s.req.Action == "encrypted.backup"
	if backup && !outsideHome(s.req.Home, s.req.Out) ||
		!backup && (!outsideHome(s.req.Home, s.req.In) || !outsideHome(s.req.Home, s.req.To)) {
		return Result{}, ErrConflict
	}
	lock, err := s.lease(ctx)
	if err != nil {
		return Result{}, err
	}
	defer lock.Release()
	tip, err := s.accepted(ctx, false)
	if err != nil {
		return Result{}, ErrConflict
	}
	cp := s.state.Checked
	current, err := s.codec.Resume(ctx, s.state.Root, cp.Proof, cp.Proof.Source)
	if err != nil {
		return Result{}, err
	}
	keys, err := s.queueKeys(ctx, current)
	if err != nil {
		return Result{}, err
	}
	if backup {
		if tip == current.Range().Tip {
			return Result{}, ErrConflict
		}
		return s.backupPending(ctx, current, keys, tip)
	}
	if tip != current.Range().Tip {
		return Result{}, ErrConflict
	}
	data, err := securestate.ReadArchive(s.req.In)
	if err != nil || hash(data) != s.req.ExpectBackup {
		return Result{}, ErrTrust
	}
	review, err := s.decodePending(ctx, data, current)
	if err != nil {
		return Result{}, err
	}
	if err = s.installReview(ctx, review, tip); err != nil {
		return Result{}, err
	}
	r := s.status("restored-for-review")
	r.BackupSHA256 = s.req.ExpectBackup
	r.PendingCommits = review.commits
	return r, nil
}

func (s *session) unchangedCheckout(ctx context.Context, tip gitraw.OID) bool {
	state, err := s.store.Read(stateName)
	if err != nil || s.old == nil || !bytes.Equal(state, s.old) {
		return false
	}
	again, err := s.accepted(ctx, false)
	return err == nil && tip == again && ctx.Err() == nil
}

func (s *session) backupPending(ctx context.Context, current *bundle.Verified, keys map[string][]byte, tip gitraw.OID) (Result, error) {
	q, err := s.codec.PlanData(ctx, s.state.Root, current, tip, keys)
	if err != nil {
		return Result{}, err
	}
	cp := s.state.Checked
	m := pendingManifest{Outer: cp.Outer, Digest: cp.Digest, Base: cp.Proof, Commits: q.Count()}
	encrypt := func(ctx context.Context, src io.Reader, out io.Writer) error {
		packet, err := s.age.Encrypt(ctx, ageprovider.Data, []string{s.keys.Public.Recipient}, io.NopCloser(src))
		if err != nil {
			return err
		}
		_, err = out.Write(packet)
		return err
	}
	var payload []byte
	for start := 0; start < q.Count(); {
		delta, end, err := q.Next(ctx, start)
		if err != nil {
			return Result{}, err
		}
		sealed, err := s.codec.Seal(ctx, delta, s.pendingBinding(m), encrypt)
		if err != nil {
			return Result{}, err
		}
		before := len(payload)
		for _, part := range sealed.Parts {
			if int64(len(part.Data)) > s.codec.Limits.PackageBytes-int64(len(payload)) {
				return Result{}, ErrLimit
			}
			payload = append(payload, part.Data...)
		}
		if start != 0 || end != q.Count() {
			m.Packets = append(m.Packets, len(payload)-before)
		}
		start = end
	}
	m.Payload = hash(payload)
	plain, err := json.Marshal(m)
	if err != nil {
		return Result{}, ErrConflict
	}
	defer clear(plain)
	header, err := keyvault.Seal(s.master, s.pendingPurpose(), plain)
	if err != nil {
		return Result{}, ErrCapability
	}
	data := binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(header)+len(payload)), uint32(len(header)))
	data = append(data, header...)
	data = append(data, payload...)
	if !s.unchangedCheckout(ctx, tip) || securestate.WriteArchive(s.req.Out, data) != nil {
		return Result{}, ErrConflict
	}
	r := s.status("backed-up-pending")
	r.BackupSHA256 = hash(data)
	r.PendingCommits = m.Commits
	return r, nil
}

type reviewCopy struct {
	history *bundle.Verified
	commits int
}

func (s *session) decodePending(ctx context.Context, data []byte, current *bundle.Verified) (reviewCopy, error) {
	if len(data) < 5 {
		return reviewCopy{}, ErrTrust
	}
	n := int(binary.BigEndian.Uint32(data))
	if n == 0 || n >= len(data)-4 || int64(len(data)-4-n) > s.codec.Limits.PackageBytes {
		return reviewCopy{}, ErrTrust
	}
	plain, err := keyvault.Unseal(s.master, s.pendingPurpose(), data[4:4+n])
	if err != nil {
		return reviewCopy{}, ErrTrust
	}
	defer clear(plain)
	var m pendingManifest
	packet := data[4+n:]
	cp := s.state.Checked
	if !canonical(plain, &m) || m.Commits < 1 || !identifier(m.Outer, s.binding().Format.HexWidth()) ||
		!identifier(m.Digest, 64) || m.Payload != hash(packet) || m.Base.Source.Channel != cp.Proof.Source.Channel ||
		len(m.Base.Operations) > len(cp.Proof.Operations) {
		return reviewCopy{}, ErrTrust
	}
	same := len(m.Base.Operations) == len(cp.Proof.Operations)
	if same != (m.Outer == cp.Outer) || same != (m.Digest == cp.Digest) {
		return reviewCopy{}, ErrTrust
	}
	base, err := s.codec.Resume(ctx, s.state.Root, m.Base, m.Base.Source)
	if err != nil || !current.IncludesBase(ctx, base) {
		return reviewCopy{}, ErrTrust
	}
	keys, err := s.queueKeys(ctx, base)
	if err != nil {
		return reviewCopy{}, err
	}
	packets, err := m.split(packet)
	if err != nil {
		return reviewCopy{}, err
	}
	remaining := m.Commits
	for _, ciphertext := range packets {
		v, err := s.openPacket(ctx, s.pendingBinding(m), ciphertext, s.keys.Identity, base)
		if err != nil {
			return reviewCopy{}, err
		}
		n := v.DataCommits(ctx, keys)
		if n <= 0 || n > remaining {
			return reviewCopy{}, ErrTrust
		}
		remaining -= n
		base = v
	}
	if remaining != 0 {
		return reviewCopy{}, ErrTrust
	}
	return reviewCopy{base, m.Commits}, nil
}

// Validate every offset before asking the private provider to open data.
// Alternate encodings of a single-packet backup are not accepted.
func (m pendingManifest) split(payload []byte) ([][]byte, error) {
	if len(payload) == 0 || m.Commits < 1 {
		return nil, ErrTrust
	}
	if m.Packets == nil {
		return [][]byte{payload}, nil
	}
	if len(m.Packets) < 2 || len(m.Packets) > m.Commits {
		return nil, ErrTrust
	}
	parts := make([][]byte, 0, len(m.Packets))
	for _, n := range m.Packets {
		if n <= 0 || n > len(payload) {
			return nil, ErrTrust
		}
		parts = append(parts, payload[:n:n])
		payload = payload[n:]
	}
	if len(payload) != 0 {
		return nil, ErrTrust
	}
	return parts, nil
}

// Build the historical checkout under private custody. Mark it before
// making it visible, without registering it as a new synchronization root.
func (s *session) installReview(ctx context.Context, review reviewCopy, tip gitraw.OID) error {
	dst := s.req.To
	id, err := checkout.DestinationID(dst)
	if err != nil {
		return ErrConflict
	}
	if _, err = os.Lstat(dst); !os.IsNotExist(err) {
		return ErrConflict
	}
	parent, err := os.Open(filepath.Dir(dst))
	if err != nil {
		return ErrConflict
	}
	defer parent.Close()
	if host.TryLock(parent) != nil {
		return ErrConflict
	}
	tmp, err := os.MkdirTemp(parent.Name(), ".engram-review-")
	if err != nil {
		return ErrCapability
	}
	original, err := os.Lstat(tmp)
	if err != nil {
		return ErrConflict
	}
	defer func() {
		if st, err := os.Lstat(tmp); err == nil && os.SameFile(original, st) {
			_ = os.RemoveAll(tmp)
		}
	}()
	const branch = "refs/heads/recovered"
	path := filepath.Join(tmp, "review")
	v := review.history
	p, err := checkout.StageScoped(ctx, v, v.Range(), path, branch)
	if err != nil {
		return ErrConflict
	}
	if p.Install(ctx) != nil || checkout.VerifyInstalled(ctx, path, branch, v.Range(), p.Receipt()) != nil {
		return ErrConflict
	}
	var nonce [32]byte
	rand.Read(nonce[:])
	marker := hex.EncodeToString(nonce[:])
	if plainblock.Mark(ctx, path, marker) != nil || !s.unchangedCheckout(ctx, tip) {
		return ErrConflict
	}
	if now, err := checkout.DestinationID(dst); err != nil || now != id || ctx.Err() != nil {
		return ErrConflict
	}
	if ok, err := fsatomic.RenameNoReplace(path, dst); err != nil || !ok {
		return ErrConflict
	}
	if parent.Sync() != nil || plainblock.Check(ctx, dst, marker) != nil {
		return ErrConflict
	}
	return nil
}
