package checker

import (
	"path"

	"github.com/ontopix/engram/internal/markdownprofile"
	"github.com/ontopix/engram/internal/schemaprofile"
	"github.com/ontopix/engram/internal/snapshot"
	"github.com/ontopix/engram/internal/yamlprofile"
)

// Snapshot is the reusable result of portable snapshot analysis. Managed
// history, changeset policy checks, schema queries, and authoring helpers all
// consume this same immutable view.
type Snapshot struct {
	inbound    inboundLinks
	families   map[string]map[string]struct{}
	Tree       *snapshot.Tree
	Validation Result
	Records    map[string]*Record
	Schemas    map[string]*Schema
	Maps       map[string]*Map
	// Routines holds every traversed routine directory, ordered by the UTF-8
	// bytes of its path.
	Routines []*Routine
	// RetiredRoutines holds the logical path of every retired declaration, a
	// direct regular `<slug>.md` of a `.engram/routines` directory, ordered
	// by its UTF-8 bytes. None is a routine.
	RetiredRoutines []string
}

// Routine is one traversed routine directory. Name, Description, Cron, and
// State are set only when Listable is true.
type Routine struct {
	// Path is the complete logical path of the routine directory.
	Path string
	// Declaration is the logical path at which its ROUTINE.md is required.
	Declaration string
	// Scope is the content directory whose `.engram/routines` declares it.
	Scope       string
	Name        string
	Description string
	Cron        string
	State       *string
	// Listable follows the routine declarations annex §8: the directory
	// satisfies the layout rules and its declaration is valid.
	Listable bool
	// Undetermined reports that the directory satisfies the layout rules but
	// its declaration cannot be decoded (E108), so whether the routine is
	// listable cannot be determined. Such a routine is never Listable.
	Undetermined bool
}

type Record struct {
	Path          string
	Bytes         []byte
	Frontmatter   *yamlprofile.Node
	Body          []byte
	Markdown      markdownprofile.Document
	Type          string
	LogicalType   string
	SchemaVersion string
	Description   *string
	Pinned        bool
	PinnedValid   bool
	SchemaPath    string
	Policy        Policy
}

type Map struct {
	Path        string
	Frontmatter *yamlprofile.Node
	Body        []byte
	Markdown    markdownprofile.Document
	Description *string
	Catalog     string
}

type Policy struct {
	Immutable  bool
	AppendOnly bool
	Available  bool
}

type Schema struct {
	Path          string
	Scope         string
	Type          string
	Description   string
	Version       *yamlprofile.Number
	RawSchema     map[string]any
	RawBody       any
	RawPolicy     any
	Documentation []byte
	Markdown      markdownprofile.Document
	Body          BodyRequirements
	Policy        Policy
	Validator     *schemaprofile.Schema
	Valid         bool
	SchemaValid   bool
	BodyValid     bool
	PolicyValid   bool
	Vendor        bool
}

type BodyRequirements struct {
	RequiredSections []string
}

func schemaScope(schemaPath string) string {
	return path.Dir(path.Dir(path.Dir(schemaPath)))
}

func inScope(scope, logicalPath string) bool {
	if scope == "." {
		return true
	}
	return logicalPath == scope || len(logicalPath) > len(scope) && logicalPath[:len(scope)] == scope && logicalPath[len(scope)] == '/'
}

func joinScope(scope, suffix string) string {
	if scope == "." {
		return suffix
	}
	return path.Join(scope, suffix)
}
