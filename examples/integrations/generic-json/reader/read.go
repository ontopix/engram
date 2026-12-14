package main

import (
	"bytes"
	"path"
	"slices"
	"strings"

	"github.com/ontopix/engram/internal/checker"
)

type evidence struct {
	match
	Role      string    `json:"role"`
	Type      string    `json:"type,omitempty"`
	Scope     string    `json:"scope,omitempty"`
	Schema    string    `json:"schema,omitempty"`
	Metadata  *metadata `json:"metadata,omitempty"`
	First     int       `json:"first_line"`
	Last      int       `json:"last_line"`
	Content   string    `json:"content,omitempty"`
	InContext bool      `json:"in_context,omitempty"`
}

type coverage struct {
	MapsScanned     int    `json:"maps_scanned"`
	MapsMatched     int    `json:"maps_matched"`
	RecordsScanned  int    `json:"records_scanned"`
	Candidates      int    `json:"candidates"`
	Returned        int    `json:"returned"`
	Limit           int    `json:"limit"`
	Bytes           int    `json:"content_bytes"`
	Budget          int    `json:"byte_limit"`
	Truncated       bool   `json:"truncated"`
	Blocked         string `json:"first_over_budget,omitempty"`
	ContextComplete bool   `json:"context_complete"`
}

type response struct {
	Store           string            `json:"store"`
	Commit          string            `json:"host_commit,omitempty"`
	Digest          string            `json:"snapshot_sha256"`
	Mode            string            `json:"mode"`
	Publication     string            `json:"publication"`
	Certainty       string            `json:"certainty"`
	Absence         string            `json:"absence"`
	On              string            `json:"interval_date,omitempty"`
	Terms           []string          `json:"terms,omitempty"`
	Requested       string            `json:"requested_path,omitempty"`
	RequestedStatus string            `json:"requested_status,omitempty"`
	Context         []evidence        `json:"context"`
	Schemas         map[string]string `json:"schemas"`
	Evidence        []evidence        `json:"evidence"`
	Coverage        coverage          `json:"coverage"`
	Diagnostics     *report           `json:"diagnostics,omitempty"`
}

// Ancestors precede descendants. Always enumerate direct pins mechanically,
// including those omitted by dirs/none catalogs. A partial context never
// licenses delivery of the dependent body.
func ancestors(dir string) []string {
	var dirs []string
	for {
		dirs = append(dirs, dir)
		if dir == "." {
			break
		}
		dir = path.Dir(dir)
	}
	slices.Reverse(dirs)
	return dirs
}

func read(s *checker.Snapshot, o options) (response, error) {
	c := index(s)
	out := response{
		Store: o.store, Commit: o.commit, Digest: fingerprint(s),
		Publication: "unverified", Certainty: "recorded_only", Absence: "not_established",
		On: o.on, Terms: o.terms, Requested: o.path,
		Context: []evidence{}, Schemas: map[string]string{}, Evidence: []evidence{},
		Coverage: coverage{Budget: o.budget, Limit: o.limit, ContextComplete: true},
	}
	cov := &out.Coverage
	if o.path != "" {
		out.RequestedStatus = "not_found_so_far"
		if _, ok := c.records[o.path]; ok {
			out.RequestedStatus = "withheld"
		}
	}
	if o.diagnostics {
		d, err := c.diagnose(o.atlasSources)
		if err != nil {
			return response{}, err
		}
		out.Diagnostics = d
	}
	selected := c.search(o)
	switch {
	case len(o.terms) > 0:
		out.Mode = "current_check"
		cov.MapsScanned, cov.MapsMatched, cov.RecordsScanned = len(s.Maps), len(selected.maps), len(c.records)
	case o.path != "":
		out.Mode = "exact"
	default:
		out.Mode = "diagnostics"
		return out, nil
	}

	delivered := map[string]bool{}
	take := func(m match, role string) bool {
		p := m.Path
		e := evidence{match: m, Role: role, First: 1}
		raw := s.Tree.Files[p].Data
		e.Last = bytes.Count(raw, []byte{'\n'})
		if len(raw) > 0 && raw[len(raw)-1] != '\n' {
			e.Last++
		}
		size := len(raw)
		if delivered[p] {
			e.InContext = true
			size = 0
		}
		r, ok := c.records[p]
		if ok {
			e.Type, e.Schema, e.Scope = r.Type, r.SchemaPath, r.scope
			if _, used := out.Schemas[e.Schema]; !used {
				size += len(s.Tree.Files[e.Schema].Data)
			}
		}
		if size > cov.Budget-cov.Bytes {
			cov.Truncated, cov.Blocked = true, p
			return false
		}
		cov.Bytes += size
		if !e.InContext {
			e.Content = string(raw)
			if ok {
				out.Schemas[e.Schema] = string(s.Tree.Files[e.Schema].Data)
				e.Metadata = r.metadata(o.on)
			}
		}
		delivered[p] = true
		if role == "record" {
			out.Evidence = append(out.Evidence, e)
			if p == o.path {
				out.RequestedStatus = "returned"
			}
		} else {
			out.Context = append(out.Context, e)
		}
		return true
	}

	enter := func(dir string) bool {
		for _, d := range ancestors(dir) {
			p := path.Join(d, "README.md")
			if delivered[p] {
				continue
			}
			m := match{Path: p, Reasons: []string{"route"}}
			if slices.Contains(selected.maps, p) {
				m.add(0, "literal")
				m.Lines = matchLines(strings.ToLower(string(s.Tree.Files[p].Data)), o.terms)
			}
			if !take(m, "map") {
				cov.ContextComplete = false
				return false
			}
			for _, pin := range c.pins[d] {
				if !take(match{Path: pin, Reasons: []string{"pinned"}}, "pin") {
					cov.ContextComplete = false
					return false
				}
			}
		}
		return true
	}
	cov.Candidates = len(selected.ranked)
	cov.Truncated = cov.Candidates > o.limit
	if !enter(".") {
		return out, nil
	}
	if out.RequestedStatus == "not_found_so_far" {
		// Still expose the deepest existing map and pins along the route.
		dir := path.Dir(o.path)
		for dir != "." && c.Maps[path.Join(dir, "README.md")] == nil {
			dir = path.Dir(dir)
		}
		if !enter(dir) {
			return out, nil
		}
	}
	for _, m := range selected.ranked[:min(o.limit, cov.Candidates)] {
		if !enter(path.Dir(m.Path)) || !take(*m, "record") {
			break
		}
	}
	cov.Returned = len(out.Evidence)
	if cov.Blocked == "" {
		for _, p := range selected.maps {
			if !enter(path.Dir(p)) {
				break
			}
		}
	}
	return out, nil
}
