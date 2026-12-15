//go:build darwin && arm64 && !ios && ed25519lab

package cloneflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/clonejournal"
	"github.com/ontopix/engram/internal/encrypted/evidence"
	"github.com/ontopix/engram/internal/encrypted/install"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
)

const budgetAttachment = 256 << 10

// The existing fixture owns the source lock, the offline key and isolated
// controllers. Extend its three commits before signing any creation order.
func (m *budgetMeter) fixture() *fixture {
	t := m.t
	f := fixtureFor(t, "sha1", "sha256")
	dir := filepath.Join(private(t), "writer")
	budgetOK(t, os.Rename(f.origin, dir))
	f.origin = dir
	f.expires = time.Now().Add(25 * time.Minute).Unix()
	f.publisher.data.Limits = budgetLimits()
	// Deterministic incompressible bytes, unrelated to any generated key.
	asset := make([]byte, budgetAttachment)
	for i := 0; i < len(asset); i += sha256.Size {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(i))
		sum := sha256.Sum256(n[:])
		copy(asset[i:], sum[:])
	}
	budgetOK(t, os.WriteFile(filepath.Join(dir, "synthetic.bin"), asset, 0600))
	git(t, dir, "add", "--", "synthetic.bin")
	git(t, dir, "commit", "-q", "--no-gpg-sign", "-m", "Synthetic binary")
	tip := incrementSource(t, f, "Synthetic edit after attachment")
	m.phase("full_export", func() {
		var err error
		f.export, err = f.publisher.data.Export(t.Context(), dir, gitraw.OID{}, tip)
		budgetOK(t, err)
	})
	if f.export.Range().Length < budgetAttachment || f.export.Range().Length > 2<<20 {
		t.Fatal("unexpected full bundle size")
	}
	return f
}

func TestBudgetEncryptedTransport(t *testing.T) {
	m := budgetStart(t)
	f := m.fixture()
	var initial publication
	m.phase("genesis_publish_and_verify", func() { initial = f.publish(t) })
	var l *membershipLab
	m.phase("genesis_handoff", func() { l = membershipStart(t, f, initial) })
	l.author.reader.data.Limits = budgetLimits()
	l.observer.reader.data.Limits = budgetLimits()
	m.controls(l, "genesis", 1)
	t.Logf("budget genesis commits=5 attachment_bytes=%d bundle_bytes=%d data_bytes=%d",
		budgetAttachment, f.export.Range().Length, len(initial.entries[2].Payloads["parts/00000000"]))

	probe := membershipInvite(t, f.cfg, f.member, initial.release.Result, initial.receipt, f.expires-60)
	probe.reader.data.Limits = budgetLimits()
	_, _, err := probe.membershipRead(t.Context(), initial.release.Result)
	budgetOK(t, err)
	writer, host := m.writer(l)
	m.update(l, writer, host, "before_grant")
	m.reject(l, probe)
	m.change(l, "rotate")
	receipt := m.change(l, "admit")
	m.clonePair(l, receipt)
	m.update(l, writer, host, "after_grant")
	if _, _, err := l.settledTransfers(l.state); err != nil || len(l.uploads) != 2 || len(l.transfers) != 4 {
		t.Fatal("unsettled transfer inventory")
	}
}

// Use only the private synthetic source. No remote, hook, external transport
// or machine configuration can be supplied by an input record.
func (m *budgetMeter) plain(f *fixture, head evidence.Checkpoint) (string, time.Duration) {
	t := m.t
	dest := filepath.Join(private(t), "plain")
	elapsed := m.phase("plain_clone_audit", func() {
		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", "-c", "core.hooksPath=/dev/null", "-c", "protocol.allow=never", "-c", "protocol.file.allow=always",
			"clone", "--quiet", "--template=", "--no-local", "--no-tags", "--single-branch", "--branch=local", "--", f.origin, dest)
		cmd.Dir = filepath.Dir(dest)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1",
			"GIT_ALLOW_PROTOCOL=file", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0"}
		budgetOK(t, cmd.Run())
		s, err := managedread.Open(ctx, dest)
		budgetOK(t, err)
		a, err := s.AuditAccepted(ctx)
		budgetOK(t, err)
		if a.Tip != head.Tip || len(a.Audits) != 6 || !a.Raw.Complete || a.Validation.HasErrors() {
			t.Fatal("plaintext baseline did not audit the same six commits")
		}
	})
	return dest, elapsed
}

func (m *budgetMeter) encrypted(l *membershipLab, receipt string) (string, time.Duration) {
	t := m.t
	ctx := t.Context()
	head := l.state.Floor
	cfg := l.f.cfg
	cfg.Scratch = private(t)
	r, err := Open(ctx, cfg)
	budgetOK(t, err)
	r.data.Limits = budgetLimits()
	dest := filepath.Join(private(t), "encrypted")
	j, order, invite := inviteIncrement(t, l.f, r, head, receipt, dest, "refs/heads/local", l.applicant)
	before, err := j.Read(ctx)
	budgetOK(t, err)
	var state clonejournal.State
	var got Result
	receive := m.phase("encrypted_receive", func() {
		state, got, err = r.Receive(ctx, j, before.Generation, l.applicant, nil)
		budgetOK(t, err)
	})
	if !exactObservation(state, got) || got.Checkpoint != head || got.Digest != l.state.Audit || !l.sameData(got) {
		t.Fatal("new member failed to recover prior ranges")
	}
	approval := install.Approval{Pin: j.Pin, Observed: state.Observed, Destination: dest,
		Attempt: nonce(), Operation: got.Data.OperationID(), Range: got.Data.Range(), Expires: order.expires}
	rechecked := false
	installTime := m.phase("encrypted_install_recheck", func() {
		done, err := install.Install(ctx, j, state.Generation, got.Data, approval, func(ctx context.Context) (install.Approval, error) {
			if rechecked || time.Now().Unix() >= min(order.expires, got.Expires) || r.Recheck(ctx, got, l.applicant, time.Now().Unix()) != nil {
				return install.Approval{}, ErrTrust
			}
			if _, err := order.match(r, j.Pin, invite); err != nil {
				return install.Approval{}, err
			}
			rechecked = true
			return install.Approval{Pin: j.Pin, Observed: state.Observed, Destination: order.destination, Attempt: approval.Attempt,
				Operation: got.Data.OperationID(), Range: got.Data.Range(), Expires: order.expires}, nil
		})
		budgetOK(t, err)
		saved, err := j.Read(ctx)
		budgetOK(t, err)
		if !rechecked || !reflect.DeepEqual(done, saved) || done.Installation.CompletedAt == 0 || done.Installation.Head != head {
			t.Fatal("installation was not confirmed")
		}
	})
	checkClean(t, dest, head.Tip)
	return dest, receive + installTime
}

func (m *budgetMeter) clonePair(l *membershipLab, receipt string) {
	t := m.t
	var plain, encrypted []time.Duration
	for i := range 3 {
		var p, e string
		var pt, et time.Duration
		if i%2 == 0 {
			p, pt = m.plain(l.f, l.state.Floor)
			e, et = m.encrypted(l, receipt)
		} else {
			e, et = m.encrypted(l, receipt)
			p, pt = m.plain(l.f, l.state.Floor)
		}
		plain = append(plain, pt)
		encrypted = append(encrypted, et)
		compareCheckouts(t, p, e)
		raw := git(t, e, "rev-list", "--objects", "--no-object-names", "HEAD")
		if len(strings.Fields(string(raw))) > budgetLimits().Objects {
			t.Fatal("object budget exceeded")
		}
		t.Logf("budget clone commits=6 objects=%d plain_disk_bytes=%d encrypted_disk_bytes=%d outer_disk_bytes=%d",
			bytes.Count(raw, []byte{'\n'}), budgetDisk(t, p), budgetDisk(t, e), budgetDisk(t, l.f.cfg.Bare))
	}
	budgetSummary(t, "plain_clone_audit", plain)
	budgetSummary(t, "encrypted_receive_install", encrypted)
}

// Exercise a second record beyond the allowed prefix, then cancel a fresh
// receive after the durable in-progress marker. Never clear that marker to
// make the fixture reusable. Other clients have independent journals.
func (m *budgetMeter) reject(l *membershipLab, c membershipClient) {
	t := m.t
	ctx := t.Context()
	head := l.uploads[0].Receipt.Head
	before, err := c.log.Read(ctx)
	budgetOK(t, err)
	for _, fault := range []string{"record_limit", "cancel"} {
		m.phase(fault, func() {
			cfg := l.f.cfg
			cfg.Scratch = private(t)
			r, err := Open(ctx, cfg)
			budgetOK(t, err)
			r.data.Limits = budgetLimits()
			prior, err := c.log.Read(ctx)
			budgetOK(t, err)
			j := c.log
			call, cancel := context.WithCancel(ctx)
			defer cancel()
			if fault == "record_limit" {
				r.data.Limits.Records = 1
			} else {
				ticks := 0
				j.Now = func(ctx context.Context) (int64, error) {
					ticks++
					if ticks == 2 {
						cancel()
					}
					return now(ctx)
				}
			}
			var trail *auditTrail
			s, got, err := r.receive(call, j, prior.Generation, c.key, nil, &trail)
			if fault == "record_limit" && !errors.Is(err, clonejournal.ErrInvalid) || fault == "cancel" && !errors.Is(err, context.Canceled) ||
				!reflect.DeepEqual(s, clonejournal.State{}) || got != (Result{}) || trail != nil {
				t.Fatal("failed acquisition leaked a result or missed the fault")
			}
			saved, err := c.log.Read(ctx)
			budgetOK(t, err)
			if saved.Generation <= prior.Generation || !saved.RefreshRequired || saved.Receiving != (fault == "cancel") ||
				saved.Observed != before.Observed || saved.Installation != before.Installation || saved.Receipt != before.Receipt || saved.Pending != (clonejournal.PendingAudit{}) {
				t.Fatal("failed acquisition advanced protected evidence")
			}
			if _, err := c.log.BeginInstall(ctx, saved.Generation, nonce()); !errors.Is(err, clonejournal.ErrBlocked) {
				t.Fatal("failed acquisition allowed installation")
			}
			entries, err := os.ReadDir(cfg.Scratch)
			budgetOK(t, err)
			if len(entries) != 0 {
				t.Fatal("quarantine residue")
			}
			budgetOK(t, r.CheckHead(ctx, head))
			checkClean(t, l.f.origin, head.Tip)
		})
	}
}
