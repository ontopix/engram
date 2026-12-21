//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package localbare

import (
	"context"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/encrypted/checkout/host"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/gitraw"
)

// Every verb is local, with no inherited environment, search path, global
// configuration, alternate database, templates or hooks. No child output
// reaches diagnostics. Only bounded in-memory input can reach stdin.
func command(ctx context.Context, dir string, args ...string) *exec.Cmd {
	options := []string{
		"--no-pager", "--no-replace-objects", "--no-lazy-fetch", "--no-optional-locks",
		"-c", "core.hooksPath=/dev/null", "-c", "core.attributesFile=/dev/null",
		"-c", "core.fsmonitor=false", "-c", "gc.auto=0", "-c", "maintenance.auto=false",
		"-c", "protocol.allow=never", "-c", "core.logAllRefUpdates=false",
	}
	cmd := exec.CommandContext(ctx, host.Git, append(options, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{
		"LC_ALL=C", "HOME=" + dir, "XDG_CONFIG_HOME=" + dir, "TMPDIR=" + dir,
		"GIT_DIR=.", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_COUNT=0", "GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=", "GIT_NO_REPLACE_OBJECTS=1",
	}
	cmd.WaitDelay = time.Second
	return cmd
}

func failure(ctx context.Context, fallback outergit.Failure) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fallback
}

func initialize(ctx context.Context, dir string, format gitraw.ObjectFormat) error {
	cmd := command(ctx, dir, "init", "--quiet", "--bare", "--template=", "--initial-branch=unused",
		"--object-format="+string(format), ".")
	if cmd.Run() != nil {
		return failure(ctx, outergit.ErrUnavailable)
	}
	return ctx.Err()
}

func unpack(ctx context.Context, dir string, input io.Reader) error {
	cmd := command(ctx, dir, "unpack-objects", "-q")
	cmd.Stdin = input
	if cmd.Start() != nil {
		return failure(ctx, outergit.ErrUnavailable)
	}
	if cmd.Wait() != nil {
		return failure(ctx, outergit.ErrInvalid)
	}
	return ctx.Err()
}

// This is the only ref operation. The reservation lock protects inspection
// and object installation. Git itself arbitrates the exact old value.
func updateRef(ctx context.Context, dir string, u outergit.Update, result *outergit.LocalResult) error {
	expected := u.Expected
	if expected == "" {
		expected = strings.Repeat("0", u.Format.HexWidth())
	}
	cmd := command(ctx, dir, "update-ref", "--no-deref", u.Ref, u.Tip, expected)
	if cmd.Start() != nil {
		return failure(ctx, outergit.ErrUnavailable)
	}
	result.CASAttempted = true
	if cmd.Wait() != nil {
		return failure(ctx, outergit.ErrUncertain)
	}
	return ctx.Err()
}
