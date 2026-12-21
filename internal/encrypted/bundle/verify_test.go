package bundle

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
)

// Build an independently supplied authenticated frame, bypassing export
// so adversarial packs and invalid histories reach the receive path.
func incoming(t *testing.T, c Codec, span Range, raw []byte, operation string) *Opened {
	t.Helper()
	span.Digest = digest(raw)
	span.Length = int64(len(raw))
	p := Opened{binding: sourceBinding, span: span, operation: operation}
	r := recording{plain: append([]byte(p.header()), raw...)}
	data := make([]byte, len(r.plain)+1)
	opened, err := c.Open(t.Context(), sourceBinding, []Part{{partPath(0), int64(len(data)), digest(data), data}}, r.decrypt)
	check(t, err)
	return opened
}

func (f fixture) native(t *testing.T, c Codec, base gitraw.OID, operation string) *Opened {
	t.Helper()
	tip := f.head(t)
	f.git(t, nil, "update-ref", syntheticRef, tip.String())
	args := []string{"bundle", "create", "--version=3", "-", syntheticRef}
	if base.Valid() {
		args = append(args, "^"+base.String())
	}
	raw := f.git(t, nil, args...)
	return incoming(t, c, Range{Base: base, Tip: tip}, raw, operation)
}

const firstOp = "00000000000000000000000000000001"
const secondOp = "00000000000000000000000000000002"

func TestNativeThinAndSegmentedReissue(t *testing.T) {
	for _, format := range []gitraw.ObjectFormat{gitraw.SHA1, gitraw.SHA256} {
		t.Run(string(format), func(t *testing.T) {
			c, f := codec(t), setup(t, format)
			ctx := t.Context()
			base := f.head(t)
			d1 := f.native(t, c, gitraw.OID{}, firstOp)
			one, err := c.Verify(ctx, d1, nil, nil)
			check(t, err)
			tip := f.advance(t)
			d2 := f.native(t, c, base, secondOp)
			pack, err := d2.span.pack(d2.raw)
			check(t, err)
			inv, err := inspect(ctx, pack, format, c.Limits)
			check(t, err)
			blob := f.oid(t, string(f.git(t, nil, "rev-parse", base.String()+":image.bin")))
			if !inv.refs[blob] {
				t.Fatal("fixture did not produce an external delta against the base")
			}
			two, err := c.Verify(ctx, d2, one, nil)
			check(t, err)
			f.compare(t, two)
			if two.Range().Base != one.Range().Tip || two.Range().Tip != tip {
				t.Fatal("wrong range boundaries")
			}
			if one.OperationID() != firstOp || two.OperationID() != secondOp {
				t.Fatal("verified evidence must identify the current record")
			}
			// A different, otherwise valid range repeats D1's operation
			// in its authenticated header. It must yield no evidence.
			replay := incoming(t, c, d2.span, d2.raw, one.OperationID())
			if v, err := c.Verify(ctx, replay, one, nil); err != ErrHistory || v != nil {
				t.Fatal("duplicate operation accepted")
			}
			_, err = c.Verify(ctx, d2, nil, nil)
			reject(t, err)
			_, err = c.Verify(ctx, d1, one, nil)
			reject(t, err)
			_, err = c.Verify(ctx, d2, two, nil)
			reject(t, err)
			otherChannel := *d2
			otherChannel.binding.Channel = newBinding.Channel
			_, err = c.Verify(ctx, &otherChannel, one, nil)
			reject(t, err)
			// A new compression pass would at least change Git's original
			// prerequisite comment. Reissue must preserve even that comment.
			if !bytes.Contains(two.raw, []byte(" synthetic base\n")) {
				t.Fatal("missing original prerequisite comment")
			}
			manifest := []Range{one.Range(), two.Range()}
			var recovered []Range
			var prev *Verified
			for i, source := range []*Verified{one, two} {
				want := manifest[i]
				if want.Length != int64(len(source.raw)) || want.Tip.Format() != format || want.Digest != digest(source.raw) {
					t.Fatal("inconsistent source manifest")
				}
				var r recording
				sent, err := c.Reissue(ctx, source, want, newBinding, r.encrypt)
				check(t, err)
				again, err := c.Reissue(ctx, source, want, newBinding, new(recording).encrypt)
				check(t, err)
				if sent.OperationID() == again.OperationID() || source.operations[sent.OperationID()] {
					t.Fatal("reissue reused an operation ID")
				}
				p, err := c.Open(ctx, newBinding, sent.Parts, r.decrypt)
				check(t, err)
				if !bytes.Equal(source.raw, p.raw) {
					t.Fatal("original bundle changed")
				}
				prev, err = c.Verify(ctx, p, prev, nil)
				check(t, err)
				checkOperation(t, sent, &r, p, prev)
				recovered = append(recovered, prev.Range())
			}
			if !slices.Equal(manifest, recovered) {
				t.Fatal("replacement manifest mismatch")
			}
			f.compare(t, prev)
			r := new(recording)
			_, err = c.Reissue(ctx, one, two.Range(), newBinding, r.encrypt)
			reject(t, err)
			_, err = c.Reissue(ctx, nil, one.Range(), newBinding, r.encrypt)
			reject(t, err)
			_, err = c.Reissue(ctx, two, two.Range(), sourceBinding, r.encrypt)
			reject(t, err)
			missing := *two
			missing.raw = nil
			_, err = c.Reissue(ctx, &missing, two.Range(), newBinding, r.encrypt)
			reject(t, err)
			r.pad = 1
			_, err = c.Reissue(ctx, two, two.Range(), newBinding, r.encrypt)
			reject(t, err)
			clean(t, c)
		})
	}
}

type collision struct{}

func (collision) ReadObject(_ context.Context, id gitraw.OID) (gitraw.Object, error) {
	return gitraw.Object{OID: id, Type: gitraw.TypeBlob, Data: []byte("conflicting raw bytes")}, nil
}

func TestForeignMissingAndTrailingObjects(t *testing.T) {
	for _, format := range []gitraw.ObjectFormat{gitraw.SHA1, gitraw.SHA256} {
		t.Run(string(format), func(t *testing.T) {
			c, f := codec(t), setup(t, format)
			ctx := t.Context()
			d1 := f.native(t, c, gitraw.OID{}, firstOp)
			repo, err := gitraw.Discover(ctx, f.root)
			check(t, err)
			_, err = c.Verify(ctx, d1, nil, collision{})
			reject(t, err)
			span := d1.span
			ids := f.expected(t, span.Tip)
			foreign := strings.TrimSpace(string(f.git(t, []byte("secret outside closure"), "hash-object", "-w", "--stdin")))
			for _, list := range [][]string{append(slices.Clone(ids), foreign), ids[:len(ids)-1]} {
				pack := f.git(t, []byte(strings.Join(list, "\n")+"\n"), "pack-objects", "--stdout")
				raw := append([]byte(span.preamble()+span.advertisement()), pack...)
				p := incoming(t, c, span, raw, firstOp)
				// The missing object exists in local storage, which must be
				// unavailable during import even when supplied for comparison.
				v, err := c.Verify(ctx, p, nil, repo)
				reject(t, err)
				if v != nil {
					t.Fatal("failed import yielded evidence")
				}
				clean(t, c)
			}
			badSum := bytes.Clone(d1.raw)
			badSum[len(badSum)-1] ^= 1
			for _, raw := range [][]byte{badSum, d1.raw[:len(d1.raw)-1], append(bytes.Clone(d1.raw), 0)} {
				p := incoming(t, c, span, raw, firstOp)
				_, err = c.Verify(ctx, p, nil, nil)
				reject(t, err)
				clean(t, c)
			}
			one, err := c.Verify(ctx, d1, nil, repo)
			check(t, err)
			tip := f.advance(t)
			d2 := Range{Base: span.Tip, Tip: tip}
			// Even a reachable object is forbidden when already in the
			// base. A full pack under an incremental header must fail.
			pack := f.git(t, []byte(strings.Join(f.expected(t, tip), "\n")+"\n"), "pack-objects", "--stdout")
			raw := append([]byte(d2.preamble()+"-"+span.Tip.String()+" base\n"+d2.advertisement()), pack...)
			_, err = c.Verify(ctx, incoming(t, c, d2, raw, secondOp), one, nil)
			reject(t, err)
			clean(t, c)
		})
	}
}

func TestInvalidIntermediateTransition(t *testing.T) {
	c, f := codec(t), setup(t, gitraw.SHA1)
	ctx := t.Context()
	marker := filepath.Join(t.TempDir(), "hook-ran")
	hook := filepath.Join(f.root, ".engram/hooks/prepare-changeset/10-local.sh")
	check(t, os.MkdirAll(filepath.Dir(hook), 0700))
	check(t, os.WriteFile(hook, []byte("#!/bin/sh\ntouch '"+strings.ReplaceAll(marker, "'", "'\\''")+"'\nexit 1\n"), 0700))
	name := ".engram/schemas/note@v1.md"
	original, err := os.ReadFile(filepath.Join(f.root, name))
	check(t, err)
	f.write(t, name, bytes.Replace(original, []byte("maxLength: 200"), []byte("maxLength: 201"), 1))
	f.commit(t, "change published revision in place")
	check(t, os.Remove(hook))
	f.write(t, name, original)
	tip := f.commit(t, "restore original valid snapshot")
	store, err := managedread.Open(ctx, f.root)
	check(t, err)
	result, err := store.AuditAccepted(ctx)
	check(t, err)
	if result.Snapshots[tip.String()].Validation.HasErrors() || len(result.Audits) != 3 ||
		!slices.ContainsFunc(result.Audits[1].Validation.Findings, func(x checker.Finding) bool { return x.Code == "E504" }) {
		t.Fatal("fixture must have a valid tip and an invalid intermediate transition")
	}
	_, err = c.Export(ctx, f.root, gitraw.OID{}, tip)
	reject(t, err)
	p := f.native(t, c, gitraw.OID{}, firstOp)
	_, err = c.Verify(ctx, p, nil, nil)
	if err != ErrHistory {
		t.Fatalf("expected audit failure, got %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("historical hook executed")
	}
	clean(t, c)
}

func TestRawProjectionAndIndependentRoot(t *testing.T) {
	c, f := codec(t), setup(t, gitraw.SHA1)
	ctx := t.Context()
	base := f.head(t)
	one, err := c.Verify(ctx, f.native(t, c, gitraw.OID{}, firstOp), nil, nil)
	check(t, err)
	// All objects are available, but this commit has no parent.
	root := f.oid(t, string(f.git(t, nil, "commit-tree", "HEAD^{tree}", "-m", "separate root")))
	span := Range{Base: base, Tip: root}
	pack := f.git(t, []byte(root.String()+"\n"), "pack-objects", "--stdout")
	raw := append([]byte(span.preamble()+"-"+base.String()+" base\n"+span.advertisement()), pack...)
	_, err = c.Verify(ctx, incoming(t, c, span, raw, secondOp), one, nil)
	if err != ErrHistory {
		t.Fatalf("expected strict ancestry rejection, got %v", err)
	}
	f.write(t, ".hidden", []byte("not part of the logical snapshot"))
	f.commit(t, "hidden raw input")
	p := f.native(t, c, gitraw.OID{}, firstOp)
	_, err = c.Verify(ctx, p, nil, nil)
	if err != ErrHistory {
		t.Fatalf("expected projection rejection, got %v", err)
	}
	clean(t, c)
}
