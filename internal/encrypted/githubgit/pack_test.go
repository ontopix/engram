//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package githubgit

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1" // Test pack trailer only.
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/outergit"
)

func TestScopedPackInPrivateWorkspace(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "alias")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if _, err := outergit.WithScratch(t.Context(), link); !errors.Is(err, outergit.ErrScratch) {
		t.Fatal("accepted a symlink", err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	ctx, err := outergit.WithScratch(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	pack := packEntry(t, []byte{0x31}, []byte("x"))
	bad := bytes.Clone(pack)
	bad[len(bad)-1] ^= 1
	for _, download := range []bool{false, true} {
		if b, err := unpack(ctx, pack, download); err != nil || len(b.objects) != 1 {
			t.Fatal("valid pack", err)
		}
		if b, err := unpack(ctx, bad, download); err == nil || b != nil {
			t.Fatal("accepted damaged pack")
		}
		if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
			t.Fatal("leaked private pack directory", err)
		}
	}
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	for _, download := range []bool{false, true} {
		if b, err := unpack(ctx, pack, download); !errors.Is(err, outergit.ErrScratch) || b != nil {
			t.Fatal("used the system temporary directory or unsafe permissions", err)
		}
	}
}

func packEntry(t *testing.T, header, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("PACK")
	buf.Write([]byte{0, 0, 0, 2, 0, 0, 0, 1})
	buf.Write(header)
	z := zlib.NewWriter(&buf)
	if _, err := z.Write(data); err != nil {
		t.Fatal(err)
	}
	if z.Close() != nil {
		t.Fatal("zlib")
	}
	sum := sha1.Sum(buf.Bytes())
	return append(buf.Bytes(), sum[:]...)
}

func TestPackBudgets(t *testing.T) {
	ctx := t.Context()
	valid := packEntry(t, []byte{0x31}, []byte("x"))
	if n, err := preflight(ctx, valid, false); err != nil || n != 1 {
		t.Fatal("positive control", err)
	}
	badCount := bytes.Clone(valid)
	binary.BigEndian.PutUint32(badCount[8:12], maxObjects+1)
	badChecksum := bytes.Clone(valid)
	badChecksum[len(badChecksum)-1] ^= 1
	ref := append([]byte{0x76}, bytes.Repeat([]byte{1}, 20)...)
	tooLarge := binary.AppendUvarint([]byte{1}, maxBlob+1)
	ref[0] = 0x70 | byte(len(tooLarge))
	thin := packEntry(t, append([]byte{0x74}, ref[1:]...), []byte{1, 1, 1, 'x'})
	if _, err := preflight(ctx, thin, false); err == nil {
		t.Fatal("outgoing delta admitted")
	}
	for name, pack := range map[string][]byte{
		"truncated":       valid[:len(valid)-1],
		"trailing":        append(bytes.Clone(valid), 0),
		"bad count":       badCount,
		"overrun":         packEntry(t, []byte{0x31}, bytes.Repeat([]byte{'x'}, 65536)),
		"missing byte":    packEntry(t, []byte{0x32}, []byte("x")),
		"tag":             packEntry(t, []byte{0x41}, []byte("x")),
		"size overflow":   packEntry(t, bytes.Repeat([]byte{0xff}, 6), nil),
		"bad offset":      packEntry(t, []byte{0x61, 0}, []byte("x")),
		"delta expansion": packEntry(t, ref, tooLarge),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := preflight(ctx, pack, true); err == nil {
				t.Fatal("malformed pack accepted")
			}
		})
	}
	if _, err := decode(ctx, thin, strings.Repeat("1", 40)); !errors.Is(err, outergit.ErrUnavailable) {
		t.Fatal("missing external base was not rejected by Git", err)
	}
	if _, err := preflight(ctx, packEntry(t, ref, tooLarge), true); !errors.Is(err, outergit.ErrLimit) {
		t.Fatal("expanded delta not bounded before Git")
	}
	if _, err := preflight(ctx, badCount, true); !errors.Is(err, outergit.ErrLimit) {
		t.Fatal("object count not bounded before Git")
	}
	if _, err := unpack(ctx, badChecksum, false); err == nil {
		t.Fatal("index-pack did not check trailer")
	}
}

func TestExactClosureBothDirections(t *testing.T) {
	ctx := t.Context()
	src, dst := fixture(t), fixture(t)
	a := create(t, client(src.transport(true)))
	ids := src.git(t, nil, "rev-list", "--objects", "--no-object-names", a.Tip)
	unrelated := src.git(t, []byte("opaque extra object"), "hash-object", "-w", "--stdin")
	encode := func(ids []byte) []byte {
		return src.git(t, ids, "pack-objects", "--stdout", "--window=0", "--no-reuse-delta")
	}
	tr := dst.transport(true)
	for name, raw := range map[string][]byte{
		"extra":   encode(append(bytes.Clone(ids), unrelated...)),
		"missing": encode([]byte(a.Tip + "\n")),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decode(ctx, raw, a.Tip); err == nil {
				t.Fatal("downloaded non-closure")
			}
			if result, err := tr.CompareAndSwap(ctx, a.Update, bytes.NewReader(raw)); err == nil || !result.Closed || result.CASAttempted {
				t.Fatal("dispatched non-closure")
			}
		})
	}
	if out := dst.git(t, nil, "cat-file", "--batch-all-objects", "--batch-check"); len(out) != 0 {
		t.Fatal("rejected objects reached service")
	}
	raw := encode(ids)
	if _, err := decode(ctx, raw, a.Tip); err != nil {
		t.Fatal("download positive control", err)
	}
	if result, err := tr.CompareAndSwap(ctx, a.Update, bytes.NewReader(raw)); err != nil || !result.Closed || !result.CASAttempted {
		t.Fatal("upload positive control", err)
	}
}

type capture struct {
	outergit.Transport
	pack []byte
}

func (c *capture) CompareAndSwap(_ context.Context, _ outergit.Update, r io.Reader) (outergit.LocalResult, error) {
	c.pack, _ = io.ReadAll(r)
	return outergit.LocalResult{Closed: true}, outergit.ErrUncertain
}

func TestPairAndParentCannotBeSubstituted(t *testing.T) {
	ctx := t.Context()
	r := fixture(t)
	tr := r.transport(true)
	a := create(t, client(tr))
	record := &capture{Transport: tr}
	g, err := client(record).Advance(ctx, a.Tip, allow, envelope(outergit.Policy, "P1"), envelope(outergit.Data, "D1"))
	if !errors.Is(err, outergit.ErrUncertain) || len(record.pack) == 0 {
		t.Fatal("capture")
	}
	for _, change := range []func(*outergit.Update){
		func(u *outergit.Update) { u.Expected = u.Intermediate },
		func(u *outergit.Update) { u.Intermediate = "" },
		func(u *outergit.Update) { u.Intermediate = u.Tip },
		func(u *outergit.Update) { u.Kind = outergit.Data },
		func(u *outergit.Update) { u.Tip = u.Intermediate },
	} {
		bad := g.Update
		change(&bad)
		res, err := tr.CompareAndSwap(ctx, bad, bytes.NewReader(record.pack))
		if err == nil || !res.Closed || res.CASAttempted {
			t.Fatal("substituted update sent")
		}
	}
	if tip, err := client(tr).Observe(ctx, a.Tip); err != nil || tip != a.Tip {
		t.Fatal("unexpected ref change")
	}
	if res, err := tr.CompareAndSwap(ctx, g.Update, bytes.NewReader(record.pack)); err != nil || !res.CASAttempted {
		t.Fatal("unmodified pair refused", err)
	}
	if res, err := tr.CompareAndSwap(ctx, g.Update, bytes.NewReader(record.pack)); !errors.Is(err, outergit.ErrChanged) || res.CASAttempted {
		t.Fatal("stale parent retried")
	}
}

// Exercise the Transport contract directly. The client in this checkout
// publishes authorization first, but the same canonical data layout can
// also be rooted at absence and then advance by a single direct child.
func TestDataRootAndChild(t *testing.T) {
	ctx := t.Context()
	src, dst := fixture(t), fixture(t)
	writer := client(src.transport(true))
	g := pair(t, writer, create(t, writer))
	d, err := writer.Advance(ctx, g.Tip, allow, envelope(outergit.Data, "D2"))
	if err != nil {
		t.Fatal(err)
	}
	tr := dst.transport(true)
	parent := ""
	for _, original := range []outergit.Evidence{g, d} {
		raw := src.git(t, nil, "cat-file", "commit", original.Tip)
		oldParent, label := original.Expected, "D2"
		var replacement string
		if parent == "" {
			oldParent, label = original.Intermediate, "D1"
		} else {
			replacement = "parent " + parent + "\n"
		}
		raw = bytes.Replace(raw, []byte("parent "+oldParent+"\n"), []byte(replacement), 1)
		tip := strings.TrimSpace(string(src.git(t, raw, "hash-object", "-t", "commit", "-w", "--stdin")))
		want, err := outergit.CommitID(writer.Format, parent, envelope(outergit.Data, label))
		if err != nil || want != tip {
			t.Fatal("data fixture identity", err)
		}
		u := outergit.Update{Binding: binding(), Kind: outergit.Data, Expected: parent, Tip: tip}
		encode := func(args ...string) []byte {
			ids := src.git(t, nil, append([]string{"rev-list", "--objects", "--no-object-names", tip}, args...)...)
			return src.git(t, ids, "pack-objects", "--stdout", "--window=0", "--no-reuse-delta")
		}
		pack := encode()
		if parent != "" {
			if result, err := tr.CompareAndSwap(ctx, u, bytes.NewReader(pack)); err == nil || result.CASAttempted {
				t.Fatal("resent old objects")
			}
			pack = encode("^" + parent)
		}
		bad := u
		bad.Kind = outergit.Authorize
		if result, err := tr.CompareAndSwap(ctx, bad, bytes.NewReader(pack)); err == nil || result.CASAttempted {
			t.Fatal("accepted mismatched kind")
		}
		result, err := tr.CompareAndSwap(ctx, u, bytes.NewReader(pack))
		if err != nil || !result.Closed || !result.CASAttempted {
			t.Fatal("data CAS", err)
		}
		reader := dst.transport(false)
		ad, err := reader.Advertise(ctx, u.Binding)
		if err != nil || ad.Refs != tip+"\t"+u.Ref+"\n" || ad.VerifiedEmpty {
			t.Fatal("data advertisement", err)
		}
		stream, err := reader.Objects(ctx, u.Binding, tip)
		if err != nil {
			t.Fatal("data read", err)
		}
		got, err := io.ReadAll(stream)
		if stream.Close() != nil || err != nil || !bytes.Equal(got, dst.git(t, nil, "cat-file", "--batch-all-objects", "--batch")) {
			t.Fatal("data closure differs from bare inventory")
		}
		parent = tip
	}
}
