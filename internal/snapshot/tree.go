// Package snapshot projects a byte-exact logical engram snapshot from a
// boundary-safe source. It applies only traversal, name, and kind precedence;
// content validation belongs to the portable checker.
package snapshot

import (
	"bytes"
	"fmt"
	"path"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/ontopix/engram/internal/typeref"
	"github.com/ontopix/engram/internal/unicode17"
)

// Kind is the kind observed at one boundary without following it.
type Kind uint8

const (
	KindRegular Kind = iota + 1
	KindDirectory
	KindSymlink
	KindSpecial
)

// Entry is one direct child returned by Source.ReadDir.
type Entry struct {
	Name string
	Kind Kind
}

// Source supplies exact logical tree operations. Implementations must not
// follow symbolic links and must interpret names as slash-separated paths
// rooted at their selected snapshot.
type Source interface {
	ReadDir(logicalPath string) ([]Entry, error)
	ReadFile(logicalPath string) ([]byte, error)
}

// FileRole identifies the normative parser, if any, for a traversed file.
type FileRole uint8

const (
	RoleAsset FileRole = iota
	RoleRecord
	RoleMap
	RoleRootManifest
	RoleSchema
	RoleHook
	// RoleRoutine is a routine declaration: the ROUTINE.md directly inside a
	// routine directory.
	RoleRoutine
	// RoleRoutineMarkdown is a routine support file whose name ends in .md.
	// It is normed text whose links are validated.
	RoleRoutineMarkdown
	// RoleRoutineSupport is an opaque routine support file. Its bytes belong
	// to the logical tree, but validation never decodes them.
	RoleRoutineSupport
	// RoleRetiredRoutine is a retired declaration: a direct regular file
	// named `<slug>.md` in a `.engram/routines` directory, the single-file
	// form of routine/v1. It is not a routine. Like an asset it is an
	// ordinary file of the logical tree, so its exact bytes are carried for
	// changesets and managed states, but nothing decodes or validates them.
	RoleRetiredRoutine
)

// RoutineDeclarationName is the exact filename of a routine's declaration.
const RoutineDeclarationName = "ROUTINE.md"

// retiredRoutineSuffix ends the name of a retired declaration.
const retiredRoutineSuffix = ".md"

// File is one observed regular file in the logical validation tree.
type File struct {
	Path string
	Role FileRole
	Data []byte
}

// Issue is a boundary finding whose identity is already fully determined.
type Issue struct {
	Code string
	Path string
}

// Routine is one traversed routine directory: a direct real directory of a
// `.engram/routines` tree whose name is a slug.
type Routine struct {
	// Path is the complete logical path of the routine directory.
	Path string
	// Declared reports a direct regular ROUTINE.md.
	Declared bool
	// LayoutValid reports that the directory satisfies the layout rules of
	// the routine declarations annex §2: it is Declared and no entry below it
	// was pruned as invalid.
	LayoutValid bool
	// Directories lists the routine directory and every traversed support
	// directory below it, in traversal order.
	Directories []string
}

// Tree is a deterministic logical projection. Directories includes the root
// as "." and excludes all pruned boundaries. Routine directories are
// configuration, not content: they appear in Routines, never in Directories.
type Tree struct {
	Directories []string
	Files       map[string]File
	Boundaries  map[string]Kind
	Issues      []Issue
	// Routines is ordered by the UTF-8 bytes of Path.
	Routines []Routine
}

// Load traverses source using core §2.4 precedence.
func Load(source Source) (*Tree, error) {
	if source == nil {
		return nil, fmt.Errorf("snapshot source is nil")
	}
	tree := &Tree{Files: make(map[string]File), Boundaries: make(map[string]Kind)}
	walker := walker{source: source, tree: tree, seenIssue: make(map[Issue]struct{})}
	if err := walker.contentDir(".", true); err != nil {
		return nil, err
	}
	sort.Slice(tree.Issues, func(i, j int) bool {
		if tree.Issues[i].Path != tree.Issues[j].Path {
			return bytes.Compare([]byte(tree.Issues[i].Path), []byte(tree.Issues[j].Path)) < 0
		}
		return tree.Issues[i].Code < tree.Issues[j].Code
	})
	sort.Slice(tree.Routines, func(i, j int) bool {
		return bytes.Compare([]byte(tree.Routines[i].Path), []byte(tree.Routines[j].Path)) < 0
	})
	return tree, nil
}

type walker struct {
	source    Source
	tree      *Tree
	seenIssue map[Issue]struct{}
}

func (w *walker) contentDir(directory string, root bool) error {
	w.tree.Directories = append(w.tree.Directories, directory)
	entries, err := w.entries(directory)
	if err != nil {
		return fmt.Errorf("read directory %q: %w", directory, err)
	}

	validNames := make(map[string][]string)
	for _, entry := range entries {
		if entry.Name == "README.md" {
			validNames[unicode17.CaseFoldKey(entry.Name)] = append(validNames[unicode17.CaseFoldKey(entry.Name)], entry.Name)
			continue
		}
		if strings.HasPrefix(entry.Name, ".") {
			continue
		}
		if validContentName(entry.Name) {
			validNames[unicode17.CaseFoldKey(entry.Name)] = append(validNames[unicode17.CaseFoldKey(entry.Name)], entry.Name)
		}
	}
	for _, names := range validNames {
		if len(names) > 1 {
			w.issue("E106", directory)
			break
		}
	}

	for _, entry := range entries {
		child := join(directory, entry.Name)
		w.tree.Boundaries[child] = entry.Kind
		if entry.Name != "README.md" && !strings.HasPrefix(entry.Name, ".") {
			if !validContentName(entry.Name) {
				w.issue("E107", directory)
				continue
			}
		}

		switch {
		case entry.Name == ".git":
			if !root {
				w.issue("E110", child)
			}
			continue
		case entry.Name == ".engram":
			if entry.Kind == KindSymlink {
				w.issue("E103", child)
				continue
			}
			if entry.Kind != KindDirectory {
				w.issue("E104", child)
				continue
			}
			if err := w.configDir(child, root); err != nil {
				return err
			}
			continue
		case strings.HasPrefix(entry.Name, "."):
			continue
		}

		if entry.Kind == KindSymlink {
			w.issue("E103", child)
			continue
		}
		if entry.Name == "README.md" {
			if entry.Kind != KindRegular {
				w.issue("E104", child)
				continue
			}
			if err := w.file(child, RoleMap); err != nil {
				return err
			}
			continue
		}
		switch entry.Kind {
		case KindDirectory:
			if err := w.contentDir(child, false); err != nil {
				return err
			}
		case KindRegular:
			role := RoleAsset
			if strings.HasSuffix(entry.Name, ".md") {
				role = RoleRecord
			}
			if err := w.file(child, role); err != nil {
				return err
			}
		default:
			w.issue("E104", child)
		}
	}
	return nil
}

func (w *walker) configDir(directory string, root bool) error {
	entries, err := w.entries(directory)
	if err != nil {
		return fmt.Errorf("read configuration directory %q: %w", directory, err)
	}
	for _, entry := range entries {
		child := join(directory, entry.Name)
		w.tree.Boundaries[child] = entry.Kind
		switch entry.Name {
		case "root.yaml":
			if entry.Kind == KindSymlink {
				w.issue("E103", child)
				continue
			}
			if entry.Kind != KindRegular {
				w.issue("E104", child)
				continue
			}
			if !root {
				w.issue("E102", child)
			}
			if err := w.file(child, RoleRootManifest); err != nil {
				return err
			}
		case "schemas":
			if entry.Kind == KindSymlink {
				w.issue("E103", child)
				continue
			}
			if entry.Kind != KindDirectory {
				w.issue("E303", child)
				continue
			}
			if err := w.schemaDir(child); err != nil {
				return err
			}
		case "hooks":
			if entry.Kind == KindSymlink {
				w.issue("E103", child)
				continue
			}
			if entry.Kind != KindDirectory {
				w.issue("E308", child)
				continue
			}
			if err := w.hooksDir(child); err != nil {
				return err
			}
		case "routines":
			if entry.Kind == KindSymlink {
				w.issue("E103", child)
				continue
			}
			if entry.Kind != KindDirectory {
				w.issue("E309", child)
				continue
			}
			if err := w.routinesDir(child); err != nil {
				return err
			}
		case "cache":
			if !root {
				w.issue("E109", child)
				continue
			}
			if entry.Kind == KindSymlink {
				w.issue("E103", child)
			} else if entry.Kind != KindDirectory {
				w.issue("E104", child)
			}
		default:
			// Tool-specific configuration is reserved and unobserved.
		}
	}
	return nil
}

func (w *walker) schemaDir(directory string) error {
	entries, err := w.entries(directory)
	if err != nil {
		return fmt.Errorf("read schema directory %q: %w", directory, err)
	}
	for _, entry := range entries {
		w.tree.Boundaries[join(directory, entry.Name)] = entry.Kind
		if !validSchemaFilename(entry.Name) {
			w.issue("E303", directory)
			continue
		}
		child := join(directory, entry.Name)
		if entry.Kind == KindSymlink {
			w.issue("E103", child)
			continue
		}
		if entry.Kind != KindRegular {
			w.issue("E303", directory)
			continue
		}
		if err := w.file(child, RoleSchema); err != nil {
			return err
		}
	}
	return nil
}

func (w *walker) hooksDir(directory string) error {
	entries, err := w.entries(directory)
	if err != nil {
		return fmt.Errorf("read hook directory %q: %w", directory, err)
	}
	for _, entry := range entries {
		child := join(directory, entry.Name)
		w.tree.Boundaries[child] = entry.Kind
		if entry.Name != "prepare-changeset" {
			w.issue("E308", directory)
			continue
		}
		if entry.Kind == KindSymlink {
			w.issue("E103", child)
			continue
		}
		if entry.Kind != KindDirectory {
			w.issue("E308", child)
			continue
		}
		if err := w.hookProgramDir(child); err != nil {
			return err
		}
	}
	return nil
}

func (w *walker) hookProgramDir(directory string) error {
	entries, err := w.entries(directory)
	if err != nil {
		return fmt.Errorf("read hook program directory %q: %w", directory, err)
	}
	for _, entry := range entries {
		w.tree.Boundaries[join(directory, entry.Name)] = entry.Kind
		if !validHookFilename(entry.Name) {
			w.issue("E308", directory)
			continue
		}
		child := join(directory, entry.Name)
		if entry.Kind == KindSymlink {
			w.issue("E103", child)
			continue
		}
		if entry.Kind != KindRegular {
			w.issue("E308", directory)
			continue
		}
		if err := w.file(child, RoleHook); err != nil {
			return err
		}
	}
	return nil
}

// routinesDir traverses one `<D>/.engram/routines` directory. It admits two
// direct entries: a real directory named by a slug, which is a routine
// directory, and a regular file named `<slug>.md`, which is a retired
// declaration. Precedence follows core §2.4, as in the schema and hook
// trees. A name of neither form is reported at the routines directory
// whatever the entry's kind. A validly named symbolic link is reported at
// its own path. Any other validly named entry whose kind does not match its
// name is reported at the routines directory. Every such entry is pruned.
func (w *walker) routinesDir(directory string) error {
	entries, err := w.entries(directory)
	if err != nil {
		return fmt.Errorf("read routines directory %q: %w", directory, err)
	}
	for _, entry := range entries {
		child := join(directory, entry.Name)
		w.tree.Boundaries[child] = entry.Kind
		retired := RetiredRoutineName(entry.Name)
		if !retired && !validTypeSlug(entry.Name) {
			w.issue("E309", directory)
			continue
		}
		if entry.Kind == KindSymlink {
			w.issue("E103", child)
			continue
		}
		if retired {
			if entry.Kind != KindRegular {
				w.issue("E309", directory)
				continue
			}
			if err := w.file(child, RoleRetiredRoutine); err != nil {
				return err
			}
			continue
		}
		if entry.Kind != KindDirectory {
			w.issue("E309", directory)
			continue
		}
		routine := Routine{Path: child, LayoutValid: true}
		if err := w.routineTree(child, &routine, true); err != nil {
			return err
		}
		if !routine.Declared {
			w.issue("E309", child)
			routine.LayoutValid = false
		}
		w.tree.Routines = append(w.tree.Routines, routine)
	}
	return nil
}

// routineTree traverses a routine directory or one of its support
// directories. An entry is admitted when its name obeys the mandatory
// content-entry name rules, no sibling shares its case-fold key, and it is a
// regular file or a real directory. Precedence follows core §2.4. The two
// name-level rules come first: an entry that fails either is reported at its
// containing directory and pruned before its kind is inspected, so a
// symbolic link among them adds no finding of its own. A validly named
// symbolic link is then reported at its own path, and any other validly
// named entry of a kind that is not admitted is reported at its containing
// directory. No pruned entry is opened or followed, and each makes the
// routine's layout invalid.
func (w *walker) routineTree(directory string, routine *Routine, top bool) error {
	entries, err := w.entries(directory)
	if err != nil {
		return fmt.Errorf("read routine directory %q: %w", directory, err)
	}
	routine.Directories = append(routine.Directories, directory)

	folded := make(map[string]int)
	for _, entry := range entries {
		if validContentName(entry.Name) {
			folded[unicode17.CaseFoldKey(entry.Name)]++
		}
	}
	for _, entry := range entries {
		child := join(directory, entry.Name)
		w.tree.Boundaries[child] = entry.Kind
		if !validContentName(entry.Name) || folded[unicode17.CaseFoldKey(entry.Name)] != 1 {
			w.issue("E309", directory)
			routine.LayoutValid = false
			continue
		}
		if entry.Kind == KindSymlink {
			w.issue("E103", child)
			routine.LayoutValid = false
			continue
		}
		if entry.Kind != KindRegular && entry.Kind != KindDirectory {
			w.issue("E309", directory)
			routine.LayoutValid = false
			continue
		}
		if entry.Kind == KindDirectory {
			if err := w.routineTree(child, routine, false); err != nil {
				return err
			}
			continue
		}
		role := RoleRoutineSupport
		switch {
		case top && entry.Name == RoutineDeclarationName:
			role = RoleRoutine
			routine.Declared = true
		case strings.HasSuffix(entry.Name, ".md"):
			role = RoleRoutineMarkdown
		}
		if err := w.file(child, role); err != nil {
			return err
		}
	}
	return nil
}

func (w *walker) entries(directory string) ([]Entry, error) {
	entries, err := w.source.ReadDir(directory)
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool {
		return bytes.Compare([]byte(entries[i].Name), []byte(entries[j].Name)) < 0
	})
	return entries, nil
}

func (w *walker) file(logicalPath string, role FileRole) error {
	data, err := w.source.ReadFile(logicalPath)
	if err != nil {
		return fmt.Errorf("read file %q: %w", logicalPath, err)
	}
	w.tree.Files[logicalPath] = File{Path: logicalPath, Role: role, Data: data}
	return nil
}

func (w *walker) issue(code, logicalPath string) {
	issue := Issue{Code: code, Path: logicalPath}
	if _, exists := w.seenIssue[issue]; exists {
		return
	}
	w.seenIssue[issue] = struct{}{}
	w.tree.Issues = append(w.tree.Issues, issue)
}

func validContentName(name string) bool {
	if name == "" || !utf8.ValidString(name) || !unicode17.IsNFC(name) || strings.HasPrefix(name, ".") {
		return false
	}
	for _, r := range name {
		if r <= 0x1f || r >= 0x7f && r <= 0x9f || r == 0x2028 || r == 0x2029 || strings.ContainsRune("[]|# ()/\\<>?%:&\"*", r) {
			return false
		}
	}
	return true
}

func validTypeSlug(value string) bool { return typeref.ValidName(value) }

func validSchemaFilename(name string) bool {
	_, ok := typeref.Filename(name)
	return ok
}

func validHookFilename(name string) bool {
	if len(name) < 4 || name[0] < '0' || name[0] > '9' || name[1] < '0' || name[1] > '9' || name[2] != '-' {
		return false
	}
	parts := strings.Split(name[3:], ".")
	if !validTypeSlug(parts[0]) {
		return false
	}
	for _, extension := range parts[1:] {
		if extension == "" {
			return false
		}
		for index := 0; index < len(extension); index++ {
			character := extension[index]
			if (character < 'a' || character > 'z') && (character < '0' || character > '9') {
				return false
			}
		}
	}
	return true
}

func join(directory, name string) string {
	if directory == "." {
		return name
	}
	return path.Join(directory, name)
}

// ValidContentName exposes the exact mandatory §2.6 name check for link and
// writer code. README.md is not implicitly exempt here.
func ValidContentName(name string) bool { return validContentName(name) }

// ValidTypeSlug exposes the closed v1 type-name grammar.
func ValidTypeSlug(value string) bool { return validTypeSlug(value) }

// RetiredRoutineName reports whether name has the form `<slug>.md` of a
// retired declaration. A slug holds no dot, so no name is both a routine
// directory name and a retired declaration name.
func RetiredRoutineName(name string) bool {
	return strings.HasSuffix(name, retiredRoutineSuffix) && validTypeSlug(strings.TrimSuffix(name, retiredRoutineSuffix))
}
