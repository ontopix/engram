package pullflow

import (
	"context"
	"errors"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/snapshot"
)

// FetchTip acquires the named branch's objects in the same private network
// context as Pull. It never writes a ref, inspects the draft or runs hooks.
// Its caller holds the operation lock and has already selected the endpoint.
func (p *Puller) FetchTip(ctx context.Context, repo *gitraw.Repository, remote, branch, url string) (gitraw.OID, error) {
	selection, err := selectRemote(ctx, repo, remote, branch)
	if err != nil {
		return gitraw.OID{}, err
	}
	if selection.URL != url || selection.RemoteRef != "refs/heads/"+branch || selection.Remote != remote {
		return gitraw.OID{}, typed(ErrorConcurrency, "verify shared destination", errors.New("shared destination changed"))
	}
	credential, err := p.credential(selection.URL)
	if err != nil {
		return gitraw.OID{}, err
	}
	git, err := p.gitPath()
	if err != nil {
		return gitraw.OID{}, typed(ErrorCapability, "locate git", err)
	}
	return p.acquireTip(ctx, git, repo, selection, credential)
}

// SharedSnapshot is the exact audited content of the given tip, including
// the raw lineage evidence for publication of a particular local commit.
type SharedSnapshot struct {
	Tree          *snapshot.Tree
	Validation    checker.Result
	ContainsLocal bool
}

// InspectTip is entirely offline. A valid snapshot at the tip alone is not
// sufficient evidence that the remote's managed history is admissible.
func (p *Puller) InspectTip(ctx context.Context, repo *gitraw.Repository, tip gitraw.OID) (*SharedSnapshot, error) {
	incoming, err := auditIncoming(ctx, repo, tip)
	if err != nil {
		return nil, classifyReadError(ctx, "audit shared lineage", err)
	}
	if incoming.Validation.Status == checker.StatusComplete && !incoming.Validation.HasErrors() {
		if err := requireCompleteIncoming(incoming); err != nil {
			return nil, typed(ErrorRepository, "audit shared lineage", err)
		}
		git, err := p.gitPath()
		if err != nil {
			return nil, typed(ErrorCapability, "locate git", err)
		}
		if err := p.auditIncomingAttributes(ctx, git, repo, incoming); err != nil {
			return nil, err
		}
	}
	result := &SharedSnapshot{Validation: incoming.Validation}
	if result.Validation.Status == checker.StatusComplete && !result.Validation.HasErrors() {
		result.Tree = incoming.Snapshots[tip.String()].Tree
		if repo.Head != nil {
			_, result.ContainsLocal = incoming.Snapshots[repo.Head.String()]
		}
	}
	return result, nil
}
