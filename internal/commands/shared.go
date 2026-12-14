package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/clonesync"
	"github.com/ontopix/engram/internal/fsatomic"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/pullflow"
	"github.com/ontopix/engram/internal/snapshot"
	"github.com/ontopix/engram/internal/syncgrant"
	"github.com/ontopix/engram/internal/syncstate"
	"github.com/ontopix/engram/internal/treeimage"
)

type sharedResult struct {
	Remote        string          `json:"remote"`
	RemoteRef     string          `json:"remote_ref"`
	DestinationID string          `json:"destination_id"`
	Refreshed     bool            `json:"refreshed"`
	ObservedTip   *string         `json:"observed_tip"`
	ObservedAt    *string         `json:"observed_at"`
	IntegratedTip *string         `json:"integrated_tip"`
	IntegratedAt  *string         `json:"integrated_at"`
	LocalRef      string          `json:"local_ref"`
	LocalTip      *string         `json:"local_tip"`
	Publication   string          `json:"publication"`
	Recovery      bool            `json:"recovery"`
	ReadCommit    *string         `json:"read_commit"`
	Base          *string         `json:"base"`
	Validation    *checker.Result `json:"validation"`
}

func (s sharedResult) RenderText(w io.Writer) error {
	if s.Recovery {
		_, err := fmt.Fprintln(w, "Shared read suspended while local recovery is pending.")
		return err
	}
	if s.ReadCommit == nil {
		_, err := fmt.Fprintf(w, "No verified shared revision for %s %s. Check recovery and the observed branch before requesting a refresh.\n", s.Remote, s.RemoteRef)
		return err
	}
	_, err := fmt.Fprintf(w, "Shared %s %s at %s (observed %s)\nLocal publication at observation: %s\nBase: %s\n", s.Remote, s.RemoteRef, *s.ReadCommit, *s.ObservedAt, s.Publication, *s.Base)
	return err
}

func (a *clonesyncAdapter) runShared(ctx context.Context, invocation *cli.Invocation) cli.Result {
	store, failed := openManaged(ctx, invocation)
	if failed != nil {
		return *failed
	}
	repo := store.Repository()
	// A replay can change HEAD to a private branch without an upstream.
	// Report recovery before resolving it or calling the network.
	if pullflow.RequireIdle(repo) != nil {
		return cli.Result{Outcome: cli.OutcomeIndeterminate, Value: &sharedResult{Recovery: true, Publication: "unknown"}}
	}
	remote, branch := invocationSelection(invocation)
	var pin *syncgrant.Destination
	if remote == "" {
		grant, err := a.lookupGrant(store)
		if err != nil {
			return grantFailure(err)
		}
		if grant != nil {
			remote, branch, pin = grantedSelection(grant)
		}
	}
	dest, err := clonesync.ResolveDestination(ctx, store, remote, branch)
	if err != nil {
		return syncErrorResult(err)
	}
	if pin != nil && *pin != dest {
		return syncErrorResult(&clonesync.Error{Kind: clonesync.ErrorRepository, Reason: clonesync.ReasonDestinationChanged, Operation: "verify shared destination", Err: errors.New("shared destination differs from the grant")})
	}
	view := &sharedResult{
		Remote: dest.Remote, RemoteRef: dest.RemoteRef, DestinationID: dest.ID(),
		LocalRef: repo.HeadRef, Publication: "unknown",
	}
	if repo.Head != nil {
		tip := repo.Head.String()
		view.LocalTip = &tip
	}
	key := syncstate.Key{URL: dest.URL, RemoteRef: dest.RemoteRef}
	if invocation.Options.Has("refresh") {
		tip, err := a.syncer.Puller.FetchTip(ctx, repo, dest.Remote, strings.TrimPrefix(dest.RemoteRef, "refs/heads/"), dest.URL)
		if err != nil && !errors.Is(err, pullflow.ErrRemoteAbsent) {
			return pullFailure(err)
		}
		update := syncstate.Update{Key: key, Remote: dest.Remote, Branch: repo.HeadRef}
		if err == nil {
			id := tip.String()
			update.Tip = &id
		}
		if err := syncstate.Record(repo.CommonGitDir, update); err != nil {
			return failure(err, cli.ErrorIO, "record shared observation")
		}
		view.Refreshed = true
	}
	observation, err := syncstate.Load(repo.CommonGitDir, key)
	if err != nil {
		return failure(err, cli.ErrorIntegration, "load shared observation")
	}
	if observation != nil {
		view.ObservedTip, view.ObservedAt = observation.ObservedTip, &observation.ObservedAt
		view.IntegratedTip, view.IntegratedAt = observation.IntegratedTip, observation.IntegratedAt
	}
	if view.ObservedTip == nil {
		return cli.Result{Outcome: cli.OutcomeIndeterminate, Value: view}
	}
	id, err := gitraw.ParseOID(repo.Format, *view.ObservedTip)
	if err != nil {
		return failure(err, cli.ErrorIntegration, "invalid shared observation")
	}
	snap, err := a.syncer.Puller.InspectTip(ctx, repo, id)
	if err != nil {
		return pullFailure(err)
	}
	view.Validation = &snap.Validation
	if snap.Tree == nil {
		outcome := cli.OutcomeIssues
		if snap.Validation.Status == checker.StatusIndeterminate {
			outcome = cli.OutcomeIndeterminate
		}
		return cli.Result{Outcome: outcome, Value: view}
	}
	current, err := gitraw.Discover(ctx, repo.Root)
	if err != nil || current.HeadRef != repo.HeadRef || current.CommonGitDir != repo.CommonGitDir ||
		(current.Head == nil) != (repo.Head == nil) || repo.Head != nil && *current.Head != *repo.Head || pullflow.RequireIdle(current) != nil {
		return commandError(cli.ErrorConcurrency, "local state changed during shared verification")
	}
	base := view.DestinationID + ":" + id.String()
	view.ReadCommit, view.Base = view.ObservedTip, &base
	if view.LocalTip != nil {
		view.Publication = "unconfirmed"
		if snap.ContainsLocal {
			view.Publication = "confirmed"
		}
	}
	if target, ok := invocation.Options.One("export"); ok {
		if err := exportShared(repo, target, snap.Tree); err != nil {
			return failure(err, cli.ErrorIO, "export shared revision")
		}
	}
	return cli.Result{Outcome: cli.OutcomeOK, Value: view}
}

// Export a private, non-executable snapshot without a Git checkout. Publish
// only after every file is present. Never overwrite an existing destination.
func exportShared(repo *gitraw.Repository, target string, tree *snapshot.Tree) error {
	if target == "" {
		return errors.New("empty export path")
	}
	absolute, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(absolute))
	if err != nil {
		return err
	}
	for _, protected := range []string{repo.Root, repo.GitDir, repo.CommonGitDir} {
		dir, err := os.Stat(protected)
		if err != nil {
			return err
		}
		for p := parent; ; p = filepath.Dir(p) {
			entry, err := os.Stat(p)
			if err != nil {
				return err
			}
			if os.SameFile(dir, entry) {
				return errors.New("export path must be outside the store and Git directories")
			}
			if p == filepath.Dir(p) {
				break
			}
		}
	}
	image, err := treeimage.FromSnapshot(tree, nil)
	if err != nil {
		return err
	}
	stage, err := os.MkdirTemp(parent, ".engram-export-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	root := filepath.Join(stage, "snapshot")
	if err := treeimage.Materialize(root, image, false); err != nil {
		return err
	}
	_, err = fsatomic.RenameNoReplace(root, filepath.Join(parent, filepath.Base(absolute)))
	return err
}
