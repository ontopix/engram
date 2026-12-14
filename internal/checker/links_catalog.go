package checker

import (
	"bytes"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/ontopix/engram/internal/documentprofile"
	"github.com/ontopix/engram/internal/markdownprofile"
	"github.com/ontopix/engram/internal/snapshot"
	"github.com/ontopix/engram/internal/typeref"
)

// E503 needs only targets that do not resolve to candidate records. Collect
// them during snapshot validation so both checks use the same occurrences.
// A known violation and an unknown requirement can coexist at one path.
type inboundLinks struct {
	incomplete bool // some source could contain a link to any removed path
	missing    map[string]missingTarget
}

type missingTarget struct {
	required bool
	unknown  bool
}

func (links *inboundLinks) add(target string, requirementKnown bool) {
	if links.missing == nil {
		links.missing = make(map[string]missingTarget)
	}
	entry := links.missing[target]
	if requirementKnown {
		entry.required = true
	} else {
		entry.unknown = true
	}
	links.missing[target] = entry
}

func coreLinkSource(role snapshot.FileRole) bool {
	return role == snapshot.RoleRecord || role == snapshot.RoleMap || role == snapshot.RoleSchema
}

// The text decoded successfully. Exact delimiters still identify the body
// independently of YAML validity. Only records can also hide scalar links.
func (a *snapshotAnalysis) checkBodyAfterFrontmatterError(file snapshot.File) {
	sections, err := documentprofile.SplitFrontmatter(file.Data)
	if err != nil || file.Role == snapshot.RoleRecord {
		a.inbound.incomplete = true
	}
	if err == nil {
		a.checkBodyLinks(file.Path, markdownprofile.Parse(file.Data[sections.Body.Start:sections.Body.End]))
	}
}

func (a *snapshotAnalysis) checkBodyLinks(name string, document markdownprofile.Document) {
	a.checkMarkdownLinks(name, document)
	for _, occurrence := range document.Wikilinks {
		a.checkWikilink(name, occurrence.Raw)
	}
}

func (a *snapshotAnalysis) checkBodiesAndLinks() {
	for _, name := range sortedRecordNames(a.records) {
		record := a.records[name]
		definition := a.schemas[record.SchemaPath]
		if definition != nil && definition.BodyValid {
			available := make(map[string]struct{})
			for _, heading := range record.Markdown.Headings {
				if heading.Level == 2 {
					available[heading.Source] = struct{}{}
				}
			}
			for _, required := range definition.Body.RequiredSections {
				if _, exists := available[required]; !exists {
					a.findings.add("E302", name, "missing required level-2 heading")
					break
				}
			}
		}
		a.checkBodyLinks(name, record.Markdown)
		typedPointers := make(map[string]struct{})
		if definition != nil && definition.SchemaValid {
			for _, occurrence := range definition.Validator.ExtractLinks(record.Frontmatter.JSONValue()) {
				typedPointers[occurrence.InstanceLocation] = struct{}{}
				a.checkTypedLink(name, occurrence.Value, occurrence.Field.Types, occurrence.Field.MustExist)
			}
		}
		for _, occurrence := range documentprofile.YAMLWikilinks(record.Frontmatter) {
			if _, typed := typedPointers[occurrence.Pointer]; typed {
				continue
			}
			if occurrence.Err != nil {
				a.findings.add("E403", name, occurrence.Err.Error())
				continue
			}
			// Without the selected schema, this scalar could be optional.
			a.resolveWikilink(name, occurrence.Link, definition != nil && definition.SchemaValid)
		}
	}
	for name, directoryMap := range a.maps {
		a.checkBodyLinks(name, directoryMap.Markdown)
	}
	for name, definition := range a.schemas {
		a.checkBodyLinks(name, definition.Markdown)
	}
	// Routine Markdown is validated as a record body is (annex-routines §7).
	// A wikilink resolves to a record only, so a routine file is never a
	// target; opaque support files have no entry here and are never read.
	routineEntries := a.routineEntries()
	for name, document := range a.routineMarkdown {
		a.checkRoutineMarkdownLinks(name, document, routineEntries)
		for _, occurrence := range document.Wikilinks {
			a.checkWikilink(name, occurrence.Raw)
		}
	}
}

func (a *snapshotAnalysis) checkTypedLink(sourcePath, value string, allowedTypes []string, mustExist bool) {
	link, recognized, err := documentprofile.ParseScalarWikilink(value)
	if !recognized || err != nil {
		detail := "typed link value is not one complete wikilink"
		if err != nil {
			detail = err.Error()
		}
		a.findings.add("E403", sourcePath, detail)
		return
	}
	target := link.RecordPath()
	file, exists := a.tree.Files[target]
	if mustExist && (!exists || file.Role != snapshot.RoleRecord) {
		a.inbound.add(target, true)
	}
	if !exists {
		if _, boundaryExists := a.tree.Boundaries[target]; boundaryExists || containsString(a.tree.Directories, target) {
			a.findings.add("E401", sourcePath, "typed-link target is not a record")
			return
		}
		if mustExist {
			a.findings.add("E401", sourcePath, "required typed-link target is absent")
		}
		return
	}
	if file.Role != snapshot.RoleRecord {
		a.findings.add("E401", sourcePath, "typed-link target is not a record")
		return
	}
	targetRecord := a.records[target]
	if targetRecord == nil || targetRecord.Type == "" {
		return
	}
	for _, allowed := range allowedTypes {
		if typeref.Matches(allowed, targetRecord.Type) {
			return
		}
	}
	a.findings.add("E402", sourcePath, "typed-link target type is not admitted")
}

func (a *snapshotAnalysis) checkWikilink(sourcePath, raw string) {
	link, err := documentprofile.ParseWikilink(raw)
	if err != nil {
		a.findings.add("E403", sourcePath, err.Error())
		return
	}
	a.resolveWikilink(sourcePath, link, true)
}

func (a *snapshotAnalysis) resolveWikilink(sourcePath string, link documentprofile.Wikilink, requirementKnown bool) {
	target := link.RecordPath()
	if file, exists := a.tree.Files[target]; exists && file.Role == snapshot.RoleRecord {
		return
	}
	if coreLinkSource(a.tree.Files[sourcePath].Role) {
		a.inbound.add(target, requirementKnown)
	}
	if _, present := a.tree.Boundaries[target]; requirementKnown || present {
		a.findings.add("E401", sourcePath, "wikilink target is not an existing record")
	}
}

func (a *snapshotAnalysis) checkMarkdownLinks(sourcePath string, document markdownprofile.Document) {
	for _, link := range document.Links {
		target, directoryOnly, external, valid := resolveMarkdownDestination(sourcePath, link.Destination)
		if external {
			continue
		}
		if !valid {
			a.findings.add("E403", sourcePath, "invalid local Markdown destination")
			continue
		}
		if target == sourcePath {
			continue
		}
		a.checkContentDestination(sourcePath, target, directoryOnly)
	}
}

// checkContentDestination applies the existence half of core §7.3 to a local
// destination whose form is already valid.
func (a *snapshotAnalysis) checkContentDestination(sourcePath, target string, directoryOnly bool) {
	if directoryOnly {
		if !containsString(a.tree.Directories, target) {
			a.findings.add("E404", sourcePath, "local directory destination does not exist")
		}
		return
	}
	if _, exists := a.tree.Boundaries[target]; !exists && !containsString(a.tree.Directories, target) {
		a.findings.add("E404", sourcePath, "local Markdown destination does not exist")
	}
}

// routineEntries returns the admitted directories of every routine tree. Its
// files are the routine-role entries of the logical tree.
func (a *snapshotAnalysis) routineEntries() map[string]struct{} {
	directories := make(map[string]struct{})
	for _, routine := range a.tree.Routines {
		for _, directory := range routine.Directories {
			directories[directory] = struct{}{}
		}
	}
	return directories
}

// checkRoutineMarkdownLinks validates the local destinations of one routine
// Markdown file under annex-routines §7. A destination that resolves inside
// the document's own routine directory is checked against that routine tree.
// Any other destination follows core §7.3, under which every segment of the
// resolved path is a content-entry name: a path into another routine or any
// other `.engram` directory is therefore an invalid form.
func (a *snapshotAnalysis) checkRoutineMarkdownLinks(sourcePath string, document markdownprofile.Document, routineDirectories map[string]struct{}) {
	routineDirectory, _ := routineDirectoryOf(sourcePath)
	for _, link := range document.Links {
		target, directoryOnly, external, valid := resolveMarkdownDestination(sourcePath, link.Destination)
		if external {
			continue
		}
		if !valid {
			a.findings.add("E403", sourcePath, "invalid local Markdown destination")
			continue
		}
		if target == sourcePath {
			continue
		}
		// "Below" is strict: the routine directory itself is a path inside
		// `.engram`, which core §7.3 never admits as a destination.
		if routineDirectory != "" && target != routineDirectory && inScope(routineDirectory, target) {
			// As for content, a present boundary satisfies existence even
			// when traversal pruned it: its own finding is the causal one.
			_, isDirectory := routineDirectories[target]
			_, present := a.tree.Boundaries[target]
			if directoryOnly && !isDirectory || !directoryOnly && !present {
				a.findings.add("E404", sourcePath, "local Markdown destination does not exist in this routine directory")
			}
			continue
		}
		if !contentLogicalPath(target) {
			a.findings.add("E403", sourcePath, "local Markdown destination leaves this routine directory for another configuration path")
			continue
		}
		a.checkContentDestination(sourcePath, target, directoryOnly)
	}
}

// contentLogicalPath reports whether every segment of a resolved path is a
// content-entry name, so the path cannot name anything inside `.engram`.
func contentLogicalPath(target string) bool {
	if target == "." {
		return true
	}
	for _, segment := range strings.Split(target, "/") {
		if !validDestinationName(segment) {
			return false
		}
	}
	return true
}

func resolveMarkdownDestination(sourcePath, destination string) (target string, directoryOnly, external, valid bool) {
	if hasScheme(destination) {
		return "", false, true, true
	}
	pathPart := destination
	if index := strings.IndexAny(pathPart, "?#"); index >= 0 {
		pathPart = pathPart[:index]
	}
	if pathPart == "" {
		return sourcePath, false, false, true
	}
	if strings.HasPrefix(pathPart, "/") || strings.Contains(pathPart, "\\") {
		return "", false, false, false
	}
	directoryOnly = strings.HasSuffix(pathPart, "/")
	segments := strings.Split(pathPart, "/")
	base := path.Dir(sourcePath)
	stack := []string{}
	if base != "." {
		stack = strings.Split(base, "/")
	}
	for index, segment := range segments {
		if segment == "" {
			if index == len(segments)-1 && directoryOnly {
				continue
			}
			return "", false, false, false
		}
		switch segment {
		case ".":
			continue
		case "..":
			if len(stack) == 0 {
				return "", false, false, false
			}
			stack = stack[:len(stack)-1]
		default:
			if segment != "README.md" && !validDestinationName(segment) {
				return "", false, false, false
			}
			stack = append(stack, segment)
		}
	}
	if len(stack) == 0 {
		return ".", directoryOnly, false, true
	}
	return strings.Join(stack, "/"), directoryOnly, false, true
}

func validDestinationName(name string) bool {
	return snapshot.ValidContentName(name)
}

func hasScheme(value string) bool {
	if value == "" || (value[0] < 'A' || value[0] > 'Z') && (value[0] < 'a' || value[0] > 'z') {
		return false
	}
	for index := 1; index < len(value); index++ {
		character := value[index]
		if character == ':' {
			return true
		}
		if (character < 'A' || character > 'Z') && (character < 'a' || character > 'z') && (character < '0' || character > '9') && character != '+' && character != '.' && character != '-' {
			return false
		}
	}
	return false
}

func (a *snapshotAnalysis) checkCatalogs() {
	for _, name := range sortedMapNames(a.maps) {
		directoryMap := a.maps[name]
		mode := documentprofile.CatalogMode(directoryMap.Catalog)
		if !documentprofile.ValidCatalogMode(mode) {
			continue
		}
		detection := documentprofile.DetectCatalog(directoryMap.Body)
		if !detection.ValidForMode(mode) {
			a.findings.add("E405", name, "catalog marker shape does not match catalog mode")
			continue
		}
		if mode == documentprofile.CatalogNone {
			continue
		}
		if a.hasIssue("E107", path.Dir(name)) {
			continue
		}
		generated, err := generateCatalog(directoryMap, a.tree, a.maps, a.records)
		if err != nil {
			continue
		}
		if !detection.RegionMatches(directoryMap.Body, generated) {
			a.findings.add("E405", name, "catalog region differs from exact regeneration")
		}
	}
}

// GenerateCatalog derives one region from the snapshot's direct children.
// Callers editing a candidate must still check the complete resulting snapshot
// and transition. A generated region alone cannot establish their validity.
func (s *Snapshot) GenerateCatalog(name string) ([]byte, error) {
	if s == nil || s.Tree == nil || s.Maps[name] == nil {
		return nil, fmt.Errorf("missing directory map %q", name)
	}
	return generateCatalog(s.Maps[name], s.Tree, s.Maps, s.Records)
}

func generateCatalog(m *Map, tree *snapshot.Tree, maps map[string]*Map, records map[string]*Record) ([]byte, error) {
	mode := documentprofile.CatalogMode(m.Catalog)
	directory := path.Dir(m.Path)
	var children []documentprofile.CatalogDirectory
	for _, child := range tree.Directories {
		if child == "." || path.Dir(child) != directory {
			continue
		}
		childMap := maps[joinLogical(child, "README.md")]
		if childMap == nil || childMap.Description == nil {
			return nil, fmt.Errorf("missing catalog description for %q", child)
		}
		children = append(children, documentprofile.CatalogDirectory{Name: path.Base(child), Description: *childMap.Description})
	}
	var entries []documentprofile.CatalogRecord
	if mode == documentprofile.CatalogAll {
		for _, record := range records {
			if path.Dir(record.Path) != directory {
				continue
			}
			if record.Description == nil || !record.PinnedValid {
				return nil, fmt.Errorf("missing catalog metadata for %q", record.Path)
			}
			entries = append(entries, documentprofile.CatalogRecord{Name: path.Base(record.Path), Description: *record.Description, Pinned: record.Pinned})
		}
	}
	return documentprofile.GenerateCatalog(mode, children, entries)
}

// checkRoutineListings enforces annex-routines §8: the README of a directory
// lists its listable routines in one generated region, and carries no such
// marker when it has none. The README `catalog` value plays no part.
//
// A declaration that cannot be decoded (E108) leaves its routine's
// listability undetermined. Under the core §9.1 evaluability rule the
// conditions that depend on it are then suppressed: byte-exact regeneration
// always, and the presence rule unless another routine already decides it.
func (a *snapshotAnalysis) checkRoutineListings() {
	listable := make(map[string][]documentprofile.RoutineListingEntry)
	undetermined := make(map[string]bool)
	for _, routine := range a.routines {
		switch {
		case routine.Listable:
			listable[routine.Scope] = append(listable[routine.Scope], documentprofile.RoutineListingEntry{
				Name: routine.Name, Description: routine.Description, Cron: routine.Cron,
			})
		case routine.Undetermined:
			undetermined[routine.Scope] = true
		}
	}
	const markers = "`" + documentprofile.RoutinesOpenMarker + "` and `" + documentprofile.RoutinesCloseMarker + "`"
	for _, name := range sortedMapNames(a.maps) {
		directoryMap := a.maps[name]
		directory := path.Dir(name)
		detection := documentprofile.DetectRoutineListing(directoryMap.Body)
		entries := listable[directory]
		_, region := detection.Region()
		switch {
		case detection.HasMarkers() && !region:
			// Neither admitted shape: not one ordered region, and not absent.
			a.findings.add("E406", name, "routines markers do not form exactly one ordered region: keep one "+markers+" line pair, in that order, then regenerate the region")
		case len(entries) == 0:
			if region && !undetermined[directory] {
				a.findings.add("E406", name, "directory declares no listable routine: remove the "+markers+" lines and every line between them")
			}
		case !region:
			detail := "directory declares routines but its README has no routines region: add the " + markers + " lines, in that order, then regenerate the region"
			if !undetermined[directory] {
				detail += expectedRoutineLines(entries)
			}
			a.findings.add("E406", name, detail)
		case !undetermined[directory]:
			generated, err := documentprofile.GenerateRoutineListing(entries)
			if err != nil {
				continue
			}
			if !detection.RegionMatches(directoryMap.Body, generated) {
				a.findings.add("E406", name, "routines region differs from exact regeneration: regenerate it from the routine declarations"+expectedRoutineLines(entries))
			}
		}
	}
}

// expectedRoutineLines renders, for a diagnostic, the entry lines that exact
// regeneration places between the routines markers. The detail stays on one
// line, so each entry line is introduced by its position.
func expectedRoutineLines(entries []documentprofile.RoutineListingEntry) string {
	generated, err := documentprofile.GenerateRoutineListing(entries)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSuffix(string(generated), "\n"), "\n")
	if len(lines) < 3 {
		return ""
	}
	var detail strings.Builder
	detail.WriteString("; the exact entry lines between the markers are:")
	for index, line := range lines[1 : len(lines)-1] {
		fmt.Fprintf(&detail, " [%d] %s", index+1, line)
	}
	return detail.String()
}

func (a *snapshotAnalysis) hasIssue(code, logicalPath string) bool {
	_, exists := a.findings[[2]string{code, logicalPath}]
	return exists
}

func sortedMapNames(values map[string]*Map) []string {
	result := make([]string, 0, len(values))
	for name := range values {
		result = append(result, name)
	}
	sort.Slice(result, func(i, j int) bool { return bytes.Compare([]byte(result[i]), []byte(result[j])) < 0 })
	return result
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
