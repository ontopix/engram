package syncstate

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/remoteselect"
)

// Upstream returns the recorded state of repository's accepted branch
// against its configured upstream, or nil when the branch has no single
// configured upstream. It reads configuration and local objects only.
func Upstream(ctx context.Context, repository *gitraw.Repository) *managedread.UpstreamState {
	if repository == nil || !strings.HasPrefix(repository.HeadRef, "refs/heads/") {
		return nil
	}
	selection, err := remoteselect.Select(ctx, repository.Root, repository.HeadRef, nil, remoteselect.Fetch)
	if err != nil {
		return nil
	}
	result := &managedread.UpstreamState{Remote: selection.Remote, RemoteRef: selection.RemoteRef}
	observation, err := Load(repository.CommonGitDir, Key{URL: selection.URL, RemoteRef: selection.RemoteRef})
	if err != nil || observation == nil {
		return result
	}
	result.ObservedTip = clone(observation.ObservedTip)
	result.ObservedAt = clone(&observation.ObservedAt)
	if observation.IntegratedObserved() {
		result.IntegratedAt = clone(observation.IntegratedAt)
	}
	if observation.ObservedTip != nil && repository.Head != nil {
		result.Ahead, result.Behind = divergence(ctx, repository.Root, repository.Head.String(), *observation.ObservedTip)
	}
	return result
}

// divergence counts commits only in local and only in remote. It returns nil
// counts when either commit is unavailable locally; it never fetches.
func divergence(ctx context.Context, root, local, remote string) (*int, *int) {
	if local == remote {
		zero := 0
		return &zero, &zero
	}
	command := exec.CommandContext(ctx, "git",
		"-c", "core.longpaths=true", "--no-pager", "--no-optional-locks", "--no-replace-objects",
		"-C", root, "rev-list", "--left-right", "--count", local+"..."+remote, "--")
	command.Env = append(filteredEnvironment(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_NO_LAZY_FETCH=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
		"LC_ALL=C",
	)
	var stdout bytes.Buffer
	command.Stdout = &stdout
	if err := command.Run(); err != nil {
		return nil, nil
	}
	fields := strings.Fields(stdout.String())
	if len(fields) != 2 {
		return nil, nil
	}
	ahead, aheadErr := strconv.Atoi(fields[0])
	behind, behindErr := strconv.Atoi(fields[1])
	if aheadErr != nil || behindErr != nil {
		return nil, nil
	}
	return &ahead, &behind
}

func filteredEnvironment() []string {
	result := []string{}
	for _, item := range os.Environ() {
		name, _, _ := strings.Cut(item, "=")
		upper := strings.ToUpper(name)
		if strings.HasPrefix(upper, "GIT_") || strings.HasPrefix(upper, "ENGRAM_") || upper == "LC_ALL" {
			continue
		}
		result = append(result, item)
	}
	return result
}
