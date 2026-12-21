package bundle

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/gitraw"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func reject(t *testing.T, err error) {
	t.Helper()
	var kind Error
	if !errors.As(err, &kind) || err.Error() != kind.Error() {
		t.Fatalf("want redacted typed error, got %v", err)
	}
}

func codec(t *testing.T) Codec {
	scratch := t.TempDir()
	check(t, os.Chmod(scratch, 0700))
	return Codec{Scratch: scratch, Limits: SyntheticLimits()}
}

func clean(t *testing.T, c Codec) {
	t.Helper()
	files, err := os.ReadDir(c.Scratch)
	check(t, err)
	if len(files) != 0 {
		t.Fatal("abandoned quarantine")
	}
}

type fixture struct {
	root   string
	format gitraw.ObjectFormat
}

func (f fixture) git(t *testing.T, in []byte, args ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)...)
	cmd.Dir = f.root
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + f.root,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_ALLOW_PROTOCOL=",
		"GIT_AUTHOR_NAME=Synthetic", "GIT_AUTHOR_EMAIL=author@example.invalid",
		"GIT_COMMITTER_NAME=Synthetic", "GIT_COMMITTER_EMAIL=committer@example.invalid",
		"GIT_COMMITTER_DATE=2026-01-01T00:00:00Z", "GIT_AUTHOR_DATE=2026-01-01T00:00:00Z"}
	cmd.Stdin = bytes.NewReader(in)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return out
}

func (f fixture) oid(t *testing.T, s string) gitraw.OID {
	t.Helper()
	id, err := gitraw.ParseOID(f.format, strings.TrimSpace(s))
	check(t, err)
	return id
}

func (f fixture) write(t *testing.T, path string, data []byte) {
	t.Helper()
	check(t, os.WriteFile(filepath.Join(f.root, path), data, 0600))
}

func (f fixture) head(t *testing.T) gitraw.OID {
	return f.oid(t, string(f.git(t, nil, "rev-parse", "HEAD")))
}

func (f fixture) commit(t *testing.T, msg string) gitraw.OID {
	t.Helper()
	f.git(t, nil, "add", "--all")
	f.git(t, nil, "commit", "--no-gpg-sign", "-m", msg)
	return f.head(t)
}

func setup(t *testing.T, format gitraw.ObjectFormat) fixture {
	t.Helper()
	f := fixture{root: t.TempDir(), format: format}
	f.git(t, nil, "init", "--template=", "--object-format="+string(format), "--initial-branch=accepted")
	check(t, os.CopyFS(f.root, os.DirFS("../../../examples/minimal")))
	f.write(t, "image.bin", bytes.Repeat([]byte{0, 1, 2, 3, 0xff}, 32768))
	f.write(t, "removed.bin", []byte("historical attachment"))
	f.commit(t, "synthetic base")
	return f
}

func (f fixture) advance(t *testing.T) gitraw.OID {
	data := bytes.Repeat([]byte{0, 1, 2, 3, 0xff}, 32768)
	copy(data[12345:], "changed")
	f.write(t, "image.bin", data)
	check(t, os.Remove(filepath.Join(f.root, "removed.bin")))
	return f.commit(t, "synthetic change")
}

func (f fixture) expected(t *testing.T, tip gitraw.OID) []string {
	return strings.Fields(string(f.git(t, nil, "rev-list", "--objects", "--no-object-names", tip.String())))
}

func (f fixture) compare(t *testing.T, v *Verified) {
	t.Helper()
	ids := f.expected(t, v.Range().Tip)
	if len(ids) != len(v.objects) {
		t.Fatalf("got %d objects, want %d", len(v.objects), len(ids))
	}
	for _, s := range ids {
		id := f.oid(t, s)
		obj, err := v.ReadObject(t.Context(), id)
		check(t, err)
		if obj.OID != id || !bytes.Equal(obj.Data, f.git(t, nil, "cat-file", string(obj.Type), s)) {
			t.Fatal("object mismatch")
		}
	}
}

// A recording provider stub. Plaintext never enters the synthetic parts.
// This is neither an age implementation nor a cryptographic test.
type recording struct {
	plain []byte
	pad   int
}

func (r *recording) encrypt(_ context.Context, in io.Reader, out io.Writer) error {
	plain, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	r.plain = plain
	_, err = out.Write(bytes.Repeat([]byte{0xa5}, len(plain)+1+r.pad))
	return err
}

func (r *recording) decrypt(_ context.Context, in io.Reader, out io.Writer) error {
	n, err := io.Copy(io.Discard, in)
	if err != nil || n != int64(len(r.plain)+1+r.pad) {
		return errors.New("synthetic authentication failure")
	}
	_, err = out.Write(r.plain)
	return err
}

var sourceBinding = Binding{strings.Repeat("a", 32), strings.Repeat("b", 64), strings.Repeat("c", 64)}
var newBinding = Binding{strings.Repeat("d", 32), strings.Repeat("e", 64), strings.Repeat("f", 64)}

func checkOperation(t *testing.T, sent *Sealed, r *recording, opened *Opened, received *Verified) {
	t.Helper()
	id := sent.OperationID()
	if !lowerHex(id, 32) || !bytes.Contains(r.plain, []byte("\noperation "+id+"\n")) || received.OperationID() != id {
		t.Fatal("sender, encrypted header and verified receipt disagree")
	}
	if _, exposed := any(opened).(interface{ OperationID() string }); exposed {
		t.Fatal("operation evidence exposed before verification")
	}
	for _, value := range []any{sent, opened, received} {
		if strings.Contains(fmt.Sprintf("%v %+v %#v", value, value, value), id) {
			t.Fatal("private operation ID in formatted diagnostics")
		}
	}
}

func roundTrip(t *testing.T, c Codec, export *Verified, previous *Verified) *Verified {
	t.Helper()
	r := new(recording)
	sent, err := c.Seal(t.Context(), export, sourceBinding, r.encrypt)
	check(t, err)
	again, err := c.Seal(t.Context(), export, sourceBinding, new(recording).encrypt)
	check(t, err)
	if export.OperationID() != "" || again.OperationID() == sent.OperationID() {
		t.Fatal("operation ID must be fresh for each seal of the same export")
	}
	p, err := c.Open(t.Context(), sourceBinding, sent.Parts, r.decrypt)
	check(t, err)
	clean(t, c)
	v, err := c.Verify(t.Context(), p, previous, nil)
	check(t, err)
	checkOperation(t, sent, r, p, v)
	clean(t, c)
	if v.Range() != export.Range() || !bytes.Equal(v.raw, export.raw) {
		t.Fatal("range changed during round trip")
	}
	return v
}

func TestFullAndIncremental(t *testing.T) {
	for _, format := range []gitraw.ObjectFormat{gitraw.SHA1, gitraw.SHA256} {
		t.Run(string(format), func(t *testing.T) {
			c, f := codec(t), setup(t, format)
			ctx := t.Context()
			base := f.head(t)
			full, err := c.Export(ctx, f.root, gitraw.OID{}, base)
			check(t, err)
			one := roundTrip(t, c, full, nil)
			f.compare(t, one)
			tip := f.advance(t)
			// A stale, unreachable object and a different branch with a
			// private commit are present in the same object database.
			stale := f.oid(t, string(f.git(t, []byte("stale"), "hash-object", "-w", "--stdin")))
			side := f.oid(t, string(f.git(t, nil, "commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", "other branch")))
			f.git(t, nil, "update-ref", "refs/heads/side", side.String())
			check(t, os.MkdirAll(filepath.Join(f.root, ".git/info"), 0700))
			f.write(t, ".git/info/exclude", []byte("ignored.bin\n"))
			f.write(t, "ignored.bin", []byte("private ignored"))
			f.write(t, "staged.bin", []byte("private index"))
			f.git(t, nil, "add", "staged.bin")
			f.write(t, "image.bin", []byte("private working draft"))
			index, err := os.ReadFile(filepath.Join(f.root, ".git/index"))
			check(t, err)
			refs := f.git(t, nil, "show-ref")
			t.Setenv("GIT_ALTERNATE_OBJECT_DIRECTORIES", t.TempDir())
			t.Setenv("GIT_TRACE", filepath.Join(f.root, "trace"))
			t.Setenv("GIT_DIR", t.TempDir())
			inc, err := c.Export(ctx, f.root, base, tip)
			check(t, err)
			two := roundTrip(t, c, inc, one)
			f.compare(t, two)
			for _, id := range []gitraw.OID{side, stale} {
				if _, err := two.ReadObject(ctx, id); err == nil {
					t.Fatal("unrelated object escaped")
				}
			}
			for _, v := range []*Verified{full, inc} {
				path := filepath.Join(t.TempDir(), "range.bundle")
				check(t, os.WriteFile(path, v.raw, 0600))
				f.git(t, nil, "bundle", "verify", path)
				if got := string(f.git(t, nil, "bundle", "list-heads", path)); got != v.span.Tip.String()+" "+syntheticRef+"\n" {
					t.Fatal("unexpected advertisement")
				}
			}
			for _, q := range [][2]gitraw.OID{{tip, tip}, {side, tip}, {base, side}, {gitraw.OID{}, base}} {
				out, err := c.Export(ctx, f.root, q[0], q[1])
				reject(t, err)
				if out != nil {
					t.Fatal("partial export")
				}
			}
			after, err := os.ReadFile(filepath.Join(f.root, ".git/index"))
			check(t, err)
			draft, err := os.ReadFile(filepath.Join(f.root, "image.bin"))
			check(t, err)
			if !bytes.Equal(index, after) || !bytes.Equal(refs, f.git(t, nil, "show-ref")) || string(draft) != "private working draft" {
				t.Fatal("checkout changed")
			}
			if _, err := os.Stat(filepath.Join(f.root, "trace")); !os.IsNotExist(err) {
				t.Fatal("inherited Git tracing")
			}
			clean(t, c)
		})
	}
}
