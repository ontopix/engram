package main

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

type issue struct {
	Code   string `json:"code"`
	Path   string `json:"path"`
	Detail string `json:"detail,omitempty"`
}

type report struct {
	Checked int     `json:"known_records"`
	Skipped int     `json:"unknown_records_skipped"`
	Issues  []issue `json:"review"`
	Omitted int     `json:"omitted"`
}

func (d *report) flag(code, p, detail string) {
	if len(d.Issues) >= 100 {
		d.Omitted++
		return
	}
	d.Issues = append(d.Issues, issue{code, p, detail})
}

var dateToken = regexp.MustCompile("[0-9]{4}-[0-9]{2}-[0-9]{2}")
var entryID = regexp.MustCompile("(?m)^- [*][*]#([0-9]{2,}) · ")
var citation = regexp.MustCompile("([0-9]{4}-[0-9]{2}-[0-9]{2})#([0-9]+)")
var atlasID = regexp.MustCompile("ATLAS-[0-9]{8}-[0-9]{2}")
var atlasRow = regexp.MustCompile("(?m)^(ATLAS-[0-9]{8}-[0-9]{2}) [|] Available ([0-9-]+) ")

func (c corpus) diagnose(atlas bool) (*report, error) {
	d := &report{Issues: []issue{}}
	if atlas {
		if err := c.checkInventory(d); err != nil {
			return nil, err
		}
	}
	edges := map[string][]string{}
	successors := map[string][]string{}
	identities := map[[2]string]string{}
	tags := map[[2]string]int{}
	days := map[string][]record{}
	names := slices.Sorted(maps.Keys(c.records))
	for _, p := range names {
		r := c.records[p]
		if r.profile == "" {
			d.Skipped++
			continue
		}
		d.Checked++
		switch r.profile {
		case fact:
			if r.metadata("").Interval == "inverted" {
				d.flag("inverted_interval", p, "")
			}
			if r.field("source") == "no-reference" {
				d.flag("unreferenced_fact", p, "")
			}
			for _, t := range r.targets("supersedes") {
				if c.records[t].profile != fact {
					d.flag("unknown_fact_target", p, t)
					continue
				}
				if !slices.Contains(successors[t], p) {
					successors[t] = append(successors[t], p)
				}
				edges[p] = append(edges[p], t)
			}
		case review, editableReview:
			for _, t := range r.targets("sources") {
				other := c.records[t]
				if other.scope != r.scope || (other.profile != r.profile && other.profile != dayType(r.profile)) {
					d.flag("unverified_review_target", p, t)
					continue
				}
				if other.profile == r.profile {
					edges[p] = append(edges[p], t)
				}
			}
		case daily, editable:
			if path.Base(p) != r.field("date")+".md" {
				d.flag("day_filename", p, r.field("date"))
			}
			days[r.scope] = append(days[r.scope], r)
			if r.profile == editable {
				if section(r, "Coverage") == "" {
					d.flag("missing_coverage", p, "")
				}
				ids := map[string]bool{}
				for _, m := range entryID.FindAllStringSubmatch(string(r.Body), -1) {
					if ids[m[1]] || strings.Trim(m[1], "0") == "" {
						d.flag("invalid_entry_id", p, m[1])
					}
					ids[m[1]] = true
				}
			}
		case project, person:
			key := [2]string{r.profile, strings.ToLower(strings.TrimSpace(r.field("name")))}
			if first := identities[key]; first != "" {
				d.flag("same_name_keep_separate", p, first)
			} else {
				identities[key] = p
			}
			if r.profile == project {
				checkSupport(d, r, "Status")
				checkSupport(d, r, "Decisions")
			} else {
				checkSupport(d, r, "Facts")
			}
		case note:
			seen := map[string]bool{}
			for _, tag := range r.list("tags") {
				if tag == "" || seen[tag] {
					continue
				}
				seen[tag] = true
				key := [2]string{r.SchemaPath, tag}
				tags[key]++
				if tags[key] == 3 {
					d.flag("consider_type_for_tag", p, tag)
				}
			}
		}
	}

	state := map[string]int{}
	var visit func(string)
	visit = func(p string) {
		state[p] = 1
		for _, t := range edges[p] {
			switch {
			case p == t:
				d.flag("self_reference", p, "")
			case state[t] == 1:
				d.flag("cycle", p, t)
			case state[t] == 0:
				visit(t)
			}
		}
		state[p] = 2
	}
	for _, p := range names {
		if state[p] == 0 {
			visit(p)
		}
		if len(successors[p]) > 1 {
			// Several successors may be compatible. Only the reviewer can decide.
			d.flag("competing_successors", p, strings.Join(successors[p], ", "))
		}
		r := c.records[p]
		if r.profile == review || r.profile == editableReview {
			checkPeriod(d, r, days[r.scope])
		}
		if r.profile == editable || r.profile == editableReview || r.profile == project || r.profile == person || r.profile == note {
			c.checkCitations(d, r)
		}
	}
	return d, nil
}

func section(r record, name string) string {
	var lines []string
	active := false
	for _, line := range strings.Split(string(r.Body), "\n") {
		if strings.HasPrefix(line, "## ") {
			active = strings.TrimSpace(line[3:]) == name
		} else if active {
			lines = append(lines, line)
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func checkSupport(d *report, r record, name string) {
	content := section(r, name)
	if content == "" {
		d.flag("empty_section", r.Path, name)
		return
	}
	for _, line := range strings.Split(content, "\n") {
		if line == "" {
			continue
		}
		_, err := time.Parse(time.DateOnly, dateToken.FindString(line))
		if err != nil || strings.Contains(line, "no-reference") ||
			!strings.ContainsAny(line, "←→") && !strings.Contains(line, "[[") && !strings.Contains(line, "](") {
			d.flag("check_date_and_source", r.Path, name)
			return
		}
	}
}

func dayType(profile string) string {
	if profile == review {
		return daily
	}
	return editable
}

func checkPeriod(d *report, r record, days []record) {
	start, _ := time.Parse(time.DateOnly, r.field("period_start"))
	end, _ := time.Parse(time.DateOnly, r.field("period_end"))
	y, w := start.ISOWeek()
	week := fmt.Sprintf("%04d/%04d-w%02d.md", y, y, w)
	month := start.Format("2006/2006-01.md")
	if !(start.Weekday() == time.Monday && start.AddDate(0, 0, 6) == end && strings.HasSuffix(r.Path, "weekly/"+week)) &&
		!(start.Day() == 1 && start.AddDate(0, 1, -1) == end && strings.HasSuffix(r.Path, "monthly/"+month)) {
		d.flag("period_calendar_or_path", r.Path, "")
	}
	if section(r, "Coverage") == "" {
		d.flag("missing_coverage", r.Path, "")
	}
	available := map[string]bool{}
	sources := r.targets("sources")
	for _, day := range days {
		date := day.field("date")
		if day.profile != dayType(r.profile) || date < r.field("period_start") || date > r.field("period_end") {
			continue
		}
		available[date] = true
		if !slices.Contains(sources, day.Path) {
			d.flag("uncited_day", r.Path, day.Path)
		}
		for _, line := range strings.Split(string(day.Body), "\n") {
			if m := recorded.FindStringSubmatch(line); m != nil && m[1] > r.field("period_end") {
				d.flag("review_late_evidence", r.Path, day.Path+" recorded "+m[1])
			}
		}
	}
	// Bound work even for a malformed multi-millennium period.
	for date, n := start, 0; !date.After(end) && n < 31; date, n = date.AddDate(0, 0, 1), n+1 {
		if key := date.Format(time.DateOnly); !available[key] {
			d.flag("day_without_record", r.Path, key)
		}
	}
}

// An entry address must resolve through a linked editable day. Never join
// unrelated subtrees by a date alone.
func (c corpus) checkCitations(d *report, r record) {
	addresses := citation.FindAllStringSubmatch(string(r.Body), -1)
	if len(addresses) == 0 {
		return
	}
	links := c.links(r.Path)
	if r.profile == editable {
		links = append(links, r.Path)
	}
	if r.profile != editableReview && !slices.ContainsFunc(links, func(p string) bool { return c.records[p].profile == editable }) {
		return
	}
	for _, m := range addresses {
		found := map[string]bool{}
		for _, p := range links {
			t := c.records[p]
			if t.profile != editable || t.field("date") != m[1] {
				continue
			}
			for _, id := range entryID.FindAllStringSubmatch(string(t.Body), -1) {
				if id[1] == m[2] {
					found[p] = true
				}
			}
		}
		if len(found) != 1 {
			d.flag("check_entry_citation", r.Path, m[0])
		}
	}
}

func (c corpus) checkInventory(d *report) error {
	const inventory = "fixture-sources.txt"
	if identify(c.Snapshot)[".engram/schemas/journal-entry@v1.md"] != daily {
		return fmt.Errorf("Atlas source checks require the known append-only journal contract at the root")
	}
	data := string(c.Tree.Files[inventory].Data)
	available := map[string]string{}
	for _, row := range atlasRow.FindAllStringSubmatch(data, -1) {
		if available[row[1]] != "" {
			d.flag("duplicate_source", inventory, row[1])
		}
		available[row[1]] = row[2]
	}
	if len(available) == 0 {
		return fmt.Errorf("no Atlas inventory at %s", inventory)
	}
	used := map[string]bool{}
	for _, p := range slices.Sorted(maps.Keys(c.records)) {
		r := c.records[p]
		if r.scope != "." || r.profile != daily {
			continue
		}
		date := r.field("date")
		for _, line := range strings.Split(string(r.Body), "\n") {
			if m := recorded.FindStringSubmatch(line); m != nil {
				date = m[1]
			}
			for _, id := range atlasID.FindAllString(line, -1) {
				if available[id] == "" {
					d.flag("unknown_source", p, id)
				} else if available[id] > date {
					d.flag("source_not_yet_available", p, id)
				}
				used[id] = true
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(available)) {
		if !used[id] {
			d.flag("uncited_source", inventory, id)
		}
	}
	return nil
}
