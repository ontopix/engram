package pullflow

import (
	"bytes"
	"errors"
	"fmt"
	"slices"

	"github.com/ontopix/engram/internal/changeset"
	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/documentprofile"
	"github.com/ontopix/engram/internal/replay"
)

// catalogCandidate prepares a separate resolution of a stopped replay. The
// automatic replay path never calls it. A conflict leaves the entire source
// change unapplied, including otherwise compatible operations.
func catalogCandidate(original, next, current *checker.Snapshot, conflicts []string) (*checker.Snapshot, *CatalogProposal, error) {
	for _, input := range []*checker.Snapshot{original, next, current} {
		if input == nil || input.Tree == nil || input.Validation.Status != checker.StatusComplete || input.Validation.HasErrors() {
			return nil, nil, errors.New("catalog resolution requires three complete, valid snapshots")
		}
	}
	o, n, c := snapshotFiles(original), snapshotFiles(next), snapshotFiles(current)
	exact := replay.Apply(o, n, c)
	if len(conflicts) == 0 || !slices.Equal(exact.Conflicts, conflicts) {
		return nil, nil, ErrReplayChanged
	}

	// Only the entries between the two markers may differ. Compare both
	// sides separately to catch a moved region, including in an empty map.
	for _, name := range conflicts {
		prefix, suffix, ok := catalogSurroundings(original, name)
		if !ok {
			return nil, nil, fmt.Errorf("%q is not an existing catalog in the source base", name)
		}
		for _, other := range []*checker.Snapshot{next, current} {
			before, after, ok := catalogSurroundings(other, name)
			if !ok || !bytes.Equal(prefix, before) || !bytes.Equal(suffix, after) {
				return nil, nil, fmt.Errorf("%q differs outside its generated catalog entries", name)
			}
		}
		// Defer exactly this catalog to regeneration. Replay every other
		// operation together against the unchanged current snapshot.
		n[name] = o[name]
	}
	applied := replay.Apply(o, n, c)
	if len(applied.Conflicts) != 0 {
		return nil, nil, fmt.Errorf("unresolved content conflicts at %q", applied.Conflicts)
	}
	combined, err := analyzeFiles(applied.Files)
	if err != nil {
		return nil, nil, err
	}
	catalogs := make(map[string]string, len(conflicts))
	for _, name := range conflicts {
		generated, err := combined.GenerateCatalog(name)
		if err != nil {
			return nil, nil, err
		}
		updated, _, err := documentprofile.ReplaceCatalog(combined.Maps[name].Body, generated)
		if err != nil {
			return nil, nil, err
		}
		data := applied.Files[name]
		offset := len(data) - len(combined.Maps[name].Body)
		applied.Files[name] = append(data[:offset], updated...)
		catalogs[name] = string(generated)
	}

	candidate, err := analyzeFiles(applied.Files)
	if err != nil {
		return nil, nil, err
	}
	// A path which disappears during projection cannot be silently omitted.
	if len(candidate.Tree.Files) != len(applied.Files) {
		return nil, nil, errors.New("candidate projection omitted replay content")
	}
	validation, changes := checker.CheckTransition(current, candidate, false)
	for _, finding := range validation.Findings {
		if len(finding.Code) > 0 && finding.Code[0] == 'E' {
			return nil, nil, fmt.Errorf("invalid catalog resolution: %s at %q: %s", finding.Code, finding.Path, finding.Detail)
		}
	}
	if validation.Status != checker.StatusComplete {
		return nil, nil, errors.New("catalog resolution validation is incomplete")
	}
	return candidate, &CatalogProposal{
		Catalogs: catalogs, Changes: changes, SourceChanges: changeset.Diff(original.Tree, next.Tree), Validation: validation,
	}, nil
}

func catalogSurroundings(input *checker.Snapshot, name string) (prefix, suffix []byte, ok bool) {
	m := input.Maps[name]
	if m == nil {
		return nil, nil, false
	}
	region, ok := documentprofile.DetectCatalog(m.Body).Region()
	if !ok {
		return nil, nil, false
	}
	data := input.Tree.Files[name].Data
	offset := len(data) - len(m.Body)
	return data[:offset+region.Entries.Start], data[offset+region.Entries.End:], true
}
