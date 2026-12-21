package bundle

// Synthetic E0 interop only. No credential, transport, or live store input.
// The independent Python harness is the trusted fixture issuer. The signing
// key set is restricted to that issuer's three test keys, not a production
// point validator. Opaque samples deliberately have no cryptographic content.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

const xDir = "../../../tools/encrypted-transport"

type xFrame struct {
	Record    string            `json:"record"`
	Signature string            `json:"signature"`
	Payload   map[string]string `json:"payload"`
	Commit    string            `json:"commit"`
	OID       string            `json:"oid"`
	ID        string            `json:"record_id"`
}
type xPlain struct{ Directory, Header, Bundle string }
type xExpected struct {
	Active          string
	InnerTip        string `json:"inner_tip"`
	Pending         bool
	Revision, Epoch int64
	Access          []string
}
type xStory struct {
	Channel, Ref, Outer, Inner, Opener string
	Keys                               map[string]string `json:"signing_keys"`
	Frames                             []xFrame
	Expected                           []xExpected
	Plain                              map[int]xPlain `json:"synthetic_plaintext"`
	DirectoryDigest                    map[int]string `json:"directory_sha256"`
	DataDigest                         map[int]string `json:"data_sha256"`
}

type xInputs struct {
	*xStory
	records   []wire.Record
	blobs     []map[string][]byte
	authority *wire.AdminHistory
	points    wire.PointValidator
	strict    wire.PointValidator
	history   *access.History
	ring      *access.Ring
	native    *ageprovider.Provider
	identity  []byte
}

var errVector = errors.New("inconsistent synthetic vector")

func xRead(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(xDir, name))
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > 2<<20 {
		t.Fatal("oversized fixture")
	}
	return data
}
func xLoad(t *testing.T, raw []byte, name string) *xStory {
	t.Helper()
	var doc struct{ Stories map[string]*xStory }
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	s := doc.Stories[name]
	if s == nil || len(s.Frames) == 0 || len(s.Frames) != len(s.Expected) {
		t.Fatal("missing story")
	}
	return s
}

// Raw commit bytes have to hash to the same ID as the independent Go
// construction from the frame's fields. SHA-1 is used only for Git identity.
func xCommit(format string, raw string) string {
	block := []byte(fmt.Sprintf("commit %d\x00%s", len(raw), raw))
	if format == "sha1" {
		return fmt.Sprintf("%x", sha1.Sum(block))
	}
	return fmt.Sprintf("%x", sha256.Sum256(block))
}
func (x *xInputs) inspect(ctx context.Context) error {
	s := x.xStory
	if len(s.Frames) == 0 || len(s.Frames) != len(s.Expected) || len(s.Frames) > 128 {
		return errVector
	}
	if x.native != nil && x.strict == nil {
		return wire.ErrCapability
	}
	format, err := gitraw.ParseObjectFormat(s.Outer)
	if err != nil {
		return err
	}
	var commits []wire.Commit
	parent := ""
	for _, f := range s.Frames {
		raw := []byte(f.Record)
		r, err := wire.ParseRecord(raw)
		if err != nil {
			return err
		}
		sig, err := hex.DecodeString(f.Signature)
		if err != nil || len(sig) != ed25519.SignatureSize {
			return errVector
		}
		// Native interop restricts both readers to the same intersection.
		// In addition to A, the Python reader tests the encoded point R.
		// This is narrower than the general draft.2 signature domain.
		if x.strict != nil {
			if err := x.strict([32]byte(sig[:32])); err != nil {
				return err
			}
		}
		blobs := make(map[string][]byte)
		for path, encoded := range f.Payload {
			b, err := hex.DecodeString(encoded)
			if err != nil {
				return err
			}
			blobs[path] = b
		}
		if len(blobs) != len(r.Files) {
			return errVector
		}
		c := wire.Commit{OID: f.OID, Parent: parent, Record: raw, Signature: sig}
		for _, file := range r.Files {
			b, ok := blobs[file.Path]
			if !ok {
				return errVector
			}
			c.Payloads = append(c.Payloads, wire.Blob{Path: file.Path, Body: bytes.NewReader(b)})
		}
		commits = append(commits, c)
		x.records = append(x.records, r)
		x.blobs = append(x.blobs, blobs)
		parent = f.OID
	}
	history, err := wire.Inspect(ctx, wire.Binding{Channel: s.Channel, Ref: s.Ref, Outer: s.Outer}, wire.Limits{Records: 128, Bytes: 2 << 20}, commits)
	if err != nil {
		return err
	}
	allowed := map[[32]byte]bool{}
	for _, role := range []string{"north", "east", "admin"} {
		k, err := hex.DecodeString(s.Keys[role])
		if err != nil || len(k) != ed25519.PublicKeySize {
			return errVector
		}
		allowed[[32]byte(k)] = true
	}
	if len(allowed) != 3 {
		return errVector
	}
	x.points = func(k [32]byte) error {
		if !allowed[k] {
			return wire.ErrKey
		}
		if x.strict != nil {
			return x.strict(k)
		}
		return nil
	}
	root, _ := hex.DecodeString(s.Keys["admin"])
	x.authority, err = history.VerifyAdmin(ctx, root, x.points)
	if err != nil {
		return err
	}
	for i, c := range commits {
		r, f := x.records[i], s.Frames[i]
		raw, err := r.MarshalText()
		if err != nil || !bytes.Equal(raw, c.Record) {
			return errVector
		}
		id, err := wire.RecordID(raw, c.Signature)
		if err != nil || id != f.ID {
			return errVector
		}
		envelope := outergit.Envelope{Kind: outergit.Kind(r.Kind), Record: raw, Signature: c.Signature, Payloads: x.blobs[i]}
		oid, err := outergit.CommitID(format, c.Parent, envelope)
		if err != nil || oid != f.OID || xCommit(s.Outer, f.Commit) != oid {
			return errVector
		}
		if r.Kind == wire.Policy {
			target, err := wire.PolicyTarget(x.blobs[i]["access.age"], x.blobs[i]["keys.age"])
			if err != nil || i == 0 || target != x.records[i-1].Target {
				return errVector
			}
		}
		// Round trip the Go canonical bytes, including the detached signatures.
		f.Record = string(raw)
		f.ID = id
		f.OID = oid
		f.Signature = hex.EncodeToString(c.Signature)
		for path, b := range envelope.Payloads {
			f.Payload[path] = hex.EncodeToString(b)
		}
		s.Frames[i] = f
	}
	return nil
}

// The Python opaque fixtures deliberately use symbolic hyphenated aliases.
// Only the test adapter maps them into the alphanumeric token namespace.
// Native fixtures pass through byte-for-byte, with no such translation.
var xAliases = strings.NewReplacer(
	"test-new-r", "testnewr", "test-north", "testnorth", "test-south", "testsouth",
	"test-east", "testeast", "test-r", "testr", "test-epoch", "testepoch",
)

type xSymbols struct{}

func (xSymbols) ValidateRecipient(_ context.Context, s string) error {
	switch s {
	case "testnorth", "testsouth", "testeast", "testr", "testnewr", "testepoch1", "testepoch2", "testepoch3":
		return nil
	}
	return errVector
}
func (xSymbols) Recipient(_ context.Context, b []byte) (string, error) {
	switch string(b) {
	case "TEST1", "TEST2", "TEST3":
		return "testepoch" + string(b[4:]), nil
	}
	return "", errVector
}

type xKeys struct{ validate wire.PointValidator }

func (k xKeys) ValidateSigningKey(_ context.Context, key [32]byte) error { return k.validate(key) }
func (x *xInputs) policies(ctx context.Context) (*wire.SignedHistory, error) {
	var list []access.Policy
	byID := map[string]int{}
	reader := access.Codec{Age: xSymbols{}, Signing: xKeys{x.points}}
	if x.native != nil {
		reader.Age = x.native
	}
	for i, r := range x.records {
		if r.Kind != wire.Policy {
			continue
		}
		count := len(x.Expected[i].Access)
		if x.native != nil {
			n, err := ageprovider.StanzaCount(x.blobs[i]["keys.age"])
			if err != nil || n != count {
				return nil, errVector
			}
		}
		p := access.Policy{Scope: access.Scope{Channel: x.Channel, Revision: r.Revision, Epoch: r.Epoch}, ID: x.Frames[i].ID, KeyStanzas: count, AccessStanzas: 1, Superseded: i >= 2 && x.records[i-2].Kind == wire.Authorize}
		byID[p.ID] = i
		list = append(list, p)
	}
	if len(list) == 0 {
		return nil, errVector
	}
	last := list[len(list)-1]
	var ring *access.Ring
	var err error
	if x.native == nil {
		var tokens [][]byte
		for i := int64(1); i <= last.Epoch; i++ {
			tokens = append(tokens, []byte("TEST"+strconv.Itoa(int(i))))
		}
		ring, err = reader.NewRing(ctx, last.Scope, tokens)
		x.Opener = "testnorth"
		if last.Epoch == 3 {
			x.Opener = "testeast"
		}
	} else {
		recipient, e := x.native.Recipient(ctx, x.identity)
		if e != nil || recipient != x.Opener {
			return nil, errVector
		}
		raw, e := x.native.Decrypt(ctx, ageprovider.Keyring, last.KeyStanzas, x.identity, io.NopCloser(bytes.NewReader(x.blobs[byID[last.ID]]["keys.age"])))
		if e != nil {
			return nil, e
		}
		ring, err = reader.ParseRing(ctx, last.Scope, raw)
		clear(raw)
	}
	if err != nil {
		return nil, err
	}
	x.ring = ring
	writers := map[string][]wire.Writer{}
	trust := access.Trust{Channel: x.Channel, Administrator: x.Keys["admin"], Retired: []access.Retirement{}}
	view := access.View{Recipient: x.Opener, Now: 1900000000}
	h, err := reader.Audit(ctx, trust, ring, list, view, func(ctx context.Context, p access.Policy, key []byte) ([]byte, error) {
		i := byID[p.ID]
		var b []byte
		if x.native == nil {
			b = []byte(xAliases.Replace(x.Plain[i+1].Directory))
		} else {
			plain, e := x.native.Decrypt(ctx, ageprovider.SingleControl, 1, key, io.NopCloser(bytes.NewReader(x.blobs[i]["access.age"])))
			if e != nil {
				return nil, e
			}
			if digest(plain) != x.DirectoryDigest[i+1] {
				clear(plain)
				return nil, errVector
			}
			b = plain
		}
		d, e := reader.ParseDirectory(ctx, p.Scope, b)
		if e != nil {
			clear(b)
			return nil, e
		}
		got := []string{d.Recovery}
		for _, m := range d.Members {
			got = append(got, m.Recipient)
		}
		want := slices.Clone(x.Expected[i].Access)
		if x.native == nil {
			for j, k := range want {
				want[j] = xAliases.Replace(k)
			}
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			clear(b)
			return nil, errVector
		}
		return b, nil
	})
	if err != nil {
		return nil, err
	}
	x.history = h
	for id, roster := range h.WritersByPolicy() {
		writers[id] = []wire.Writer{}
		for _, w := range roster {
			writers[id] = append(writers[id], wire.Writer{Member: w.Member, Key: w.Key})
		}
	}
	return x.authority.VerifyWriters(ctx, writers)
}

func (x *xInputs) check(ctx context.Context, open func(int, Binding) (*Opened, error)) error {
	if err := x.inspect(ctx); err != nil {
		return fmt.Errorf("public: %w", err)
	}
	defer func() {
		if x.ring != nil {
			x.ring.Destroy()
		}
	}()
	signed, err := x.policies(ctx)
	if err != nil {
		return fmt.Errorf("policy: %w", err)
	}
	tip, active := "-", "-"
	ops := map[string]bool{}
	for i, r := range x.records {
		expected := x.Expected[i]
		switch r.Kind {
		case wire.Policy:
			active = x.Frames[i].ID
		case wire.Data:
			writer, ok := signed.WriterFingerprint(x.Frames[i].ID)
			if !ok {
				return errVector
			}
			b := Binding{Channel: x.Channel, Policy: active, Writer: writer}
			p, e := open(i, b)
			if e != nil {
				return fmt.Errorf("data %d: %w", i+1, e)
			}
			if string(p.span.Tip.Format()) != x.Inner || ops[p.operation] {
				return errVector
			}
			base := "-"
			if p.span.Base.Valid() {
				base = p.span.Base.String()
			}
			if base != tip {
				return errVector
			}
			tip = p.span.Tip.String()
			ops[p.operation] = true
		}
		if expected.Active != active || expected.InnerTip != tip || expected.Pending != (r.Kind == wire.Authorize) || expected.Epoch != r.Epoch || expected.Revision != r.Revision {
			return errVector
		}
	}
	return nil
}

// The opaque fixture checks header and digest continuity only. Its inner
// single-file Git history is deliberately outside managed-store conformance.
func xOpaque(ctx context.Context, s *xStory) error {
	x := xInputs{xStory: s}
	return x.check(ctx, func(i int, b Binding) (*Opened, error) {
		c := s.Plain[i+1]
		pack, err := hex.DecodeString(c.Bundle)
		if err != nil {
			return nil, err
		}
		return parseData(b, append([]byte(c.Header), pack...))
	})
}

func TestDraftTwoCorpus(t *testing.T) {
	raw := xRead(t, "vectors.json")
	// Restrict the fixture trust anchor to this exact public corpus.
	if digest(raw) != "d0ea385eb3b76a848a2fa70bec3b60415ab8545905905664bc9333a0d5f0c6dd" {
		t.Fatal("unreviewed corpus")
	}
	for _, name := range []string{"worked", "handover"} {
		t.Run(name, func(t *testing.T) {
			s := xLoad(t, raw, name)
			if err := xOpaque(t.Context(), s); err != nil {
				t.Fatal(err)
			}
			t.Logf("verified %d synthetic records and expected private observations", len(s.Frames))
			if os.Getenv("ENGRAM_TEST_PYTHON_READER") == "1" {
				path := filepath.Join(t.TempDir(), "frames.json")
				data, err := json.Marshal(s.Frames)
				if err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, "python3", "-B", "vectors.py", "compare", name, path)
				cmd.Dir = xDir
				if err = cmd.Run(); err != nil {
					t.Fatal("Python reader disagrees:", err)
				}
				t.Log("Python confirmed exact frame bytes")
			}
		})
	}
	var rows [][]json.RawMessage
	if err := json.Unmarshal(xRead(t, "negative.json"), &rows); err != nil || len(rows) != 41 {
		t.Fatal("negative table")
	}
	for n, row := range rows {
		var seq int
		var field, before, after, category string
		if len(row) != 5 {
			t.Fatal("negative row")
		}
		for j, v := range []any{&seq, &field, &before, &after, &category} {
			if err := json.Unmarshal(row[j], v); err != nil {
				t.Fatal(err)
			}
		}
		t.Run(fmt.Sprintf("negative-%02d-%s-%s", n+1, field, category), func(t *testing.T) {
			// Reload each fixture independently, including maps and detached signatures.
			s := xLoad(t, raw, "worked")
			f := &s.Frames[seq-1]
			change := func(raw string) string {
				if !strings.Contains(raw, before) || before == after {
					t.Fatal("mutation did not apply")
				}
				return strings.Replace(raw, before, after, 1)
			}
			switch field {
			case "record":
				f.Record = change(f.Record)
			case "commit":
				f.Commit = change(f.Commit)
			case "clear":
				c := s.Plain[seq]
				if c.Directory != "" {
					c.Directory = change(c.Directory)
				} else {
					pack, err := hex.DecodeString(c.Bundle)
					if err != nil {
						t.Fatal(err)
					}
					changed := change(c.Header + string(pack))
					head, body, ok := strings.Cut(changed, "\n\n")
					if !ok {
						t.Fatal("fixture boundary")
					}
					c.Header = head + "\n\n"
					c.Bundle = hex.EncodeToString([]byte(body))
				}
				s.Plain[seq] = c
			default:
				t.Fatal("unknown mutation")
			}
			if err := xOpaque(t.Context(), s); err == nil {
				t.Fatal("Go accepted invalid case")
			}
		})
	}
}
