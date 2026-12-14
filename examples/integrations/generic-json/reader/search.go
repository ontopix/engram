package main

import (
	"cmp"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/documentprofile"
	"github.com/ontopix/engram/internal/markdownprofile"
)

func index(s *checker.Snapshot) corpus {
	c := corpus{s, map[string]record{}, map[string][]string{}}
	known := identify(s)
	for _, p := range slices.Sorted(maps.Keys(s.Records)) {
		r := s.Records[p]
		c.records[p] = record{r, known[r.SchemaPath], s.Schemas[r.SchemaPath].Scope}
		if r.Pinned {
			dir := path.Dir(p)
			c.pins[dir] = append(c.pins[dir], p)
		}
	}
	return c
}

// Only validated internal destinations can enter the graph. External URLs,
// assets, missing optional targets, schemas and routine files never do.
func (c corpus) links(p string) []string {
	var md markdownprofile.Document
	var targets []string
	if r, ok := c.records[p]; ok {
		md = r.Markdown
		for _, w := range documentprofile.YAMLWikilinks(r.Frontmatter) {
			targets = append(targets, w.Link.RecordPath())
		}
	} else {
		m := c.Maps[p]
		md = m.Markdown
		// A match anywhere in the map must not select its entire catalog.
		// Generated descriptions are matched separately during descent.
		if region, ok := documentprofile.DetectCatalog(m.Body).Region(); ok {
			prose := append(slices.Clone(m.Body[:region.Span.Start]), m.Body[region.Span.End:]...)
			md = markdownprofile.Parse(prose)
		}
	}
	for _, w := range md.Wikilinks {
		if link, err := documentprofile.ParseWikilink(w.Raw); err == nil {
			targets = append(targets, link.RecordPath())
		}
	}
	for _, l := range md.Links {
		dest, _, _ := strings.Cut(l.Destination, "#")
		dest, _, _ = strings.Cut(dest, "?")
		if dest != "" && !strings.Contains(dest, ":") {
			targets = append(targets, path.Join(path.Dir(p), dest))
		}
	}
	return slices.DeleteFunc(targets, func(t string) bool { return c.records[t].Record == nil || p == t })
}

type match struct {
	Path                   string   `json:"path"`
	Reasons                []string `json:"reasons"`
	Lines                  []int    `json:"match_lines,omitempty"`
	Related                string   `json:"via,omitempty"`
	priority, hits, linked int
	date                   string
}

func (m *match) add(priority int, reason string) {
	if !slices.Contains(m.Reasons, reason) {
		m.Reasons = append(m.Reasons, reason)
	}
	m.priority = max(priority, m.priority)
}

func containsAny(s string, terms []string) bool {
	for _, term := range terms {
		if strings.Contains(s, term) {
			return true
		}
	}
	return false
}

// Preserve literal matches and additionally split compounds such as
// "sender-mapping". Extra terms (including translations) come from the host.
func components(terms []string) []string {
	var parts []string
	for _, t := range terms {
		if strings.Contains(t, "-") {
			for _, word := range strings.Split(t, "-") {
				if len(word) >= 4 {
					parts = append(parts, word)
				}
			}
		}
	}
	return parts
}

func matchLines(data string, terms []string) []int {
	var lines []int
	for i, line := range strings.Split(data, "\n") {
		if containsAny(line, terms) {
			lines = append(lines, i+1)
		}
	}
	return lines
}

type selection struct {
	ranked []*match
	maps   []string
}

func (r record) isReview() bool {
	return r.profile == review || r.profile == editableReview
}

// A monthly review links every day. For a text hit, follow its local
// citations instead of filling the result with unrelated days. Explicit
// review seeds still traverse the entire source list.
func (r record) citations(terms []string) []string {
	var paths []string
	for _, para := range strings.Split(string(r.Body), "\n\n") {
		if !containsAny(strings.ToLower(para), terms) {
			continue
		}
		for _, w := range markdownprofile.Parse([]byte(para)).Wikilinks {
			if link, err := documentprofile.ParseWikilink(w.Raw); err == nil {
				paths = append(paths, link.RecordPath())
			}
		}
	}
	return paths
}

func (c corpus) search(o options) selection {
	var result selection
	if len(o.terms) == 0 {
		if _, ok := c.records[o.path]; ok {
			result.ranked = []*match{{Path: o.path, Reasons: []string{"exact"}}}
		}
		return result
	}
	candidates := map[string]*match{}
	get := func(p string) *match {
		if candidates[p] == nil {
			candidates[p] = &match{Path: p}
		}
		return candidates[p]
	}
	parts := components(o.terms)
	allTerms := append(slices.Clone(o.terms), parts...)
	out, in, successors := map[string][]string{}, map[string][]string{}, map[string][]string{}
	// Navigate the checked directory maps independently of the grep pass.
	// Keep matching maps even if they contain no record links.
	dirs := map[string]bool{}
	for _, dir := range c.Tree.Directories {
		p := path.Join(dir, "README.md")
		m := c.Maps[p]
		dirs[dir] = dir != "." && (dirs[path.Dir(dir)] || containsAny(strings.ToLower(*m.Description), o.terms))
		if containsAny(strings.ToLower(string(c.Tree.Files[p].Data)), o.terms) {
			result.maps = append(result.maps, p)
			for _, target := range c.links(p) {
				get(target).add(1, "map_link")
			}
		}
	}
	for _, p := range slices.Sorted(maps.Keys(c.records)) {
		r := c.records[p]
		if dirs[path.Dir(p)] {
			get(p).add(1, "directory_description")
		}
		if c.Maps[path.Join(path.Dir(p), "README.md")].Catalog == "all" && containsAny(strings.ToLower(*r.Description), o.terms) {
			get(p).add(4, "catalog_description")
		}
		if p == o.path {
			get(p).add(7, "seed")
		}
		data := strings.ToLower(string(r.Bytes))
		for _, term := range o.terms {
			if strings.Contains(data, term) || strings.Contains(strings.ToLower(p), term) {
				m := get(p)
				m.add(4, "literal")
				m.hits++
			}
		}
		if containsAny(data, parts) {
			get(p).add(3, "compound_part")
		}
		out[p] = c.links(p)
		for _, target := range out[p] {
			in[target] = append(in[target], p)
		}
		if r.profile == fact {
			for _, prior := range r.targets("supersedes") {
				if c.records[prior].profile == fact && !slices.Contains(successors[prior], p) {
					successors[prior] = append(successors[prior], p)
				}
			}
		}
	}

	// Follow one hop in both directions. Matching reviews also bring their
	// sources into consideration. Keep review citations separate from pins.
	for _, p := range slices.Sorted(maps.Keys(candidates)) {
		if candidates[p].priority < 3 {
			continue
		}
		r := c.records[p]
		follow := func(targets []string, reason string) {
			for _, t := range targets {
				m := get(t)
				m.add(2, reason)
				if p == o.path && !r.isReview() && !c.records[t].isReview() {
					m.add(5, "seed_link")
					m.Related = p
				}
				// Favor the other side of a strong primary match, e.g.
				// the original decision linked to a reversal matching
				// both phrases. One shared broad term is weak evidence.
				if candidates[p].hits > 1 && !r.isReview() && !c.records[t].isReview() {
					m.linked = 1
				}
				if m.Related == "" {
					m.Related = p
				}
			}
		}
		if r.isReview() && p != o.path {
			cited := r.citations(allTerms)
			for _, t := range out[p] {
				if slices.Contains(cited, t) {
					follow([]string{t}, "outgoing")
				}
			}
		} else {
			follow(out[p], "outgoing")
		}
		follow(in[p], "backlink")
	}

	// A later withdrawal may not contain any query terms. Traverse the full
	// successor chain, including forks and cycles, even beyond the display cap.
	queue := slices.Sorted(maps.Keys(candidates))
	seen := map[string]bool{}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		if seen[p] {
			continue
		}
		seen[p] = true
		if len(successors[p]) > 1 {
			get(p).add(6, "competing_successors")
		}
		for _, next := range successors[p] {
			m := get(next)
			m.add(6, "supersedes")
			m.Related = p
			get(p).add(5, "has_successor")
			queue = append(queue, next)
		}
	}
	for p, m := range candidates {
		r := c.records[p]
		if r.profile == daily || r.profile == editable {
			m.date = r.field("date")
		}
		// Prefer primary evidence to editorial summaries within a search.
		if r.isReview() && p != o.path {
			m.priority = min(2, m.priority)
		}
		m.Lines = matchLines(strings.ToLower(string(r.Bytes)), allTerms)
		result.ranked = append(result.ranked, m)
	}
	slices.SortFunc(result.ranked, func(a, b *match) int {
		return cmp.Or(cmp.Compare(b.priority, a.priority), cmp.Compare(b.hits, a.hits),
			cmp.Compare(b.linked, a.linked), strings.Compare(b.date, a.date), strings.Compare(a.Path, b.Path))
	})
	return result
}
