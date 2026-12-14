package main

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/documentprofile"
)

// Include prose and policy in the trust decision. Names and revisions alone
// are not unique across installations, or even across sibling scopes.
const (
	fact           = "curated-fact"
	project        = "project"
	person         = "person"
	note           = "curated-note"
	daily          = "append-only-journal"
	editable       = "editable-journal"
	review         = "atlas-review"
	editableReview = "editable-review"
)

var profiles = map[string]string{
	// schemas/
	"42ca69497ccdbf8b82b63bf638f95cb90370cfeb49d190cb7275f53c9243072d": fact,
	"be0409c826e99c50031100a46c9a5c8470680cfeb924ac4d088528e6d47931c1": project,
	"92dd04cf2f9ca3148329262d6dbc16e4de5f6571096577a70137461780628975": person,
	"d9ee5d688e119b2d71cc9cdd7e5ca9bb9e797293d1473f66364f6b00d768e318": note,
	"9d8c7491a32476fee83713b0ccad7845fd0945c75510738324301641550e0eef": daily,
	// examples/journal/ and examples/packages/
	"98bcb2728016734300f3a9735da9d03d534029ad353787fdaaddf7abba4a2fda": review,
	"9b8e1766ac4b44945f28bf36b6be77c3d8672473d3ecc9e685e40888d0250e3b": editable,
	"9f8a30a94fa01271fd51b66f9816d2213e5f434da0b01f0d7e7d19d9248775f6": editableReview,
	"a2a2e3c57918efd15330f731de0ec4f653a63142322c569632863db920a4225b": person,
	"8b7f6a50dfcf90f630a96e80e1d923cecbeabca712f2ac6b6449c868950934bc": project,
}

type record struct {
	*checker.Record
	profile, scope string
}

func (r record) field(key string) string {
	if v, ok := r.Frontmatter.Lookup(key); ok {
		return v.String
	}
	return ""
}

func (r record) list(key string) []string {
	var values []string
	if v, ok := r.Frontmatter.Lookup(key); ok {
		for _, x := range v.Sequence {
			values = append(values, x.String)
		}
	}
	return values
}

func (r record) targets(key string) []string {
	var targets []string
	for _, value := range r.list(key) {
		if w, ok, err := documentprofile.ParseScalarWikilink(value); ok && err == nil {
			targets = append(targets, w.RecordPath())
		}
	}
	return targets
}

type corpus struct {
	*checker.Snapshot
	records map[string]record
	pins    map[string][]string
}

func identify(s *checker.Snapshot) map[string]string {
	identified := map[string]string{}
	for p := range s.Schemas {
		digest := fmt.Sprintf("%x", sha256.Sum256(s.Tree.Files[p].Data))
		identified[p] = profiles[digest]
	}
	return identified
}

type provenance struct {
	Line int    `json:"line"`
	Text string `json:"text"`
}

type metadata struct {
	Profile     string       `json:"profile"`
	Date        string       `json:"date,omitempty"`
	PeriodStart string       `json:"period_start,omitempty"`
	PeriodEnd   string       `json:"period_end,omitempty"`
	ValidFrom   string       `json:"valid_from,omitempty"`
	ValidUntil  string       `json:"valid_until,omitempty"`
	Interval    string       `json:"interval,omitempty"`
	Source      string       `json:"source,omitempty"`
	Claim       string       `json:"claim,omitempty"`
	References  []provenance `json:"references,omitempty"`
}

var recorded = regexp.MustCompile("^- Recorded ([0-9]{4}-[0-9]{2}-[0-9]{2}) ")

func (r record) metadata(on string) *metadata {
	m := &metadata{Profile: r.profile}
	switch r.profile {
	case "":
		return nil
	case fact:
		m.Source, m.Claim = r.field("source"), r.field("claim")
		m.ValidFrom, m.ValidUntil = r.field("valid_from"), r.field("valid_until")
		switch {
		case m.ValidUntil != "" && m.ValidFrom > m.ValidUntil:
			m.Interval = "inverted"
		case m.ValidFrom == "" && m.ValidUntil == "":
			m.Interval = "unknown"
		case on != "" && on < m.ValidFrom:
			m.Interval = "before_start"
		case m.ValidUntil != "" && on > m.ValidUntil:
			m.Interval = "after_end"
		case on != "":
			m.Interval = "within_known_bounds"
		}
	case review, editableReview:
		m.PeriodStart, m.PeriodEnd = r.field("period_start"), r.field("period_end")
	case daily, editable:
		m.Date = r.field("date")
	}
	if r.profile == daily || r.profile == editable || r.profile == project || r.profile == person {
		for i, line := range strings.Split(string(r.Bytes), "\n") {
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "Source:") || strings.HasPrefix(t, "Sources:") || strings.ContainsAny(t, "←→") || recorded.MatchString(t) {
				m.References = append(m.References, provenance{i + 1, t})
			}
		}
	}
	return m
}
