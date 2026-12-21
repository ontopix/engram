//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"encoding/json"
	"testing"
)

// Build private grants without real identities. Each new wire grant
// contains only the active window and a key pointing backwards.
func syntheticGrants(t *testing.T, scope string, count int) (history, []*ring, []string) {
	t.Helper()
	var h history
	var grants []*ring
	var marks []string
	var prev *ring
	for n := 1; n <= count; n++ {
		index := 0
		if scope != "" {
			index = 1 + n%2
		}
		r := &ring{Scope: scope, Channel: "channel"}
		sections := []section{{scope, index, bytes.Repeat([]byte{byte(n)}, 77)}}
		if index != 0 {
			sections = append(sections, section{scope + "/deep", index + 1, bytes.Repeat([]byte{byte(n + 1)}, 77)})
		}
		packet, err := r.appendChapter(chapter{n, sections}, prev)
		replayOK(t, err)
		if len(r.History) > windowSize || (len(packet) > 0) != (n > 1 && (n-1)%windowSize == 0) {
			t.Fatal("unbounded window or duplicate sidecar", n)
		}
		boxes := make([]box, 4)
		boxes[index].archive = packet
		h = append(h, publication{record: record{Number: n}, boxes: boxes})
		grants = append(grants, r)
		marks = append(marks, r.through(len(r.History)))
		prev = r
	}
	return h, grants, marks
}
func copyGrant(t *testing.T, r *ring) *ring {
	t.Helper()
	raw, err := json.Marshal(r)
	replayOK(t, err)
	var got ring
	if !canonical(raw, &got) {
		t.Fatal("decode grant")
	}
	return &got
}
func TestChapterWindows(t *testing.T) {
	for _, scope := range []string{"", "notes"} {
		h, grants, marks := syntheticGrants(t, scope, 3*windowSize+2)
		for i := range grants {
			for _, floor := range []int{0, max(0, i-1), i} {
				r := copyGrant(t, grants[i])
				replayOK(t, r.expand(t.Context(), h[floor:i+1]))
				if floor == 0 && len(r.History) != i+1 || floor == i && len(r.History) > windowSize {
					t.Fatal("wrong history length", i, floor)
				}
				for j := range r.History {
					n := r.History[j].Number
					if r.through(j+1) != marks[n-1] {
						t.Fatal("changed commitment", i, n)
					}
				}
				if r.History[0].Number > floor+1 {
					t.Fatal("missing boundary")
				}
			}
		}
	}
}
func TestRejectBrokenWindows(t *testing.T) {
	h, grants, marks := syntheticGrants(t, "notes", windowSize*2+1)
	tip := grants[len(grants)-1]
	for label, mutate := range map[string]func(*ring){
		"domain":       func(r *ring) { r.Channel = "different" },
		"scope":        func(r *ring) { r.Scope = "other" },
		"wrong key":    func(r *ring) { r.Earlier.Key[0] ^= 1 },
		"wrong index":  func(r *ring) { r.Earlier.Box-- },
		"wrong number": func(r *ring) { r.Earlier.Number-- },
		"short":        func(r *ring) { r.Earlier.Key = nil },
		"cycle":        func(r *ring) { r.History[0].Number++ },
	} {
		r := copyGrant(t, tip)
		mutate(r)
		if err := r.expand(t.Context(), h); err == nil {
			t.Fatal(label)
		}
	}
	r := copyGrant(t, tip)
	if err := r.expand(t.Context(), h[len(h)-1:]); err != nil {
		t.Fatal(err)
	}
	r.Earlier.Key[0] ^= 1
	if r.through(1) == marks[len(marks)-1] {
		t.Fatal("receipt did not bind link")
	}
	old := &h[windowSize].boxes[grants[windowSize].Earlier.Box].archive
	(*old)[0] ^= 1
	if err := copyGrant(t, tip).expand(t.Context(), h); err == nil {
		t.Fatal("altered archive")
	}
	*old = nil
	if err := copyGrant(t, tip).expand(t.Context(), h); err == nil {
		t.Fatal("missing archive")
	}
	root, grants, _ := syntheticGrants(t, "", windowSize+1)
	truncated := copyGrant(t, grants[windowSize])
	truncated.Earlier = nil
	if err := truncated.expand(t.Context(), root); err == nil {
		t.Fatal("new genesis accepted")
	}
}

func TestManyChapterWindows(t *testing.T) {
	if testing.Short() {
		t.Skip("long key history")
	}
	h, grants, marks := syntheticGrants(t, "", 10001)
	r := copyGrant(t, grants[len(grants)-1])
	if wire, err := json.Marshal(r); err != nil || len(wire) > 8192 {
		t.Fatal("grant still grows with history")
	}
	replayOK(t, r.expand(t.Context(), h))
	if len(r.History) != len(h) || r.through(1) != marks[0] || r.through(len(h)) != marks[len(h)-1] {
		t.Fatal("lost early or current key history")
	}
}
