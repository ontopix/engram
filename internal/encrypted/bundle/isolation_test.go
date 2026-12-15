package bundle

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/gitraw"
)

func TestThinCannotBorrowLocalObject(t *testing.T) {
	for _, format := range []gitraw.ObjectFormat{gitraw.SHA1, gitraw.SHA256} {
		t.Run(string(format), func(t *testing.T) {
			c, f := codec(t), setup(t, format)
			ctx := t.Context()
			base := f.head(t)
			one, err := c.Verify(ctx, f.native(t, c, gitraw.OID{}, firstOp), nil, nil)
			check(t, err)
			// Change only a byte overwritten by the native delta. Point
			// its REF_DELTA at this unrelated, locally available blob.
			data := bytes.Repeat([]byte{0, 1, 2, 3, 0xff}, 32768)
			data[12345] = 0xfe
			blob := f.oid(t, string(f.git(t, data, "hash-object", "-w", "--stdin")))
			old := f.oid(t, string(f.git(t, nil, "rev-parse", "HEAD:image.bin")))
			tip := f.advance(t)
			d2 := f.native(t, c, base, secondOp)
			original, err := d2.span.pack(d2.raw)
			check(t, err)
			content := bytes.Replace(original[:len(original)-format.RawWidth()], old.Raw(), blob.Raw(), 1)
			h := sha256.New()
			if format == gitraw.SHA1 {
				h = sha1.New()
			}
			h.Write(content)
			pack := h.Sum(content)
			inv, err := inspect(ctx, pack, format, c.Limits)
			check(t, err)
			if !inv.refs[blob] {
				t.Fatal("fixture did not use unrelated base")
			}
			// Positive control in the disposable fixture: ordinary Git
			// can resolve and verify this pack with the local blob.
			f.git(t, pack, "index-pack", "--stdin", "--fix-thin", "--strict")
			span := Range{Base: base, Tip: tip}
			raw := append([]byte(span.preamble()+"-"+base.String()+" base\n"+span.advertisement()), pack...)
			p := incoming(t, c, span, raw, secondOp)
			local, err := gitraw.Discover(ctx, f.root)
			check(t, err)
			t.Setenv("GIT_ALTERNATE_OBJECT_DIRECTORIES", filepath.Join(f.root, ".git", "objects"))
			t.Setenv("GIT_OBJECT_DIRECTORY", filepath.Join(f.root, ".git", "objects"))
			v, err := c.Verify(ctx, p, one, local)
			reject(t, err)
			if v != nil {
				t.Fatal("borrowed an unauthorized delta base")
			}
			clean(t, c)
		})
	}
}

func TestRefuseLocalOverlays(t *testing.T) {
	c, f := codec(t), setup(t, gitraw.SHA1)
	base := f.head(t)
	tip := f.advance(t)
	for _, path := range []string{"shallow", "info/grafts", "objects/info/alternates", "objects/pack/synthetic.promisor", "refs/replace/" + tip.String()} {
		name := filepath.Join(f.root, ".git", path)
		check(t, os.MkdirAll(filepath.Dir(name), 0700))
		check(t, os.WriteFile(name, []byte(base.String()+"\n"), 0600))
		v, err := c.Export(t.Context(), f.root, base, tip)
		reject(t, err)
		if v != nil {
			t.Fatal("unexpected export with overlay")
		}
		check(t, os.Remove(name))
	}
	clean(t, c)
}

// A batch can share the bytes of a Git object within one traversal. It
// still owes the expansion cost of every snapshot that uses those bytes.
func TestIncrementAccountsForUnchangedAttachment(t *testing.T) {
	c, f := codec(t), setup(t, gitraw.SHA1)
	c.Limits.ObjectBytes = 192 << 10
	c.Limits.ExpandedBytes = 256 << 10
	base := f.head(t)
	_, err := c.Export(t.Context(), f.root, gitraw.OID{}, base)
	check(t, err)

	f.write(t, "small.txt", []byte("tiny increment"))
	tip := f.commit(t, "retain the same large attachment")
	if v, err := c.Export(t.Context(), f.root, base, tip); v != nil || err != ErrLimit {
		t.Fatalf("increment exceeded expansion budget: %v", err)
	}
	clean(t, c)
	c.Limits.ExpandedBytes *= 2
	_, err = c.Export(t.Context(), f.root, base, tip)
	check(t, err)
	clean(t, c)
}

func TestBudgetsAndAbandonedQuarantine(t *testing.T) {
	c, f := codec(t), setup(t, gitraw.SHA1)
	ctx := t.Context()
	f.advance(t)
	p := f.native(t, c, gitraw.OID{}, firstOp)
	for name, set := range map[string]func(*Limits){
		"object":  func(l *Limits) { l.ObjectBytes = 1024 },
		"bytes":   func(l *Limits) { l.ExpandedBytes = 32768; l.ObjectBytes = 32768 },
		"count":   func(l *Limits) { l.Objects = 2; l.Commits = 2 },
		"disk":    func(l *Limits) { l.DiskBytes = 1 },
		"reads":   func(l *Limits) { l.Reads = 1 },
		"commits": func(l *Limits) { l.Commits = 1 },
		"time":    func(l *Limits) { l.Timeout = time.Nanosecond },
	} {
		t.Run(name, func(t *testing.T) {
			small := c
			set(&small.Limits)
			v, err := small.Verify(ctx, p, nil, nil)
			if err != ErrLimit || v != nil {
				t.Fatalf("expected limit, got %v", err)
			}
			clean(t, c)
		})
	}
	pack, err := p.span.pack(p.raw)
	check(t, err)
	tooMany := bytes.Clone(pack)
	binary.BigEndian.PutUint32(tooMany[8:12], ^uint32(0))
	if _, err := inspect(ctx, tooMany, f.format, c.Limits); err != ErrLimit {
		t.Fatal("unchecked object count")
	}
	if _, _, err := entryHeader(bytes.NewReader(bytes.Repeat([]byte{0xff}, 20))); err != ErrLimit {
		t.Fatal("unchecked object size")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Verify(canceled, p, nil, nil); err != ErrCanceled {
		t.Fatalf("cancellation lost: %v", err)
	}
	if _, err := c.Export(canceled, f.root, p.span.Base, p.span.Tip); err != ErrCanceled {
		t.Fatalf("cancellation lost: %v", err)
	}
	private := filepath.Join(f.root, "staging")
	check(t, os.Mkdir(private, 0700))
	unsafe := c
	unsafe.Scratch = private
	if _, err := unsafe.Verify(ctx, p, nil, nil); err != ErrCapability {
		t.Fatal("staged in checkout")
	}
	stage, err := c.stage()
	check(t, err)
	check(t, os.Mkdir(stage, 0700))
	check(t, os.WriteFile(filepath.Join(stage, "abandoned"), []byte("synthetic"), 0600))
	if _, err := c.Verify(ctx, p, nil, nil); err != ErrCapability {
		t.Fatal("reused abandoned Git context")
	}
	check(t, c.Reconcile(ctx))
	clean(t, c)
	_, err = c.Verify(ctx, p, nil, nil)
	check(t, err)
	clean(t, c)
}
