package draft

import (
	"errors"
	"fmt"
	"strings"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/documentprofile"
)

// Evaluate the actual bytes against the original policy. In particular a
// rewrite in a draft-only suffix can still be a legal append. A worktree
// deletion can also make an accepted, protected destination look vacant.
func checkMovePolicies(base, candidate *checker.Snapshot, from string, writes map[string][]byte) error {
	transition, _ := checker.CheckTransition(base, candidate, false)
	var blockers []string
	var first string
	for _, finding := range transition.Findings {
		if finding.Code != "E501" && finding.Code != "E502" {
			continue
		}
		// Leave unrelated draft violations to the staged check. A protected
		// link removed in the draft still pins the original target.
		if _, written := writes[finding.Path]; !written && finding.Path != from && !referencesRecord(base.Records[finding.Path], from) {
			continue
		}
		if first == "" {
			first = finding.Path
		}
		blockers = append(blockers, fmt.Sprintf("%s %q (%s)", finding.Code, finding.Path, finding.Detail))
	}
	if len(blockers) != 0 {
		return typed(ErrorConflict, "mv", first, fmt.Errorf("move blocked by %s. Keep the protected paths and record any continuation separately", strings.Join(blockers, ", ")))
	}
	if transition.Status != checker.StatusComplete {
		return typed(ErrorConflict, "mv", from, errors.New("cannot establish record policies for this move"))
	}
	return nil
}

func referencesRecord(record *checker.Record, target string) bool {
	for _, occurrence := range record.Markdown.Wikilinks {
		if link, err := documentprofile.ParseWikilink(occurrence.Raw); err == nil && link.RecordPath() == target {
			return true
		}
	}
	for _, occurrence := range documentprofile.YAMLWikilinks(record.Frontmatter) {
		if occurrence.Err == nil && occurrence.Link.RecordPath() == target {
			return true
		}
	}
	for _, link := range record.Markdown.Links {
		name, directory, external, valid := resolveLocalDestination(record.Path, link.Destination)
		if valid && !external && !directory && name == target {
			return true
		}
	}
	return false
}

// A family is scoped. Two siblings may publish even byte-identical copies
// of one revision without sharing a contract. Use the checker's resolution
// of the literal reference in each image, never the latest visible version.
type moveSchema struct {
	scope, reference, path string
	policy                 checker.Policy
}

func (s moveSchema) String() string {
	policy := "editable"
	switch {
	case s.policy.Immutable:
		policy = "immutable"
	case s.policy.AppendOnly:
		policy = "append-only"
	}
	return fmt.Sprintf("%s in scope %q (%s, %s)", s.reference, s.scope, s.path, policy)
}

func resolvedMoveSchema(view *checker.Snapshot, name string) (moveSchema, error) {
	record := view.Records[name]
	if record == nil {
		return moveSchema{}, errors.New("record metadata unavailable")
	}
	definition := view.Schemas[record.SchemaPath]
	if definition == nil || !definition.Valid || !definition.SchemaValid || !record.Policy.Available || hasErrorFinding(view, record.SchemaPath) {
		for _, finding := range view.Validation.Findings {
			if (finding.Path == name || finding.Path == record.SchemaPath) && strings.HasPrefix(finding.Code, "E") {
				return moveSchema{}, fmt.Errorf("cannot resolve %q at %q (%s: %s)", record.Type, name, finding.Code, finding.Detail)
			}
		}
		return moveSchema{}, fmt.Errorf("cannot resolve a usable schema for %q at %q", record.Type, name)
	}
	return moveSchema{scope: definition.Scope, reference: record.Type, path: record.SchemaPath, policy: record.Policy}, nil
}

func checkMoveSchema(before, after *checker.Snapshot, from, to string) (string, error) {
	source, err := resolvedMoveSchema(before, from)
	if err != nil {
		return "", typed(ErrorConflict, "mv", from, err)
	}
	destination, err := resolvedMoveSchema(after, to)
	if err != nil {
		return "", typed(ErrorConflict, "mv", to, fmt.Errorf("source uses %s, destination %w", source, err))
	}
	if source != destination {
		return "", typed(ErrorConflict, "mv", to, fmt.Errorf("schema change from %s to %s requires an explicit migration. Review both definitions and migrate the record and its links together", source, destination))
	}
	return source.String(), nil
}
