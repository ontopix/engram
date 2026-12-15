package managedread

import (
	"context"
	"errors"
	"fmt"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/gitraw"
)

// AcceptedStateCheck is the current accepted-state validation together with
// the portable snapshot that was actually evaluated. Snapshot is nil when a
// causal managed-shape finding made the accepted tree unavailable.
//
// The snapshot is operational context for diagnostics; the protocol-facing
// check result remains Validation.
type AcceptedStateCheck struct {
	Tip        gitraw.OID `json:"-"`
	Validation checker.Result
	Snapshot   *checker.Snapshot
}

// CheckAcceptedState validates the accepted state named directly by the
// current local branch. It checks the tip commit and its snapshot together
// with the repository's current presentation, but deliberately does not
// resolve or inspect any parent commit.
func (s *Store) CheckAcceptedState(ctx context.Context) (validation checker.Result, err error) {
	checked, err := s.InspectAcceptedState(ctx)
	return checked.Validation, err
}

// InspectAcceptedState performs the same bounded current-state check as
// CheckAcceptedState and also returns its already parsed snapshot for callers
// such as doctor. It deliberately does not resolve or inspect a parent commit.
func (s *Store) InspectAcceptedState(ctx context.Context) (checked AcceptedStateCheck, err error) {
	return s.inspectAcceptedState(ctx, true)
}

// InspectAcceptedStateShape validates and returns the current accepted commit,
// raw-tree projection, and portable snapshot without inspecting presentation.
// It exists for diagnostics that own separate, more detailed presentation
// rows and therefore must not repeat that comparatively expensive pass.
func (s *Store) InspectAcceptedStateShape(ctx context.Context) (checked AcceptedStateCheck, err error) {
	return s.inspectAcceptedState(ctx, false)
}

func (s *Store) inspectAcceptedState(ctx context.Context, includePresentation bool) (checked AcceptedStateCheck, err error) {
	checked.Validation = checker.Result{
		Target:   checker.TargetManagedState,
		Status:   checker.StatusComplete,
		Findings: []checker.Finding{},
	}
	repository, err := s.observeRepository(ctx)
	if err != nil {
		return checked, err
	}
	inputs := operationInputs{repository: repository}
	defer func() {
		if err != nil {
			return
		}
		if finalErr := s.finishOperation(ctx, operationCheckAcceptedState, inputs); finalErr != nil {
			checked = AcceptedStateCheck{}
			err = finalErr
		}
	}()

	operationStore := s.atRepository(repository)
	var accepted *checker.Snapshot
	if repository.Head == nil {
		mergeManagedFindings(&checked.Validation, []checker.Finding{{
			Code:   "E601",
			Path:   ".",
			Detail: "accepted ref does not contain a commit",
		}})
	} else {
		checked.Tip = *repository.Head
		err = repository.WithBatch(ctx, func(reader gitraw.Reader) error {
			source, commit, readErr := gitraw.SnapshotSource(ctx, reader, *repository.Head)
			if readErr != nil {
				if !acceptedShapeFinding(readErr) {
					return readErr
				}
				mergeManagedFindings(&checked.Validation, []checker.Finding{{
					Code:   "E601",
					Path:   ".",
					Detail: readErr.Error(),
				}})
			} else if len(commit.Parents) > 1 {
				// The parent list is part of the tip commit itself. A merge is the
				// causal boundary: report it without resolving the tip tree or either
				// parent target.
				mergeManagedFindings(&checked.Validation, []checker.Finding{{
					Code:   "E602",
					Path:   ".",
					Detail: "accepted tip commit has more than one parent",
				}})
			} else {
				accepted, readErr = checker.CheckSource(source)
				if readErr != nil {
					if !acceptedShapeFinding(readErr) {
						return readErr
					}
					mergeManagedFindings(&checked.Validation, []checker.Finding{{
						Code:   "E601",
						Path:   ".",
						Detail: readErr.Error(),
					}})
					accepted = nil
				} else {
					checked.Snapshot = accepted
					mergeManagedFindings(&checked.Validation, accepted.Validation.Findings)
					if tracked, ok := source.(interface{ PrunedWithoutCoreFinding() []string }); ok {
						if unprojected := tracked.PrunedWithoutCoreFinding(); len(unprojected) != 0 {
							mergeManagedFindings(&checked.Validation, []checker.Finding{{
								Code:   "E603",
								Path:   ".",
								Detail: fmt.Sprintf("pruned raw paths: %v", unprojected),
							}})
						}
					}
				}
			}
			return nil
		})
		if err != nil {
			return AcceptedStateCheck{}, err
		}
	}

	if includePresentation {
		presentationFindings, fingerprint, err := operationStore.auditPresentation(ctx, repository, accepted)
		if err != nil {
			return checked, err
		}
		mergeManagedFindings(&checked.Validation, presentationFindings)
		inputs.presentation = &presentationObservation{accepted: accepted, fingerprint: fingerprint}
	}
	return checked, nil
}

func acceptedShapeFinding(err error) bool {
	return errors.Is(err, gitraw.ErrMalformedObject) || errors.Is(err, gitraw.ErrWrongObjectType)
}
