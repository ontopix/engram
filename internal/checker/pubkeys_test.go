package checker

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/changeset"
	"github.com/ontopix/engram/internal/pubkeys"
)

func pubkeyFixture(t *testing.T, name string) pubkeys.Key {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "snapshot", "testdata", name+".pub"))
	if err != nil {
		t.Fatal(err)
	}
	k, err := pubkeys.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func assertPubkeyFindings(t *testing.T, result Result, want ...string) {
	t.Helper()
	slices.Sort(want)
	if result.Status != StatusComplete || len(result.Findings) != len(want) {
		t.Fatalf("got %v with %d findings, want complete with %d", result.Status, len(result.Findings), len(want))
	}
	for i, finding := range result.Findings {
		if finding.Code != "E111" || finding.Path != want[i] {
			t.Fatalf("finding %d = %v, want E111 at %q", i, finding, want[i])
		}
	}
}

func TestPubkeyChangesFollowPathsAndBytes(t *testing.T) {
	root := versionStore(t)
	alice, bob := string(pubkeyFixture(t, "alice").Bytes()), string(pubkeyFixture(t, "bob").Bytes())
	const first = ".engram/pubkeys/first.pub"
	const alias = "topics/.engram/pubkeys/other_name.pub"
	const next = "topics/.engram/pubkeys/another.pub"
	versionWrite(t, root, first, alice)
	versionWrite(t, root, alias, alice)
	base := versionCheck(t, root)
	if len(base.Validation.Findings) != 0 {
		t.Fatal(base.Validation)
	}
	versionWrite(t, root, first, bob)
	if err := os.Rename(filepath.Join(root, filepath.FromSlash(alias)), filepath.Join(root, filepath.FromSlash(next))); err != nil {
		t.Fatal(err)
	}
	candidate := versionCheck(t, root)
	result, changes := CheckTransition(base, candidate, false)
	want := []changeset.Change{
		{Operation: changeset.Modified, Path: first},
		{Operation: changeset.Added, Path: next},
		{Operation: changeset.Deleted, Path: alias},
	}
	if result.Status != StatusComplete || len(result.Findings) != 0 || !reflect.DeepEqual(changes, want) {
		t.Fatalf("transition = %#v, changes = %v", result, changes)
	}
}

func TestPubkeyLayoutBlocksBothSidesOfTransition(t *testing.T) {
	root := versionStore(t)
	valid := versionCheck(t, root)
	const dir = "topics/.engram/pubkeys"
	versionWrite(t, root, dir+"/nested/key.pub", "unobserved\n")
	invalid := versionCheck(t, root)
	for _, pair := range [][2]*Snapshot{{valid, invalid}, {invalid, valid}} {
		result, changes := CheckTransition(pair[0], pair[1], false)
		if result.Status != StatusIndeterminate || changes != nil || !versionFinding(result, "E111", dir) {
			t.Fatalf("result = %#v, changes = %v", result, changes)
		}
	}
}

func TestPubkeyMalformedBytesAreContentFindings(t *testing.T) {
	root := versionStore(t)
	base := versionCheck(t, root)
	line := string(pubkeyFixture(t, "alice").Bytes())
	var want []string
	for name, data := range map[string]string{
		"missing-lf":   strings.TrimSuffix(line, "\n"),
		"crlf":         strings.TrimSuffix(line, "\n") + "\r\n",
		"bom":          "\ufeff" + line,
		"invalid-utf8": "\xff" + line[1:],
		"space":        strings.Replace(line, " ", "  ", 1),
		"role":         strings.TrimSuffix(line, "\n") + " writer\n",
		"zero":         line[:len(line)-65] + strings.Repeat("0", 64) + "\n",
		"recipient":    strings.Replace(line, "age1pq1", "age1xx1", 1),
	} {
		path := "topics/.engram/pubkeys/" + name + ".pub"
		versionWrite(t, root, path, data)
		want = append(want, path)
	}
	s := versionCheck(t, root)
	assertPubkeyFindings(t, s.Validation, want...)
	result, changes := CheckTransition(base, s, false)
	assertPubkeyFindings(t, result, want...)
	if !changeset.PreflightOK(s.Tree) || len(changes) != len(want) {
		t.Fatal("content errors must leave the changeset available")
	}
	if got := s.Tree.Files["topics/.engram/pubkeys/missing-lf.pub"].Data; string(got) != strings.TrimSuffix(line, "\n") {
		t.Fatal("checker changed the original declaration bytes")
	}
}

func TestPubkeyReuseAcrossBranchesIncludesAllAliases(t *testing.T) {
	root := versionStore(t)
	alice, bob := pubkeyFixture(t, "alice"), pubkeyFixture(t, "bob")
	const first = "topics/.engram/pubkeys/a.pub"
	const alias = "other/.engram/pubkeys/alias.pub"
	const second = "other/.engram/pubkeys/b.pub"
	const mixed = "third/.engram/pubkeys/mixed.pub"
	versionWrite(t, root, "other/README.md", "---\ndescription: Other.\ncatalog: none\n---\n# Other\n")
	versionWrite(t, root, "third/README.md", "---\ndescription: Third.\ncatalog: none\n---\n# Third\n")
	versionWrite(t, root, first, string(alice.Bytes()))
	versionWrite(t, root, alias, string(alice.Bytes()))
	versionWrite(t, root, second, string(bob.Bytes()))
	// A snapshot can have only nested keys. Publication has its own rules.
	assertPubkeyFindings(t, versionCheck(t, root).Validation)
	alice.Signing = bob.Signing
	versionWrite(t, root, mixed, strings.TrimSuffix(string(alice.Bytes()), "\n"))
	assertPubkeyFindings(t, versionCheck(t, root).Validation, mixed)
	versionWrite(t, root, mixed, string(alice.Bytes()))
	assertPubkeyFindings(t, versionCheck(t, root).Validation, first, alias, second, mixed)
}

func TestPubkeyLimitAndReuseAreIndependent(t *testing.T) {
	root := versionStore(t)
	versionWrite(t, root, "other/README.md", "---\ndescription: Other.\ncatalog: none\n---\n# Other\n")
	versionWrite(t, root, "other/deep/README.md", "---\ndescription: Deep.\ncatalog: none\n---\n# Deep\n")
	key := pubkeyFixture(t, "alice")
	var want []string
	// Each pair has a distinct signing component, but all share a recipient.
	// They must count towards the union even while each file reports reuse.
	add := func(prefix string, n int) {
		name := fmt.Sprintf("%s.engram/pubkeys/k%d.pub", prefix, n)
		binary.BigEndian.PutUint32(key.Signing, uint32(n))
		versionWrite(t, root, name, string(key.Bytes()))
		want = append(want, name)
	}
	for i := 1; i <= 256; i++ {
		add("", i)
	}
	add("topics/", 257)
	add("other/", 258)
	add("other/deep/", 259)
	want = append(want, "topics/.engram/pubkeys", "other/.engram/pubkeys")
	assertPubkeyFindings(t, versionCheck(t, root).Validation, want...)
}
