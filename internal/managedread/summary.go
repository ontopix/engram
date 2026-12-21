package managedread

import (
	"context"
	"strings"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/gitraw"
)

// Summary keeps only the tip snapshot. All transitions are evaluated,
// including the first transition from an empty store.
type Summary struct {
	Tip        string
	Snapshot   *checker.Snapshot
	Validation checker.Result
}

// AuditSummary checks the same inputs as AuditAccepted. Walking backwards
// needs one pending child, the current parent and the tip for presentation.
// Combine findings in the existing root-first precedence order.
func (s *Store) AuditSummary(ctx context.Context) (*Summary, error) {
	repo, err := s.observeRepository(ctx)
	if err != nil {
		return nil, err
	}
	result := &Summary{Validation: checker.Result{Target: checker.TargetManagedStore, Status: checker.StatusComplete}}
	var child *checker.Snapshot
	var childID gitraw.OID
	snapshots := make(map[gitraw.OID][]checker.Finding)
	transitions := make(map[gitraw.OID][]checker.Finding)
	transition := func(id gitraw.OID, base, candidate *checker.Snapshot) {
		v, _ := checker.CheckTransition(base, candidate, base == nil)
		if v.Status == checker.StatusIndeterminate {
			result.Validation.Status = v.Status
		}
		if len(v.Findings) > 0 {
			transitions[id] = v.Findings
		}
	}
	raw, err := repo.VisitLineage(ctx, func(entry gitraw.AuditedCommit) error {
		if entry.Snapshot == nil {
			child = nil
			return nil
		}
		current, err := checker.CheckTree(entry.Snapshot)
		if err != nil {
			return err
		}
		if entry.ID == *repo.Head {
			result.Snapshot = current
		}
		if len(current.Validation.Findings) > 0 {
			snapshots[entry.ID] = current.Validation.Findings
		}
		if child != nil {
			transition(childID, current, child)
		}
		if len(entry.Commit.Parents) == 0 {
			transition(entry.ID, nil, current)
		}
		child, childID = current, entry.ID
		return ctx.Err()
	})
	if err != nil {
		return nil, err
	}
	result.Tip = raw.Tip.String()
	findings := make(map[[2]string]checker.Finding)
	for _, f := range raw.Findings {
		addManagedFinding(findings, checker.Finding{Code: f.Code, Path: f.Path, Detail: strings.Join(f.Detail, "; ")})
	}
	for _, group := range []map[gitraw.OID][]checker.Finding{snapshots, transitions} {
		for _, entry := range raw.Commits {
			for _, f := range group[entry.ID] {
				addManagedFinding(findings, f)
			}
		}
	}
	result.Validation.Findings = sortedManagedFindings(findings)
	extra, fingerprint, err := s.atRepository(repo).auditPresentation(ctx, repo, result.Snapshot)
	if err != nil {
		return nil, err
	}
	mergeManagedFindings(&result.Validation, extra)
	inputs := operationInputs{repository: repo, presentation: &presentationObservation{accepted: result.Snapshot, fingerprint: fingerprint}}
	if err = s.finishOperation(ctx, operationAudit, inputs); err != nil {
		return nil, err
	}
	return result, nil
}
