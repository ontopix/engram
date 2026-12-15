//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/bundle"
)

func TestProjectionDelta(t *testing.T) {
	large := bytes.Repeat([]byte{7}, 1<<20)
	base := map[string][]byte{"notes/old": []byte("removed"), "notes/keep": large, "notes/replace": []byte("before")}
	target := map[string][]byte{"notes/keep": large, "notes/replace": []byte("after"), "notes/new": {}}
	p := projection{"channel", 7, "notes", target}
	raw, err := encodeProjection(p, base)
	if err != nil || len(raw) > 512 {
		t.Fatalf("oversized increment or error: %d %v", len(raw), err)
	}
	got, err := decodeProjection(raw, p.Channel, p.Number, p.Scope, base)
	if err != nil || !sameFiles(got, target) || string(base["notes/old"]) != "removed" {
		t.Fatalf("projection mismatch: %v", err)
	}
	identical, err := encodeProjection(p, target)
	var d projectionDelta
	if err != nil || !canonical(identical, &d) || len(d.Put)+len(d.Delete) != 0 {
		t.Fatal("unchanged scope copied")
	}
	full, err := encodeProjection(p, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err = decodeProjection(full, p.Channel, p.Number, p.Scope, nil)
	if err != nil || !sameFiles(got, target) {
		t.Fatal("old full body or independent baseline rejected")
	}
	for name, change := range map[string]func(*projectionDelta){
		"base":              func(x *projectionDelta) { x.Base = strings.Repeat("0", 64) },
		"channel":           func(x *projectionDelta) { x.Channel = "another" },
		"revision":          func(x *projectionDelta) { x.Number++ },
		"scope":             func(x *projectionDelta) { x.Scope = "elsewhere" },
		"undeclared delete": func(x *projectionDelta) { x.Delete = []string{"notes/missing"} },
		"repeated delete":   func(x *projectionDelta) { x.Delete = []string{"notes/old", "notes/old"} },
		"unordered delete":  func(x *projectionDelta) { x.Delete = []string{"notes/old", "notes/keep"} },
		"overlap":           func(x *projectionDelta) { x.Put["notes/old"] = []byte("both") },
		"redundant":         func(x *projectionDelta) { x.Put["notes/keep"] = large },
		"sibling":           func(x *projectionDelta) { x.Put["other/file"] = []byte("outside") },
		"unsafe":            func(x *projectionDelta) { x.Put["notes/.git/config"] = nil },
	} {
		t.Run(name, func(t *testing.T) {
			var x projectionDelta
			if !canonical(raw, &x) {
				t.Fatal("delta framing")
			}
			change(&x)
			bad, _ := json.Marshal(x)
			if view, err := decodeProjection(bad, p.Channel, p.Number, p.Scope, base); view != nil || err != ErrTrust {
				t.Fatal("accepted invalid delta")
			}
		})
	}
	if _, err := decodeProjection(raw, p.Channel, p.Number, p.Scope, nil); err != ErrTrust {
		t.Fatal("missing base")
	}
}

func TestScopeStartsAtIndependentBaseline(t *testing.T) {
	m := &image{byScope: map[string]map[string][]byte{"notes/deep": {"notes/deep/file": {1}}}}
	if deltaBase("notes/deep", []string{"", "notes", "notes/deep"}, m) != nil {
		t.Fatal("new ancestor cannot see an earlier descendant key")
	}
	if deltaBase("notes/deep", []string{"", "other", "notes/deep"}, m) == nil {
		t.Fatal("unrelated split must preserve the baseline")
	}
}

func TestSealedChapterContinuity(t *testing.T) {
	h := history{{record: record{Number: 1, Channel: "channel"}, id: "a", digest: "one"}, {record: record{Number: 2, Channel: "channel"}, id: "b", digest: "two"}}
	rs := rings{"": {History: []chapter{{1, []section{{"", 0, []byte("root")}}}, {2, nil}}}, "notes": {History: []chapter{{1, []section{{"notes", 1, []byte("private")}}}, {2, nil}}}}
	cp := &checkedPrefix{Outer: h[0].id, Digest: h[0].digest, Proof: bundle.Proof{Source: h[0].binding(), Operations: []string{"op"}}, Chapters: map[string]string{}}
	for scope, r := range rs {
		cp.Chapters[scope] = chapterDigest(r.History[:1])
	}
	if !cp.overlaps(h, rs, 1) {
		t.Fatal("valid signed extension unavailable")
	}
	if cp.overlaps(h, rs, -1) {
		t.Fatal("shortened history")
	}
	rs["notes"].History[0].Sections[0].Box++
	if cp.overlaps(h, rs, 1) {
		t.Fatal("substituted section")
	}
	rs["notes"].History[0].Sections[0].Box--
	rs[""].History[0].Sections[0].Secret[0]++
	if cp.overlaps(h, rs, 1) {
		t.Fatal("substituted root key")
	}
}

func TestCheckedPrefixSurvivesReopenAndRejectsChangedInputs(t *testing.T) {
	ctx := t.Context()
	s, p, v := replayFixture(t, true)
	if err := s.integrate(ctx, p, v); err != ErrConflict {
		t.Fatal("expected diverging edits", err)
	}
	s.req.Abort = true
	if _, err := s.resolveReplay(ctx); err != nil {
		t.Fatal(err)
	}
	s.codec.Limits = bundle.ScopedLimits()
	p.boxes = make([]box, 1)
	h := history{{id: "first"}, p}
	rs := rings{"": {Members: []string{s.member().Pair}, History: []chapter{{1, []section{{"", 0, []byte("first")}}}, {2, []section{{"", 0, []byte("second")}}}}}}
	s.state.Checked = verifiedPrefix(p, v, rs)
	replayOK(t, s.save())
	reloadReplay(t, s)
	if bytes.Contains(s.old, []byte(v.Range().Tip.String())) || bytes.Contains(s.old, []byte(v.OperationID())) {
		t.Fatal("unsealed receipt")
	}
	if start, got, view := s.resume(ctx, h, rs, 1); start != 2 || got == nil || view == nil || got.Range() != v.Range() {
		t.Fatalf("reuse at %d", start)
	}
	if start, _, _ := s.resume(ctx, h, rs, 0); start != 0 {
		t.Fatal("skipped requested earlier revision")
	}
	if start, _, _ := s.resume(ctx, append(h, publication{id: "unrelated"}), rs, 2); start != 0 {
		t.Fatal("missing chapter")
	}
	s.state.Checked.Proof.Rules = "obsolete"
	if start, _, _ := s.resume(ctx, h, rs, 1); start != 0 {
		t.Fatal("reused obsolete rule set")
	}
	reloadReplay(t, s)
	s.state.Checked.Proof.Inventory = strings.Repeat("0", 64)
	if start, _, _ := s.resume(ctx, h, rs, 1); start != 0 {
		t.Fatal("used the wrong local inventory")
	}
}
