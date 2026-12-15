package gitraw

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/ontopix/engram/internal/gitpath"
)

type Repository struct {
	Root         string
	GitDir       string
	CommonGitDir string
	HeadRef      string
	Head         *OID
	Format       ObjectFormat

	runner gitRunner
}

// Topology is the repository identity that remains discoverable while HEAD or
// an accepted ref is malformed. Recovery uses it before deciding whether the
// journal's captured ref is still observable; it carries no accepted-state
// claim.
type Topology struct {
	Root         string
	GitDir       string
	CommonGitDir string
	Format       ObjectFormat
}

// Discover asks Git only for repository topology, then validates the accepted
// ref shape itself. All later history and tree traversal uses raw objects.
func Discover(ctx context.Context, selectedPath string) (*Repository, error) {
	topology, runner, err := discoverTopology(ctx, selectedPath)
	if err != nil {
		return nil, err
	}

	headBytes, headStatus, err := runner.outputStatus(ctx, nil, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return nil, err
	}
	if headStatus != 0 {
		return nil, &Error{Kind: FailureRepository, Op: "discover-head", Detail: "HEAD is not symbolic"}
	}
	headRef := stringLine(headBytes)
	if !utf8.ValidString(headRef) || !strings.HasPrefix(headRef, "refs/heads/") || len(headRef) == len("refs/heads/") || strings.ContainsAny(headRef, "\x00\r\n") {
		return nil, &Error{Kind: FailureRepository, Op: "discover-head", Detail: "HEAD does not name a valid UTF-8 local branch"}
	}

	_, symbolicStatus, err := runner.outputStatus(ctx, nil, "symbolic-ref", "--quiet", headRef)
	if err != nil {
		return nil, err
	}
	if symbolicStatus == 0 {
		return nil, &Error{Kind: FailureRepository, Op: "discover-head", Detail: "accepted ref is symbolic"}
	}
	if symbolicStatus != 1 {
		return nil, &Error{Kind: FailureGit, Op: "discover-head", Detail: "cannot inspect accepted ref"}
	}

	_, status, err := runner.outputStatus(ctx, nil, "show-ref", "--verify", "--quiet", headRef)
	if err != nil {
		return nil, err
	}
	var head *OID
	if status == 0 {
		oidBytes, oidStatus, err := runner.outputStatus(ctx, nil, "show-ref", "--verify", "--hash", headRef)
		if err != nil {
			return nil, err
		}
		if oidStatus != 0 {
			return nil, &Error{Kind: FailureGit, Op: "discover-head", Detail: "accepted ref changed while being resolved"}
		}
		parsed, parseErr := ParseOID(topology.Format, stringLine(oidBytes))
		if parseErr != nil {
			return nil, &Error{Kind: FailureRepository, Op: "discover-head", Detail: "accepted ref does not contain a canonical object ID", Err: parseErr}
		}
		head = &parsed
	} else if status != 1 {
		return nil, &Error{Kind: FailureGit, Op: "discover-head", Detail: "cannot resolve accepted ref"}
	}

	return &Repository{
		Root: topology.Root, GitDir: topology.GitDir, CommonGitDir: topology.CommonGitDir,
		HeadRef: headRef, Head: head, Format: topology.Format, runner: runner,
	}, nil
}

// DiscoverTopology validates only non-bare worktree topology and object
// format. It intentionally does not interpret HEAD or any ref.
func DiscoverTopology(ctx context.Context, selectedPath string) (*Topology, error) {
	topology, _, err := discoverTopology(ctx, selectedPath)
	return topology, err
}

type pinnedGitKey struct{}

// WithSystemGit selects the host's independently trusted Git executable
// for this operation. It never consults repository configuration.
func WithSystemGit(ctx context.Context, executable string) context.Context {
	return context.WithValue(ctx, pinnedGitKey{}, executable)
}

// Executable is the same Git that established this handle's topology.
func (r *Repository) Executable() string { return r.runner.executable }

func discoverTopology(ctx context.Context, selectedPath string) (*Topology, gitRunner, error) {
	git, err := exec.LookPath("git")
	if err != nil {
		return nil, gitRunner{}, &Error{Kind: FailureCapability, Op: "locate-git", Err: err}
	}
	if pin, ok := ctx.Value(pinnedGitKey{}).(string); ok {
		if !filepath.IsAbs(pin) || (git != pin && git != "/usr/bin/git") {
			return nil, gitRunner{}, &Error{Kind: FailureCapability, Op: "locate-git"}
		}
		git = pin
	}
	runner := gitRunner{executable: git, directory: selectedPath}

	// Observe the topology in one process. Reject ambiguous framing rather
	// than shifting fields between the three paths.
	raw, err := runner.output(ctx, nil, "rev-parse", "--path-format=absolute", "--is-inside-work-tree",
		"--show-toplevel", "--git-dir", "--git-common-dir", "--show-object-format=storage")
	lines := strings.Split(stringLine(raw), "\n")
	if err != nil || len(lines) != 5 || lines[0] != "true" || !bytes.HasSuffix(raw, []byte("\n")) {
		return nil, gitRunner{}, &Error{Kind: FailureRepository, Op: "discover", Detail: "target is not a non-bare worktree", Err: err}
	}
	var paths [3]string
	for i, v := range lines[1:4] {
		paths[i], err = gitpath.Absolute(v)
		if err != nil {
			return nil, gitRunner{}, &Error{Kind: FailureRepository, Op: "discover-path", Err: err}
		}
	}
	root, gitDir, commonDir := paths[0], paths[1], paths[2]
	format, err := ParseObjectFormat(lines[4])
	if err != nil {
		return nil, gitRunner{}, err
	}
	runner.directory = root
	return &Topology{Root: root, GitDir: gitDir, CommonGitDir: commonDir, Format: format}, runner, nil
}

func (r *Repository) ReadObject(ctx context.Context, oid OID) (Object, error) {
	if r == nil || oid.Format() != r.Format || !oid.Valid() {
		return Object{}, &Error{Kind: FailureMalformed, Op: "read-object", OID: oid, Detail: "object ID does not match repository format"}
	}
	var object Object
	err := r.WithBatch(ctx, func(reader Reader) error {
		var err error
		object, err = reader.ReadObject(ctx, oid)
		return err
	})
	if err != nil {
		return Object{}, err
	}
	return object, nil
}

type commandOutput struct {
	stdout bytes.Buffer
	stderr bytes.Buffer
	status int
}

type gitRunner struct {
	executable string
	directory  string
}

func (r gitRunner) output(ctx context.Context, input []byte, arguments ...string) ([]byte, error) {
	output, status, err := r.outputStatus(ctx, input, arguments...)
	if err != nil {
		return nil, err
	}
	if status != 0 {
		return nil, &Error{Kind: FailureGit, Op: "git", Detail: strings.Join(arguments, " ") + " exited unsuccessfully"}
	}
	return output, nil
}

func (r gitRunner) command(ctx context.Context, arguments ...string) *exec.Cmd {
	global := []string{
		"-c", "core.longpaths=true",
		"--no-pager", "--no-optional-locks", "--no-replace-objects",
		"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false",
		"-c", "maintenance.auto=false", "-c", "gc.auto=0",
	}
	if r.directory != "" {
		global = append(global, "-C", r.directory)
	}
	command := exec.CommandContext(ctx, r.executable, append(global, arguments...)...)
	command.Env = isolatedGitEnvironment(os.Environ())
	return command
}

func (r gitRunner) outputStatus(ctx context.Context, input []byte, arguments ...string) ([]byte, int, error) {
	command := r.command(ctx, arguments...)
	command.Stdin = bytes.NewReader(input)
	var output commandOutput
	command.Stdout = &output.stdout
	command.Stderr = &output.stderr
	err := command.Run()
	if err == nil {
		return output.stdout.Bytes(), 0, nil
	}
	if ctx.Err() != nil {
		return nil, -1, ctx.Err()
	}
	var exitError *exec.ExitError
	if errors.As(err, &exitError) {
		return output.stdout.Bytes(), exitError.ExitCode(), nil
	}
	return nil, -1, &Error{Kind: FailureCapability, Op: "execute-git", Err: err}
}

func isolatedGitEnvironment(environment []string) []string {
	result := make([]string, 0, len(environment)+8)
	for _, item := range environment {
		name, _, _ := strings.Cut(item, "=")
		upper := strings.ToUpper(name)
		if strings.HasPrefix(upper, "GIT_") || strings.HasPrefix(upper, "ENGRAM_") {
			continue
		}
		result = append(result, item)
	}
	return append(result,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_COUNT=0",
		"GIT_NO_LAZY_FETCH=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_PAGER=cat",
	)
}

func stringLine(output []byte) string {
	return strings.TrimSuffix(string(output), "\n")
}
