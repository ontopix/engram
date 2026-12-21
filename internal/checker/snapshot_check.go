package checker

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"path"
	"sort"
	"strings"

	"github.com/ontopix/engram/internal/documentprofile"
	"github.com/ontopix/engram/internal/markdownprofile"
	"github.com/ontopix/engram/internal/pubkeys"
	"github.com/ontopix/engram/internal/schemaprofile"
	"github.com/ontopix/engram/internal/snapshot"
	"github.com/ontopix/engram/internal/typeref"
	"github.com/ontopix/engram/internal/yamlprofile"
)

// CheckFS validates one portable filesystem snapshot.
func CheckFS(root string) (*Snapshot, error) {
	source, err := snapshot.OpenFS(root)
	if err != nil {
		return nil, err
	}
	defer source.Close()
	return CheckSource(source)
}

// CheckSource validates one already bounded portable source.
func CheckSource(source snapshot.Source) (*Snapshot, error) {
	tree, err := snapshot.Load(source)
	if err != nil {
		return nil, err
	}
	return CheckTree(tree)
}

// CheckTree validates an already projected tree. The snapshot takes
// ownership of the tree and its file data.
func CheckTree(tree *snapshot.Tree) (*Snapshot, error) {
	if tree == nil {
		return nil, fmt.Errorf("missing projected tree")
	}
	analysis := &snapshotAnalysis{
		tree:      tree,
		families:  schemaFamilies(tree),
		findings:  make(findingSet),
		validText: make(map[string]bool),
		records:   make(map[string]*Record),
		maps:      make(map[string]*Map),
		schemas:   make(map[string]*Schema),
	}
	if err := analysis.run(); err != nil {
		return nil, err
	}
	result := Result{Target: TargetSnapshot, Status: StatusComplete, Findings: analysis.findings.sorted()}
	return &Snapshot{
		Tree: tree, Validation: result, Records: analysis.records, Maps: analysis.maps, Schemas: analysis.schemas,
		Routines: analysis.sortedRoutines(), RetiredRoutines: analysis.retiredRoutines,
		families: analysis.families, inbound: analysis.inbound,
	}, nil
}

type snapshotAnalysis struct {
	inbound   inboundLinks
	families  map[string]map[string]struct{}
	tree      *snapshot.Tree
	findings  findingSet
	validText map[string]bool
	records   map[string]*Record
	maps      map[string]*Map
	schemas   map[string]*Schema
	// routines maps each traversed routine directory to its description.
	routines map[string]*Routine
	// routineMarkdown holds the parsed Markdown body of every routine Markdown
	// file whose body is available: a declaration's bytes after its
	// frontmatter, or the complete bytes of a support file ending in .md.
	routineMarkdown map[string]markdownprofile.Document
	// routineStates maps each declared execution-state name to the routine
	// declarations that declare it.
	routineStates map[string][]string
	// retiredRoutines holds the path of every retired declaration, ordered
	// by its UTF-8 bytes.
	retiredRoutines []string
}

func (a *snapshotAnalysis) run() error {
	for _, issue := range a.tree.Issues {
		a.findings.add(issue.Code, issue.Path, layoutDetail(a.tree, issue))
	}
	a.checkMapsPresent()
	a.checkAdvisoryNames()
	a.checkText()
	if err := a.checkManifest(); err != nil {
		return err
	}
	a.checkPubkeys()
	a.collectRoutines()
	a.checkRetiredRoutines()
	a.parseDocuments()
	a.checkRoutineStates()
	a.resolveRoutines()
	a.compileSchemas()
	a.checkShadowing()
	a.resolveRecords()
	a.checkNoteBaseline()
	a.checkDuplicateDescriptions()
	a.checkBodiesAndLinks()
	a.checkCatalogs()
	a.checkRoutineListings()
	return nil
}

// Only the traversal can reject a boundary. Content findings leave the
// byte-exact files available for changesets and preparation.
func (a *snapshotAnalysis) checkPubkeys() {
	files := make(map[string][]byte)
	for name, file := range a.tree.Files {
		if file.Role == snapshot.RolePubkey {
			files[name] = file.Data
		}
	}
	if len(files) == 0 {
		return
	}
	_, diagnostics := pubkeys.BuildWithDiagnostics(files)
	for _, diagnostic := range diagnostics {
		a.findings.add("E111", diagnostic.Path, diagnostic.Err.Error())
	}
}

func (a *snapshotAnalysis) checkMapsPresent() {
	for _, directory := range a.tree.Directories {
		readme := joinLogical(directory, "README.md")
		file, ok := a.tree.Files[readme]
		if !ok || file.Role != snapshot.RoleMap {
			a.findings.add("E101", readme, "directory has no regular README.md")
		}
	}
}

func (a *snapshotAnalysis) checkAdvisoryNames() {
	for _, directory := range a.tree.Directories {
		if directory == "." {
			continue
		}
		name := path.Base(directory)
		if !advisorySlug(name) {
			a.findings.add("W901", directory, "directory name is outside the advisory ASCII form")
		}
	}
	for name, file := range a.tree.Files {
		if file.Role != snapshot.RoleRecord && file.Role != snapshot.RoleAsset {
			continue
		}
		if !advisoryFilename(path.Base(name)) {
			a.findings.add("W901", name, "filename is outside the advisory ASCII form")
		}
	}
}

func (a *snapshotAnalysis) checkText() {
	for name, file := range a.tree.Files {
		// Public key declarations have their own exact byte grammar.
		// The other excluded files are opaque.
		switch file.Role {
		case snapshot.RoleAsset, snapshot.RoleRoutineSupport, snapshot.RoleRetiredRoutine, snapshot.RolePubkey:
			continue
		}
		if err := documentprofile.ValidateText(file.Data); err != nil {
			a.findings.add("E108", name, err.Error())
			continue
		}
		a.validText[name] = true
		if file.Role == snapshot.RoleHook && !validInterpreterLine(file.Data) {
			a.findings.add("E308", name, "invalid preparation-hook interpreter line")
		}
	}
}

func (a *snapshotAnalysis) checkManifest() error {
	const manifestPath = ".engram/root.yaml"
	file, exists := a.tree.Files[manifestPath]
	if !exists || file.Role != snapshot.RoleRootManifest {
		a.findings.add("E105", manifestPath, "root manifest is missing or not a regular file")
		return nil
	}
	if !a.validText[manifestPath] {
		return nil
	}
	document, err := yamlprofile.Parse(file.Data)
	if err != nil {
		a.findings.add("E105", manifestPath, err.Error())
		return nil
	}
	version, ok := document.Root.Lookup("engram")
	if !ok || version.Kind != yamlprofile.NumberKind || !version.Number.IsPositiveInteger() {
		a.findings.add("E105", manifestPath, "engram must be a positive integer")
		return nil
	}
	if version.Number.CmpInt64(1) != 0 {
		return &CapabilityError{Message: fmt.Sprintf("unsupported engram major %s", version.Number)}
	}
	return nil
}

func (a *snapshotAnalysis) parseDocuments() {
	for _, name := range sortedFileNames(a.tree.Files) {
		file := a.tree.Files[name]
		if !a.validText[name] {
			if coreLinkSource(file.Role) {
				a.inbound.incomplete = true
			}
			continue
		}
		switch file.Role {
		case snapshot.RoleMap:
			a.parseMap(file)
		case snapshot.RoleRecord:
			a.parseRecord(file)
		case snapshot.RoleSchema:
			a.parseSchema(file)
		case snapshot.RoleRoutine:
			a.parseRoutine(file)
		case snapshot.RoleRoutineMarkdown:
			a.parseRoutineSupport(file)
		}
	}
}

// collectRoutines registers every traversed routine directory before any
// declaration is read, so a directory without a usable declaration is still
// reported as present.
func (a *snapshotAnalysis) collectRoutines() {
	a.routines = make(map[string]*Routine, len(a.tree.Routines))
	for _, routine := range a.tree.Routines {
		a.routines[routine.Path] = &Routine{
			Path:        routine.Path,
			Declaration: joinLogical(routine.Path, snapshot.RoutineDeclarationName),
			Scope:       routineScope(routine.Path),
		}
	}
}

func (a *snapshotAnalysis) parseRoutine(file snapshot.File) {
	directory := path.Dir(file.Path)
	declaration, err := parseRoutineDeclaration(file.Data, path.Base(directory))
	if err != nil {
		a.findings.add("E309", file.Path, err.Error())
	}
	if declaration.Document != nil {
		a.addRoutineMarkdown(file.Path, declaration.Document.Markdown)
	}
	if routine := a.routines[directory]; routine != nil && err == nil {
		routine.Name, routine.Description, routine.Cron = declaration.Name, declaration.Description, declaration.Cron
		if declaration.State != "" {
			routine.State = stringPointer(declaration.State)
		}
		// Provisional: resolveRoutines withdraws it for a layout violation or
		// a state name that another declaration also declares.
		routine.Listable = true
	}
	if declaration.State == "" {
		return
	}
	if a.routineStates == nil {
		a.routineStates = make(map[string][]string)
	}
	a.routineStates[declaration.State] = append(a.routineStates[declaration.State], file.Path)
}

// parseRoutineSupport reads one support file ending in .md. It has no
// frontmatter: its complete bytes are its Markdown body.
func (a *snapshotAnalysis) parseRoutineSupport(file snapshot.File) {
	a.addRoutineMarkdown(file.Path, markdownprofile.Parse(file.Data))
}

// checkRetiredRoutines reports every retired declaration with the advisory
// W905 and records its path. A retired declaration is not a routine: its
// bytes are never read here or anywhere else in validation, so no finding
// can depend on them.
func (a *snapshotAnalysis) checkRetiredRoutines() {
	a.retiredRoutines = []string{}
	for _, name := range sortedFileNames(a.tree.Files) {
		if a.tree.Files[name].Role != snapshot.RoleRetiredRoutine {
			continue
		}
		slug := strings.TrimSuffix(path.Base(name), ".md")
		a.findings.add("W905", name, fmt.Sprintf("retired single-file routine declaration, ignored: move it to %s/%s with engram: %s, name: %s, and a description", slug, snapshot.RoutineDeclarationName, routineFormat, slug))
		a.retiredRoutines = append(a.retiredRoutines, name)
	}
}

func (a *snapshotAnalysis) addRoutineMarkdown(name string, document markdownprofile.Document) {
	if a.routineMarkdown == nil {
		a.routineMarkdown = make(map[string]markdownprofile.Document)
	}
	a.routineMarkdown[name] = document
}

// checkRoutineStates enforces annex-routines §3: one snapshot declares each
// execution-state name at most once. Every declaration of a repeated name is
// reported, so the result does not depend on traversal order.
func (a *snapshotAnalysis) checkRoutineStates() {
	for _, declarations := range a.routineStates {
		if len(declarations) < 2 {
			continue
		}
		for _, name := range declarations {
			a.findings.add("E309", name, "routine state name is declared more than once")
		}
	}
}

// resolveRoutines settles which routines are listable under annex-routines
// §8: the directory satisfies the layout rules and the declaration produced
// no E309, including the snapshot-wide state-name rule.
func (a *snapshotAnalysis) resolveRoutines() {
	for _, traversed := range a.tree.Routines {
		routine := a.routines[traversed.Path]
		if routine == nil {
			continue
		}
		if !routine.Listable {
			routine.Undetermined = traversed.LayoutValid && !a.validText[routine.Declaration]
			continue
		}
		if !traversed.LayoutValid || a.hasIssue("E309", routine.Declaration) {
			routine.Listable = false
			routine.Name, routine.Description, routine.Cron, routine.State = "", "", "", nil
		}
	}
}

func (a *snapshotAnalysis) sortedRoutines() []*Routine {
	result := make([]*Routine, 0, len(a.routines))
	for _, routine := range a.routines {
		result = append(result, routine)
	}
	sort.Slice(result, func(i, j int) bool { return bytes.Compare([]byte(result[i].Path), []byte(result[j].Path)) < 0 })
	return result
}

// routineScope returns the content directory <D> of a routine directory
// `<D>/.engram/routines/<slug>`.
func routineScope(routineDirectory string) string {
	return path.Dir(path.Dir(path.Dir(routineDirectory)))
}

// routineDirectoryOf returns the routine directory that contains logicalPath.
// Content-entry and routine-entry names never begin with a dot, so the first
// `.engram` segment is the one that holds the `routines` tree.
func routineDirectoryOf(logicalPath string) (string, bool) {
	segments := strings.Split(logicalPath, "/")
	for index, segment := range segments {
		if segment != ".engram" {
			continue
		}
		if index+2 >= len(segments) || segments[index+1] != "routines" {
			return "", false
		}
		return strings.Join(segments[:index+3], "/"), true
	}
	return "", false
}

// layoutDetail explains a traversal finding without changing its identity.
func layoutDetail(tree *snapshot.Tree, issue snapshot.Issue) string {
	if issue.Code == "E111" {
		if tree.Boundaries[issue.Path] != snapshot.KindDirectory {
			return "pubkeys boundary is not a real directory"
		}
		return "pubkeys admits only direct regular files named <name>.pub with <name> matching [a-z0-9][a-z0-9_-]{0,62}"
	}
	if issue.Code != "E309" {
		return ""
	}
	if path.Base(issue.Path) != "routines" || path.Base(path.Dir(issue.Path)) != ".engram" {
		for _, routine := range tree.Routines {
			if routine.Path == issue.Path && !routine.Declared {
				return "routine directory has no regular ROUTINE.md declaration directly inside it"
			}
		}
		return "routine directory contains an entry that is not admitted: every entry below it must be a regular file or real directory whose name follows the content-entry name rules, does not begin with a dot, and is unique under case folding"
	}
	if tree.Boundaries[issue.Path] != snapshot.KindDirectory {
		return "routines boundary is not a real directory"
	}
	names := make([]string, 0)
	for boundary := range tree.Boundaries {
		if path.Dir(boundary) == issue.Path {
			names = append(names, path.Base(boundary))
		}
	}
	sort.Slice(names, func(i, j int) bool { return bytes.Compare([]byte(names[i]), []byte(names[j])) < 0 })
	for _, name := range names {
		kind := tree.Boundaries[joinLogical(issue.Path, name)]
		// A validly named symbolic link is reported by its own E103, not by
		// this finding.
		switch {
		case snapshot.ValidTypeSlug(name):
			if kind == snapshot.KindDirectory || kind == snapshot.KindSymlink {
				continue
			}
			return fmt.Sprintf("entry %q is not a real directory: a routine is a directory named by a slug of [a-z0-9-] that holds %s", name, snapshot.RoutineDeclarationName)
		case snapshot.RetiredRoutineName(name):
			if kind == snapshot.KindRegular || kind == snapshot.KindSymlink {
				continue
			}
			return fmt.Sprintf("entry %q is not a regular file: a name of the form <slug>.md is admitted only for a retired single-file declaration", name)
		}
		return fmt.Sprintf("entry %q is not admitted: every entry must be a routine directory named by a slug of [a-z0-9-] that holds %s, or a retired single-file declaration named <slug>.md", name, snapshot.RoutineDeclarationName)
	}
	return "routines directory contains an entry that is not admitted"
}

func (a *snapshotAnalysis) parseMap(file snapshot.File) {
	document, err := documentprofile.Parse(file.Data)
	if err != nil {
		a.findings.add("E209", file.Path, err.Error())
		a.checkBodyAfterFrontmatterError(file)
		return
	}
	result := &Map{Path: file.Path, Frontmatter: document.YAML.Root, Body: append([]byte(nil), document.BodyBytes()...), Markdown: document.Markdown, Catalog: string(documentprofile.CatalogAll)}
	if description, err := documentprofile.Description(document.YAML.Root); err != nil {
		a.findings.add("E206", file.Path, err.Error())
	} else {
		result.Description = stringPointer(description)
	}
	if mode, err := documentprofile.CatalogModeFrom(document.YAML.Root); err != nil {
		a.findings.add("E207", file.Path, err.Error())
		result.Catalog = ""
	} else {
		result.Catalog = string(mode)
	}
	a.maps[file.Path] = result
}

func (a *snapshotAnalysis) parseRecord(file snapshot.File) {
	document, err := documentprofile.Parse(file.Data)
	if err != nil {
		a.findings.add("E201", file.Path, err.Error())
		a.checkBodyAfterFrontmatterError(file)
		return
	}
	record := &Record{
		Path:        file.Path,
		Bytes:       append([]byte(nil), file.Data...),
		Frontmatter: document.YAML.Root,
		Body:        append([]byte(nil), document.BodyBytes()...),
		Markdown:    document.Markdown,
		PinnedValid: true,
	}
	if value, err := documentprofile.RequiredString(document.YAML.Root, "type"); err != nil {
		a.findings.add("E202", file.Path, err.Error())
	} else if !typeref.Valid(value) {
		a.findings.add("E203", file.Path, "type must be an exact name@vN reference")
	} else {
		record.Type = value
		ref, _ := typeref.Parse(value)
		record.LogicalType, record.SchemaVersion = ref.Name, ref.Version
	}
	if description, err := documentprofile.Description(document.YAML.Root); err != nil {
		a.findings.add("E204", file.Path, err.Error())
	} else {
		record.Description = stringPointer(description)
	}
	if pinned, _, err := documentprofile.Pinned(document.YAML.Root); err != nil {
		a.findings.add("E208", file.Path, err.Error())
		record.PinnedValid = false
	} else {
		record.Pinned = pinned
	}
	for _, member := range document.YAML.Root.Mapping {
		if strings.HasPrefix(member.Key, "engram-") {
			a.findings.add("E205", file.Path, "reserved record-frontmatter key")
			break
		}
	}
	a.records[file.Path] = record
}

func (a *snapshotAnalysis) parseSchema(file snapshot.File) {
	document, err := documentprofile.Parse(file.Data)
	if err != nil {
		a.findings.add("E303", file.Path, err.Error())
		a.checkBodyAfterFrontmatterError(file)
		return
	}
	definition := &Schema{
		Path:          file.Path,
		Scope:         schemaScope(file.Path),
		BodyValid:     true,
		PolicyValid:   true,
		Documentation: append([]byte(nil), document.BodyBytes()...),
		Markdown:      document.Markdown,
	}
	root := document.YAML.Root
	valid := true
	allowed := map[string]struct{}{"type": {}, "version": {}, "description": {}, "schema": {}, "body": {}, "policy": {}}
	if unknownKeys(root, allowed) {
		a.findings.add("E303", file.Path, "unknown schema-file frontmatter key")
		valid = false
	}
	fileRef, _ := typeref.Filename(path.Base(file.Path))
	typeName, err := documentprofile.SchemaType(root)
	if err != nil || typeName != fileRef.Name {
		a.findings.add("E303", file.Path, "invalid or mismatched schema type")
		valid = false
	} else {
		definition.Type = typeName
	}
	version, exists := root.Lookup("version")
	if !exists || version.Kind != yamlprofile.NumberKind || !version.Number.IsPositiveInteger() {
		a.findings.add("E303", file.Path, "schema version must be a positive integer")
		valid = false
	} else {
		definition.Version = version.Number
		filenameVersion, _ := yamlprofile.Parse([]byte("version: " + fileRef.Version + "\n"))
		expected, _ := filenameVersion.Root.Lookup("version")
		if version.Number.Cmp(expected.Number) != 0 {
			a.findings.add("E303", file.Path, "schema version differs from filename")
			valid = false
		}
	}
	if description, err := documentprofile.Description(root); err != nil {
		a.findings.add("E303", file.Path, err.Error())
		valid = false
	} else {
		definition.Description = description
	}
	schemaNode, exists := root.Lookup("schema")
	if !exists || schemaNode.Kind != yamlprofile.MappingKind {
		a.findings.add("E303", file.Path, "schema field must be a mapping")
		valid = false
	} else {
		definition.RawSchema, _ = schemaNode.JSONValue().(map[string]any)
		properties, _ := definition.RawSchema["properties"].(map[string]any)
		if !mapExactly(properties["type"], map[string]any{"const": fileRef.String()}) {
			a.findings.add("E303", file.Path, "schema requires exact direct type constant matching filename")
			valid = false
		}
	}
	if bodyNode, exists := root.Lookup("body"); exists {
		definition.RawBody = bodyNode.JSONValue()
		body, ok := parseBodyRequirements(bodyNode)
		if !ok {
			a.findings.add("E303", file.Path, "invalid body requirements")
			definition.BodyValid = false
			valid = false
		} else {
			definition.Body = body
		}
	}
	if policyNode, exists := root.Lookup("policy"); exists {
		definition.RawPolicy = policyNode.JSONValue()
		policy, ok := parsePolicy(policyNode)
		if !ok {
			a.findings.add("E303", file.Path, "invalid policy mapping")
			definition.PolicyValid = false
			valid = false
		} else {
			definition.Policy = policy
			if policy.Immutable && policy.AppendOnly {
				a.findings.add("E306", file.Path, "immutable and append-only are mutually exclusive")
			}
		}
	} else {
		definition.Policy = Policy{Available: true}
	}
	definition.Valid = valid
	a.schemas[file.Path] = definition
}

func (a *snapshotAnalysis) compileSchemas() {
	for _, name := range sortedSchemaNames(a.schemas) {
		definition := a.schemas[name]
		if definition.RawSchema == nil {
			continue
		}
		compiled, err := schemaprofile.Compile(definition.RawSchema)
		if err != nil {
			a.findings.add("E303", name, err.Error())
			continue
		}
		definition.Validator = compiled
		definition.SchemaValid = true
		if compiled.HasE305() {
			a.findings.add("E305", name, "closed top-level schema omits a universal property")
		}
		if compiled.HasVendorAnnotations() {
			definition.Vendor = true
			a.findings.add("W904", name, "schema contains a vendor annotation")
		}
	}
}

func (a *snapshotAnalysis) checkShadowing() {
	for name := range a.tree.Boundaries {
		ref, ok := typeref.Filename(path.Base(name))
		if !ok || path.Base(path.Dir(name)) != "schemas" || path.Base(path.Dir(path.Dir(name))) != ".engram" {
			continue
		}
		scope := schemaScope(name)
		if scope == "." {
			continue
		}
		for ancestor := parentScope(scope); ; ancestor = parentScope(ancestor) {
			if _, exists := a.families[joinScope(ancestor, ".engram/schemas")][ref.Name]; exists {
				a.findings.add("E304", name, "schema family shadows an ancestor family")
				break
			}
			if ancestor == "." {
				break
			}
		}
	}
}

func (a *snapshotAnalysis) resolveRecords() {
	for _, name := range sortedRecordNames(a.records) {
		record := a.records[name]
		if record.Type == "" {
			continue
		}
		selected, family, available := resolveSchemaPath(a.tree, a.families, path.Dir(name), record.Type)
		definition, found := a.schemas[selected]
		_, boundary := a.tree.Boundaries[selected]
		if !boundary && available {
			code := "E203"
			if family {
				code = "E310"
			}
			a.findings.add(code, name, "type resolves to no exact schema revision")
			continue
		}
		if !available || !found || definition == nil {
			continue
		}
		record.SchemaPath = definition.Path
		if definition.PolicyValid {
			record.Policy = definition.Policy
		}
		if definition.SchemaValid {
			if err := definition.Validator.Validate(record.Frontmatter.JSONValue()); err != nil {
				a.findings.add("E301", name, err.Error())
			}
		}
	}
}

func (a *snapshotAnalysis) checkNoteBaseline() {
	const notePath = ".engram/schemas/note@v1.md"
	if definition, exists := a.schemas[notePath]; !exists || !definition.SchemaValid || !noteBaseline(definition) {
		a.findings.add("E307", notePath, "root note baseline unavailable")
	}
	for name, definition := range a.schemas {
		ref, _ := typeref.Filename(path.Base(name))
		if ref.Name == "note" && (!definition.SchemaValid || !noteBaseline(definition)) {
			a.findings.add("E307", name, "note revision violates baseline normal form")
		}
	}
}

func (a *snapshotAnalysis) checkDuplicateDescriptions() {
	groups := make(map[string][]string)
	for name, record := range a.records {
		if value, ok := stringField(record.Frontmatter, "description"); ok {
			groups[value] = append(groups[value], name)
		}
	}
	for _, names := range groups {
		if len(names) < 2 {
			continue
		}
		for _, name := range names {
			a.findings.add("W903", name, "description is duplicated verbatim")
		}
	}
}

func parseBodyRequirements(node *yamlprofile.Node) (BodyRequirements, bool) {
	if node.Kind != yamlprofile.MappingKind || unknownKeys(node, map[string]struct{}{"required-sections": {}}) {
		return BodyRequirements{}, false
	}
	value, exists := node.Lookup("required-sections")
	if !exists {
		return BodyRequirements{}, true
	}
	if value.Kind != yamlprofile.SequenceKind {
		return BodyRequirements{}, false
	}
	result := BodyRequirements{RequiredSections: make([]string, 0, len(value.Sequence))}
	for _, section := range value.Sequence {
		if section.Kind != yamlprofile.StringKind || section.String == "" || strings.HasPrefix(section.String, " ") || strings.HasSuffix(section.String, " ") || strings.HasPrefix(section.String, "\t") || strings.HasSuffix(section.String, "\t") || strings.ContainsAny(section.String, "\r\n") {
			return BodyRequirements{}, false
		}
		result.RequiredSections = append(result.RequiredSections, section.String)
	}
	return result, true
}

func parsePolicy(node *yamlprofile.Node) (Policy, bool) {
	if node.Kind != yamlprofile.MappingKind || unknownKeys(node, map[string]struct{}{"immutable": {}, "append-only": {}}) {
		return Policy{}, false
	}
	result := Policy{Available: true}
	for _, member := range node.Mapping {
		if member.Value.Kind != yamlprofile.BooleanKind {
			return Policy{}, false
		}
		switch member.Key {
		case "immutable":
			result.Immutable = member.Value.Boolean
		case "append-only":
			result.AppendOnly = member.Value.Boolean
		}
	}
	return result, true
}

func validInterpreterLine(data []byte) bool {
	lineEnd := bytes.IndexByte(data, '\n')
	if lineEnd < 0 {
		return false
	}
	const prefix = "#!/usr/bin/env "
	line := string(data[:lineEnd])
	if !strings.HasPrefix(line, prefix) || len(line) == len(prefix) {
		return false
	}
	for _, character := range line[len(prefix):] {
		if character > 0x7f || character != '.' && character != '_' && character != '+' && character != '-' && (character < 'a' || character > 'z') && (character < 'A' || character > 'Z') && (character < '0' || character > '9') {
			return false
		}
	}
	return true
}

func advisorySlug(value string) bool {
	if value == "" || value[0] == '-' || value[len(value)-1] == '-' || strings.Contains(value, "--") {
		return false
	}
	for _, character := range []byte(value) {
		if character != '-' && (character < 'a' || character > 'z') && (character < '0' || character > '9') {
			return false
		}
	}
	return true
}

func advisoryFilename(value string) bool {
	parts := strings.Split(value, ".")
	if !advisorySlug(parts[0]) {
		return false
	}
	for _, extension := range parts[1:] {
		if extension == "" {
			return false
		}
		for _, character := range []byte(extension) {
			if (character < 'a' || character > 'z') && (character < '0' || character > '9') {
				return false
			}
		}
	}
	return true
}

func sortedFileNames(files map[string]snapshot.File) []string {
	result := make([]string, 0, len(files))
	for name := range files {
		result = append(result, name)
	}
	sort.Slice(result, func(i, j int) bool { return bytes.Compare([]byte(result[i]), []byte(result[j])) < 0 })
	return result
}

func sortedSchemaNames(values map[string]*Schema) []string {
	result := make([]string, 0, len(values))
	for name := range values {
		result = append(result, name)
	}
	sort.Strings(result)
	return result
}

func sortedRecordNames(values map[string]*Record) []string {
	result := make([]string, 0, len(values))
	for name := range values {
		result = append(result, name)
	}
	sort.Slice(result, func(i, j int) bool { return bytes.Compare([]byte(result[i]), []byte(result[j])) < 0 })
	return result
}

func parentScope(scope string) string {
	if scope == "." {
		return "."
	}
	parent := path.Dir(scope)
	if parent == "" {
		return "."
	}
	return parent
}

func joinLogical(directory, name string) string {
	if directory == "." {
		return name
	}
	return path.Join(directory, name)
}

func stringPointer(value string) *string { return &value }

func noteBaseline(definition *Schema) bool {
	root := definition.RawSchema
	if root == nil || root["type"] != "object" {
		return false
	}
	properties, ok := root["properties"].(map[string]any)
	if !ok {
		return false
	}
	if !mapExactly(properties["type"], map[string]any{"const": strings.TrimSuffix(path.Base(definition.Path), ".md")}) ||
		!mapExactly(properties["description"], map[string]any{"type": "string", "minLength": integerJSON(1), "maxLength": integerJSON(200)}) ||
		!mapExactly(properties["pinned"], map[string]any{"type": "boolean"}) {
		return false
	}
	if required, exists := root["required"]; exists {
		values, ok := required.([]any)
		if !ok {
			return false
		}
		for _, value := range values {
			if value != "type" && value != "description" {
				return false
			}
		}
	}
	if additional, exists := root["additionalProperties"]; exists && additional != true {
		return false
	}
	allowed := map[string]struct{}{
		"type": {}, "properties": {}, "required": {}, "additionalProperties": {}, "$schema": {}, "$defs": {}, "$comment": {},
		"title": {}, "description": {}, "default": {}, "deprecated": {}, "readOnly": {}, "writeOnly": {}, "examples": {},
	}
	for keyword := range root {
		if _, ok := allowed[keyword]; ok || strings.HasPrefix(keyword, "x-") && !strings.HasPrefix(keyword, "x-engram-") {
			continue
		}
		return false
	}
	if len(definition.Body.RequiredSections) != 0 {
		return false
	}
	return !definition.Policy.Immutable && !definition.Policy.AppendOnly
}

func mapExactly(value any, expected map[string]any) bool {
	actual, ok := value.(map[string]any)
	if !ok || len(actual) != len(expected) {
		return false
	}
	for key, want := range expected {
		got, exists := actual[key]
		if !exists || !jsonScalarEqual(got, want) {
			return false
		}
	}
	return true
}

func integerJSON(value int64) any { return json.Number(fmt.Sprintf("%d", value)) }

func jsonScalarEqual(left, right any) bool {
	if left == right {
		return true
	}
	leftNumber, leftOK := exactJSONNumber(left)
	rightNumber, rightOK := exactJSONNumber(right)
	return leftOK && rightOK && leftNumber.Cmp(rightNumber) == 0
}

func exactJSONNumber(value any) (*big.Rat, bool) {
	var spelling string
	switch value := value.(type) {
	case json.Number:
		spelling = value.String()
	case int:
		spelling = fmt.Sprintf("%d", value)
	case int64:
		spelling = fmt.Sprintf("%d", value)
	default:
		return nil, false
	}
	number, ok := new(big.Rat).SetString(spelling)
	return number, ok
}
