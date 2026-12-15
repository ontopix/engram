package pubkeys

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const zone = ".engram/pubkeys/"

func build(t *testing.T, files map[string][]byte) *Tree {
	t.Helper()
	tree, err := Build(files)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func reject(t *testing.T, files map[string][]byte, want error) {
	t.Helper()
	if tree, err := Build(files); err != want || tree != nil {
		t.Fatalf("expected %v and no tree, got %v", want, err)
	}
}

func assertDiagnostics(t *testing.T, files map[string][]byte, want ...Diagnostic) {
	t.Helper()
	tree, got := BuildWithDiagnostics(files)
	if tree != nil || !slices.Equal(got, want) {
		t.Fatalf("diagnostics = %v, want %v and no tree", got, want)
	}
	reject(t, files, want[0].Err)
}

func assertSet(t *testing.T, tree *Tree, dir, scope string, want ...Key) {
	t.Helper()
	if got := tree.Scope(dir); got != scope {
		t.Fatalf("Scope(%q) = %q, want %q", dir, got, scope)
	}
	var ids, got []string
	for _, k := range want {
		ids = append(ids, k.Fingerprint())
	}
	slices.Sort(ids)
	for _, k := range tree.Effective(dir) {
		got = append(got, k.Fingerprint())
	}
	if !slices.Equal(got, ids) {
		t.Fatalf("wrong effective set or order at %q", dir)
	}
}

func TestKeyPaths(t *testing.T) {
	for _, path := range []string{
		zone + "a.pub", zone + "0.pub", "a/b/" + zone + "9-b_c.pub",
		"ámbito/" + zone + strings.Repeat("x", 63) + ".pub",
	} {
		if !IsKeyPath(path) {
			t.Errorf("valid path %q rejected", path)
		}
		build(t, map[string][]byte{path: []byte(nativeLine)})
	}
	for _, path := range []string{
		".engram/pubkeys", zone, zone + ".pub", zone + "a", zone + "README.md",
		zone + "a.pub.bak", zone + "a.pub\n", zone + "a.pub/", zone + "a.PUB", zone + "Á.pub",
		zone + "A.pub", zone + "-bad.pub", zone + "_bad.pub", zone + "a.b.pub", zone + "a b.pub",
		zone + strings.Repeat("a", 64) + ".pub", zone + "sub/a.pub", "a/" + zone + "b/" + zone + "ok.pub",
		zone + "../a.pub", "/" + zone + "a.pub", "a//" + zone + "a.pub", "a/../" + zone + "a.pub",
		"./" + zone + "a.pub", "a\x00/" + zone + "a.pub",
	} {
		if IsKeyPath(path) {
			t.Errorf("malformed path %q accepted", path)
		}
		reject(t, map[string][]byte{path: []byte(nativeLine)}, errPath)
	}
	reject(t, map[string][]byte{zone + "a.pub": []byte(nativeLine), "a/" + zone + "x.pub": nil}, errKey)
}

func TestPlainAndNestedOnly(t *testing.T) {
	files := map[string][]byte{
		"a.pub": nil, "README.md": []byte(nativeLine), ".engram/metadata": nil, "sub/pubkeys/a.pub": nil,
		".engram/pubkeys-old/a.pub": nil, "not.engram/pubkeys/a.pub": nil, "other/.engram/pubkeys.md": nil,
	}
	for path := range files {
		if IsKeyPath(path) {
			t.Fatalf("unexpected key path %q", path)
		}
	}
	for _, input := range []map[string][]byte{nil, {}, files} {
		tree := build(t, input)
		if len(tree.Scopes()) != 0 {
			t.Fatal("unexpected scope in plaintext tree")
		}
		assertSet(t, tree, "", "")
		assertSet(t, tree, "a/b", "")
	}
	k := sample(4)
	files["team/"+zone+"local.pub"] = k.Bytes()
	tree := build(t, files)
	if !slices.Equal(tree.Scopes(), []string{"team"}) {
		t.Fatal("nested declarations must not add a root scope")
	}
	assertSet(t, tree, "", "")
	assertSet(t, tree, "team/docs", "team", k)
	assertSet(t, tree, "teams", "")
}

func TestUnionAndScope(t *testing.T) {
	a, b, c, d := sample(1), sample(2), sample(3), sample(4)
	files := map[string][]byte{
		zone + "key.pub":                        a.Bytes(),
		zone + "copy.pub":                       a.Bytes(),
		"work/" + zone + "key.pub":              b.Bytes(),
		"work/" + zone + "inherited.pub":        a.Bytes(),
		"work/x/" + zone + "b.pub":              b.Bytes(),
		"work/x/team/" + zone + "key.pub":       c.Bytes(),
		"work/x/team/sub/" + zone + "again.pub": a.Bytes(),
		"work/z/" + zone + "c.pub":              c.Bytes(),
		"other/" + zone + "d.pub":               d.Bytes(),
	}
	tree := build(t, files)
	want := []string{"", "other", "work", "work/x/team", "work/z"}
	if !slices.Equal(tree.Scopes(), want) {
		t.Fatal("scopes must include only effective additions in lexical order")
	}
	assertSet(t, tree, "", "", a)
	assertSet(t, tree, "work", "work", a, b)
	assertSet(t, tree, "work/x/deep", "work", a, b)
	assertSet(t, tree, "work/x/team/sub/deep", "work/x/team", a, b, c)
	assertSet(t, tree, "work/z", "work/z", a, b, c)
	assertSet(t, tree, "workshop", "", a)
	assertSet(t, tree, "other/leaf", "other", a, d)

	// A snapshot is independent of the source map and of callers modifying
	// previous results, including the byte slices inside public keys.
	clear(files[zone+"key.pub"])
	clear(files)
	scopes := tree.Scopes()
	scopes[0] = "changed"
	keys := tree.Effective("work")
	clear(keys[0].Signing)
	keys[1] = Key{}
	if !slices.Equal(tree.Scopes(), want) {
		t.Fatal("scopes aliased the returned slice")
	}
	assertSet(t, tree, "work", "work", a, b)
	assertSet(t, tree, "work/../other", "")
}

func TestReuseAcrossDisjointSubtrees(t *testing.T) {
	a, b := sample(1), sample(2)
	for _, mixed := range []Key{{Recipient: a.Recipient, Signing: b.Signing}, {Recipient: b.Recipient, Signing: a.Signing}} {
		reject(t, map[string][]byte{
			"a/" + zone + "one.pub": a.Bytes(),
			"b/" + zone + "two.pub": mixed.Bytes(),
		}, errReuse)
	}
}

func TestDiagnosticsIncludeEveryAliasAndIndependentError(t *testing.T) {
	a, b, c := sample(1), sample(2), sample(3)
	mixed := Key{Recipient: a.Recipient, Signing: b.Signing}
	invalid := Key{Recipient: c.Recipient, Signing: a.Signing}.Bytes()
	files := map[string][]byte{
		zone + "first.pub":                 a.Bytes(),
		"a/" + zone + "alias.pub":          a.Bytes(),
		"b/" + zone + "other.pub":          b.Bytes(),
		"b/" + zone + "unrelated.pub":      c.Bytes(),
		"c/" + zone + "mixed.pub":          mixed.Bytes(),
		"c/deep/" + zone + "also.pub":      mixed.Bytes(),
		"d/" + zone + "missing-lf.pub":     invalid[:len(invalid)-1],
		"d/" + zone + "empty.pub":          nil,
		"e/" + zone + "bad.name.pub":       invalid,
		"e/" + zone + "nested/invalid.pub": invalid,
	}
	// Malformed and pruned declarations cannot implicate c. A file that
	// conflicts on both components still gets exactly one diagnostic.
	assertDiagnostics(t, files,
		Diagnostic{zone + "first.pub", errReuse},
		Diagnostic{"a/" + zone + "alias.pub", errReuse},
		Diagnostic{"b/" + zone + "other.pub", errReuse},
		Diagnostic{"c/" + zone + "mixed.pub", errReuse},
		Diagnostic{"c/deep/" + zone + "also.pub", errReuse},
		Diagnostic{"d/" + zone + "empty.pub", errKey},
		Diagnostic{"d/" + zone + "missing-lf.pub", errKey},
		Diagnostic{"e/.engram/pubkeys", errPath},
	)
}

func TestEffectiveLimit(t *testing.T) {
	files := map[string][]byte{}
	for i := range 255 {
		files[zone+fmt.Sprintf("k%d.pub", i)] = sample(uint32(i)).Bytes()
	}
	files["a/"+zone+"last.pub"] = sample(255).Bytes()
	files["b/"+zone+"last.pub"] = sample(256).Bytes()
	files["a/x/"+zone+"duplicate.pub"] = sample(255).Bytes()
	tree := build(t, files)
	if len(tree.Effective("a/x")) != 256 || len(tree.Effective("b")) != 256 || tree.Scope("a/x") != "a" {
		t.Fatal("limit must count distinct pairs per effective set")
	}
	files["a/x/"+zone+"overflow.pub"] = sample(257).Bytes()
	files["a/x/deep/"+zone+"more.pub"] = sample(258).Bytes()
	files["a/y/"+zone+"overflow.pub"] = sample(259).Bytes()
	files["b/deep/x/"+zone+"overflow.pub"] = sample(260).Bytes()
	files["b/"+zone+"bad.pub"] = nil
	assertDiagnostics(t, files,
		Diagnostic{"a/x/.engram/pubkeys", errLimit},
		Diagnostic{"a/y/.engram/pubkeys", errLimit},
		Diagnostic{"b/" + zone + "bad.pub", errKey},
		Diagnostic{"b/deep/x/.engram/pubkeys", errLimit},
	)
	files[zone+"more.pub"] = sample(258).Bytes()
	files[zone+"overflow.pub"] = sample(259).Bytes()
	assertDiagnostics(t, files,
		Diagnostic{".engram/pubkeys", errLimit},
		Diagnostic{"b/" + zone + "bad.pub", errKey},
	)
}
