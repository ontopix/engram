package outergit

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/gitraw"
)

// Fixed Git framing vectors, independent of wire validity or signing keys.
func TestCommitIDVectors(t *testing.T) {
	a := Envelope{Kind: Authorize, Record: []byte("opaque\n"), Signature: make([]byte, 64)}
	for f, want := range map[gitraw.ObjectFormat]string{
		gitraw.SHA1:   "2da073b2b2ef95d75444e810b5e0da2863f81875",
		gitraw.SHA256: "08d12212065f044d84e84a2dbd69d16a1d150d90144695be03ce47f539243009",
	} {
		got, err := CommitID(f, "", a)
		if err != nil || got != want {
			t.Fatalf("noncanonical %s genesis: %v", f, err)
		}
	}
	if _, err := CommitID("unknown", "", a); !errors.Is(err, ErrInvalid) {
		t.Fatal("unsupported format")
	}
	if _, err := CommitID(gitraw.SHA1, strings.Repeat("a", 64), a); !errors.Is(err, ErrInvalid) {
		t.Fatal("mixed formats")
	}
}

func TestRawCommitRejections(t *testing.T) {
	f := gitraw.SHA1
	id := strings.Repeat("a", 40)
	raw := string(commitBytes(id, id))
	for _, invalid := range []string{
		raw + "\n", strings.TrimSuffix(raw, "\n"), strings.ReplaceAll(raw, "\n", "\r\n"),
		strings.Replace(raw, "author ", "encoding UTF-8\nauthor ", 1),
		strings.Replace(raw, "author ", "parent "+id+"\nauthor ", 1),
		strings.Replace(raw, "946684800", "946684801", 1),
		strings.Replace(raw, "transport@example.invalid", "test@example.invalid", 1),
		strings.Replace(raw, "Engram encrypted transport", "unexpected", 1),
		strings.Replace(raw, id, strings.ToUpper(id), 1),
	} {
		// Supply a complete valid tree so rejection cannot be caused by a
		// missing dependency instead of the modified raw bytes.
		s := make(objectSet)
		tip, err := s.build(f, id, signed(Authorize, id, controls("x")))
		if err != nil {
			t.Fatal(err)
		}
		tree := string(s[tip].Data[5:45])
		delete(s, tip)
		invalid = strings.Replace(invalid, "tree "+id, "tree "+tree, 1)
		bad, err := s.put(f, gitraw.TypeCommit, []byte(invalid))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.walk(t.Context(), f, bad.String(), id); !errors.Is(err, ErrInvalid) {
			t.Fatal("noncanonical commit accepted")
		}
	}
}

func TestRawTreeRejections(t *testing.T) {
	f := gitraw.SHA256
	for _, name := range []string{"extra", "duplicate", "reversed", "symlink", "executable", "gitlink", "wrong-type", "truncated", "padded-mode", "part-gap", "nested-tree", "missing", "unreachable"} {
		t.Run(name, func(t *testing.T) {
			s := make(objectSet)
			put := func(kind gitraw.ObjectType, b []byte) gitraw.OID {
				o, err := s.put(f, kind, b)
				if err != nil {
					t.Fatal(err)
				}
				return o
			}
			record := put(gitraw.TypeBlob, []byte("record"))
			sig := put(gitraw.TypeBlob, make([]byte, 64))
			entry := func(mode, path string, id gitraw.OID) string { return mode + " " + path + "\x00" + string(id.Raw()) }
			a, b := entry("100644", "record", record), entry("100644", "signature", sig)
			root := a + b
			switch name {
			case "extra":
				root += entry("100644", "z", record)
			case "duplicate":
				root = a + a + b
			case "reversed":
				root = b + a
			case "symlink":
				root = entry("120000", "record", record) + b
			case "executable":
				root = entry("100755", "record", record) + b
			case "gitlink":
				root = entry("160000", "record", record) + b
			case "wrong-type":
				s[sig.String()] = gitraw.Object{Type: gitraw.TypeTree}
			case "truncated":
				root = root[:len(root)-1]
			case "padded-mode":
				root = "0" + root
			case "part-gap", "nested-tree":
				p := entry("100644", "00000001", record)
				if name == "nested-tree" {
					p = entry("40000", "00000000", record)
				}
				root = entry("40000", "parts", put(gitraw.TypeTree, []byte(p))) + root
			case "missing":
				delete(s, sig.String())
			case "unreachable":
				put(gitraw.TypeBlob, []byte("hidden"))
			}
			tree := put(gitraw.TypeTree, []byte(root))
			commit := put(gitraw.TypeCommit, commitBytes(tree.String(), ""))
			if _, err := s.walk(t.Context(), f, commit.String(), ""); !errors.Is(err, ErrInvalid) {
				t.Fatal("invalid tree/closure accepted")
			}
		})
	}
}

func TestEnvelopeBoundsAndFileSets(t *testing.T) {
	full := make([]byte, partSize)
	one := []byte{1}
	for _, e := range []Envelope{
		{Kind: Authorize, Record: one, Signature: make([]byte, 63)},
		{Kind: Authorize, Record: make([]byte, maxRecord+1), Signature: make([]byte, 64)},
		{Kind: Authorize, Signature: make([]byte, 64)},
		{Authorize, one, make([]byte, 64), controls("unexpected")},
		{Policy, one, make([]byte, 64), map[string][]byte{"access.age": one, "extra": one}},
		{Policy, one, make([]byte, 64), map[string][]byte{"keys.age": full[:maxControl+1], "access.age": one}},
		{Data, one, make([]byte, 64), nil},
		{Data, one, make([]byte, 64), map[string][]byte{part(0): nil}},
		{Data, one, make([]byte, 64), map[string][]byte{part(0): one, part(1): one}},
		{Data, one, make([]byte, 64), map[string][]byte{part(0): full, part(2): one}},
		{Data, one, make([]byte, 64), map[string][]byte{"parts/0": one}},
		{"unknown", one, make([]byte, 64), nil},
	} {
		if _, err := e.size(); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid layout admitted")
		}
	}
	d := Envelope{Data, one, make([]byte, 64), map[string][]byte{part(0): full, part(1): one}}
	if _, err := d.size(); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < maxParts; i++ {
		d.Payloads[part(i)] = full
	}
	if _, err := d.size(); !errors.Is(err, ErrLimit) {
		t.Fatal("local cap ignored")
	}
	d.Payloads[part(maxParts)] = one
	if _, err := d.size(); !errors.Is(err, ErrInvalid) {
		t.Fatal("protocol cap ignored")
	}
	if err := checkLine(make([]Entry, maxCommits+1)); !errors.Is(err, ErrLimit) {
		t.Fatal("history limit ignored")
	}
}

func TestBatchFraming(t *testing.T) {
	const id = "ce013625030ba8dba906f756967f9e9ca394464a"
	valid := id + " blob 6\nhello\n\n"
	read := func(s string) error {
		_, err := readObjects(t.Context(), gitraw.SHA1, strings.NewReader(s))
		return err
	}
	if err := read(valid); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{valid + valid, valid + "x", valid[:len(valid)-1], valid[:len(valid)-3], strings.Replace(valid, "hello", "HELLO", 1),
		strings.Replace(valid, "6\n", "06\n", 1), id + " tag 1\nx\n", id + " blob -1\n", id + " blob 18446744073709551616\n", strings.Repeat("x", 130)} {
		if err := read(bad); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid object frame accepted")
		}
	}
	for _, header := range []string{"tree 2049", "commit 513", "blob 33554433", "blob 9223372036854775807"} {
		if err := read(id + " " + header + "\n"); !errors.Is(err, ErrLimit) {
			t.Fatal("object limit ignored")
		}
	}
	var stream bytes.Buffer
	s := make(objectSet)
	for i := 0; i <= maxObjects; i++ {
		data := []byte(fmt.Sprint(i))
		oid, err := s.put(gitraw.SHA1, gitraw.TypeBlob, data)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&stream, "%s blob %d\n%s\n", oid.String(), len(data), data)
	}
	if err := read(stream.String()); !errors.Is(err, ErrLimit) {
		t.Fatal("object count limit ignored")
	}
}
