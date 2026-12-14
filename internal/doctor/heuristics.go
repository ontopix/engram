package doctor

import (
	"bytes"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/documentprofile"
	"github.com/ontopix/engram/internal/markdownprofile"
	"github.com/ontopix/engram/internal/snapshot"
)

func appendHeuristics(current *inspection) {
	if current.accepted == nil || current.accepted.Tree == nil || current.accepted.Validation.Status != checker.StatusComplete || current.accepted.Validation.HasErrors() {
		return
	}
	for _, finding := range current.accepted.Validation.Findings {
		if finding.Code != "W903" {
			continue
		}
		current.result.Checks = append(current.result.Checks, Check{
			Name: "heuristic.duplicate", Class: Heuristic, Status: Warning,
			Path: pathPointer(finding.Path), Detail: detail("record description is duplicated verbatim"),
		})
	}

	inbound := recordLinks(current.accepted)
	names := make([]string, 0, len(current.accepted.Records))
	for name, record := range current.accepted.Records {
		if inbound[name]&editorialLink == 0 && !dateAddressed(record) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		record := current.accepted.Records[name]
		message := "No editorial link from another document."
		// In a conforming snapshot the parent catalog lists every direct
		// record exactly when its mode is all. Pinning is independent.
		parent := current.accepted.Maps[path.Join(path.Dir(name), "README.md")]
		if parent != nil && parent.Catalog == string(documentprofile.CatalogAll) {
			message += " Listed in the generated catalog."
		}
		if record.Pinned {
			message += " Pinned."
		}
		if inbound[name]&routineLink != 0 {
			message += " Referenced by a routine."
		}
		if inbound[name]&selfLink != 0 {
			message += " Contains a self-link."
		}
		current.result.Checks = append(current.result.Checks, Check{
			Name: "heuristic.orphan", Class: Heuristic, Status: Warning,
			Path: pathPointer(name), Detail: detail(message),
		})
	}
}

type linkKind uint8

const (
	editorialLink linkKind = 1 << iota
	routineLink
	selfLink
)

type inboundLinks map[string]linkKind

func recordLinks(view *checker.Snapshot) inboundLinks {
	links := make(inboundLinks, len(view.Records))
	for source, record := range view.Records {
		links.collect(source, record.Markdown, editorialLink)
		for _, occurrence := range documentprofile.YAMLWikilinks(record.Frontmatter) {
			if occurrence.Err == nil {
				links.add(source, occurrence.Link.RecordPath(), editorialLink)
			}
		}
	}
	for source, directoryMap := range view.Maps {
		links.collect(source, mapProse(directoryMap), editorialLink)
	}
	for source, schema := range view.Schemas {
		links.collect(source, schema.Markdown, editorialLink)
	}
	// The checker retains the routine inventory but not its Markdown ASTs.
	// Use only the accepted bytes and the same declaration/support split.
	for source, file := range view.Tree.Files {
		switch file.Role {
		case snapshot.RoleRoutine:
			if declaration, err := documentprofile.Parse(file.Data); err == nil {
				links.collect(source, declaration.Markdown, routineLink)
			}
		case snapshot.RoleRoutineMarkdown:
			links.collect(source, markdownprofile.Parse(file.Data), routineLink)
		}
	}
	return links
}

// Keep the marker lines and parse the prose as one document. Reference
// definitions and their uses may sit on opposite sides of either region.
func mapProse(directoryMap *checker.Map) markdownprofile.Document {
	var prose []byte
	for _, detection := range []documentprofile.CatalogDetection{
		documentprofile.DetectCatalog(directoryMap.Body),
		documentprofile.DetectRoutineListing(directoryMap.Body),
	} {
		region, ok := detection.Region()
		if !ok || region.Entries.Start == region.Entries.End {
			continue
		}
		if prose == nil {
			prose = bytes.Clone(directoryMap.Body)
		}
		for i := region.Entries.Start; i < region.Entries.End; i++ {
			if prose[i] != '\n' {
				prose[i] = ' '
			}
		}
	}
	if prose == nil {
		return directoryMap.Markdown
	}
	return markdownprofile.Parse(prose)
}

func (links inboundLinks) collect(source string, document markdownprofile.Document, kind linkKind) {
	for _, occurrence := range document.Wikilinks {
		link, err := documentprofile.ParseWikilink(occurrence.Raw)
		if err == nil {
			links.add(source, link.RecordPath(), kind)
		}
	}
	for _, link := range document.Links {
		if target, ok := markdownRecordTarget(source, link.Destination); ok {
			links.add(source, target, kind)
		}
	}
}

func (links inboundLinks) add(source, target string, kind linkKind) {
	if source == target {
		kind = selfLink
	}
	links[target] |= kind
}

// Match the daily, ISO weekly and monthly addressing conventions only when
// the record's own dates corroborate its name, regardless of catalog mode.
func dateAddressed(record *checker.Record) bool {
	stem := strings.TrimSuffix(path.Base(record.Path), ".md")
	if date, ok := record.Frontmatter.Lookup("date"); ok && date.String == stem {
		_, err := time.Parse(time.DateOnly, stem)
		return err == nil
	}
	start, hasStart := record.Frontmatter.Lookup("period_start")
	end, hasEnd := record.Frontmatter.Lookup("period_end")
	if !hasStart || !hasEnd {
		return false
	}
	first, err := time.Parse(time.DateOnly, start.String)
	if err != nil {
		return false
	}
	if first.Day() == 1 && stem == first.Format("2006-01") {
		return end.String == first.AddDate(0, 1, -1).Format(time.DateOnly)
	}
	year, week := first.ISOWeek()
	return first.Weekday() == time.Monday && stem == fmt.Sprintf("%04d-w%02d", year, week) &&
		end.String == first.AddDate(0, 0, 6).Format(time.DateOnly)
}

// markdownRecordTarget intentionally recognizes only unambiguous local
// Markdown record destinations. An empty path refers to the source even
// when followed by a query or fragment.
func markdownRecordTarget(source, destination string) (string, bool) {
	if marker := strings.IndexAny(destination, "?#"); marker >= 0 {
		destination = destination[:marker]
	}
	if destination == "" {
		return source, true
	}
	if strings.Contains(destination, "\\") || strings.HasPrefix(destination, "/") || hasURIScheme(destination) || strings.HasSuffix(destination, "/") {
		return "", false
	}
	target := path.Clean(path.Join(path.Dir(source), destination))
	if target == "." || target == ".." || strings.HasPrefix(target, "../") || !strings.HasSuffix(target, ".md") {
		return "", false
	}
	return target, true
}

func hasURIScheme(value string) bool {
	if value == "" || !asciiLetter(value[0]) {
		return false
	}
	for index := 1; index < len(value); index++ {
		character := value[index]
		if character == ':' {
			return true
		}
		if !asciiLetter(character) && (character < '0' || character > '9') && character != '+' && character != '.' && character != '-' {
			return false
		}
	}
	return false
}

func asciiLetter(value byte) bool {
	return value >= 'A' && value <= 'Z' || value >= 'a' && value <= 'z'
}
