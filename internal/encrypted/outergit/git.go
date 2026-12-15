package outergit

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/gitraw"
)

// bare is private to one preparation. No path, repository, environment or
// command arguments are accepted from the transport or the wire verifier.
type bare struct {
	root string
	git  string
}

func newBare(ctx context.Context, format gitraw.ObjectFormat) (*bare, error) {
	if format.RawWidth() == 0 {
		return nil, ErrInvalid
	}
	git, err := exec.LookPath("git")
	if err != nil || !filepath.IsAbs(git) {
		return nil, ErrUnavailable
	}
	root, err := os.MkdirTemp("", "engram-outer-")
	if err != nil {
		return nil, ErrUnavailable
	}
	b := &bare{root: root, git: git}
	if _, err := b.run(ctx, nil, 256, "init", "--quiet", "--bare", "--template=", "--initial-branch=unused",
		"--object-format="+string(format), "."); err != nil {
		_ = b.close()
		return nil, err
	}
	return b, nil
}

func (b *bare) close() error {
	if err := os.RemoveAll(b.root); err != nil {
		return ErrUnavailable
	}
	return nil
}

func (b *bare) command(ctx context.Context, args ...string) *exec.Cmd {
	global := []string{
		"--no-pager", "--no-replace-objects", "--no-optional-locks",
		"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false",
		"-c", "core.attributesFile=" + os.DevNull, "-c", "maintenance.auto=false",
		"-c", "gc.auto=0", "-c", "protocol.allow=never",
	}
	cmd := exec.CommandContext(ctx, b.git, append(global, args...)...)
	cmd.Dir = b.root
	cmd.Env = []string{
		"LC_ALL=C", "HOME=" + b.root, "XDG_CONFIG_HOME=" + b.root,
		"GIT_DIR=.", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CONFIG_COUNT=0", "GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=", "GIT_NO_REPLACE_OBJECTS=1",
	}
	cmd.WaitDelay = time.Second
	return cmd
}

type boundedOutput struct {
	buf bytes.Buffer
	max int
}

func (w *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > w.max-w.buf.Len() {
		return 0, ErrLimit
	}
	return w.buf.Write(p)
}

func (b *bare) run(ctx context.Context, input io.Reader, limit int, args ...string) ([]byte, error) {
	cmd := b.command(ctx, args...)
	out := &boundedOutput{max: limit}
	cmd.Stdin, cmd.Stdout = input, out
	// Stderr stays on the null device, including failures.
	if err := cmd.Run(); err != nil {
		if errors.Is(err, ErrLimit) {
			return nil, ErrLimit
		}
		return nil, failure(ctx, ErrUnavailable)
	}
	return out.buf.Bytes(), ctx.Err()
}

// Write through Git and read back its entire database, including unreachable
// objects. Compare bytes as well as IDs. No staged input is a revision, path,
// filter, command line or ref controlled by the caller.
func (b *bare) roundTrip(ctx context.Context, format gitraw.ObjectFormat, want objectSet) (objectSet, error) {
	for id, obj := range want {
		out, err := b.run(ctx, bytes.NewReader(obj.Data), 65, "hash-object", "--no-filters", "-w", "-t", string(obj.Type), "--stdin")
		if err != nil {
			return nil, err
		}
		if string(out) != id+"\n" {
			return nil, ErrInvalid
		}
	}
	raw, err := b.run(ctx, nil, maxFrames, "cat-file", "--batch-all-objects", "--batch")
	if err != nil {
		return nil, err
	}
	got, err := readObjects(ctx, format, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if len(got) != len(want) {
		return nil, ErrInvalid
	}
	for id, obj := range got {
		if want[id].Type != obj.Type || !bytes.Equal(want[id].Data, obj.Data) {
			return nil, ErrInvalid
		}
	}
	return got, nil
}

// Pack only a positive list of new IDs. There is deliberately no traversal
// into the preceding history and no delta base outside this pack.
func (b *bare) pack(ctx context.Context, objects, old objectSet, scoped bool) (io.Reader, error) {
	var ids strings.Builder
	// Refuse a candidate that this host would be unable to read back. Count
	// trees and commits too, and charge shared objects only once.
	remaining := maxBytes
	count := 0
	if !scoped {
		count = len(old)
		for _, obj := range old {
			remaining -= len(obj.Data)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(objects)) {
		if previous, ok := old[id]; ok {
			if previous.Type != objects[id].Type || !bytes.Equal(previous.Data, objects[id].Data) {
				return nil, ErrInvalid
			}
			continue
		}
		if count >= maxObjects || len(objects[id].Data) > remaining {
			return nil, ErrLimit
		}
		remaining -= len(objects[id].Data)
		count++
		ids.WriteString(id + "\n")
	}
	if ids.Len() == 0 {
		return nil, ErrInvalid
	}
	pack, err := b.run(ctx, strings.NewReader(ids.String()), maxPack, "pack-objects", "--stdout",
		"--threads=1", "--window=0", "--no-reuse-delta", "--no-reuse-object", "--no-progress")
	if err != nil {
		return nil, err
	}
	return bytes.NewReader(pack), nil
}

func (c Client) stage(ctx context.Context, base history, next []Envelope, u *Update) (pack io.Reader, err error) {
	objects := make(objectSet)
	parent := u.Expected
	for i, e := range next {
		if i == 1 {
			u.Intermediate = parent
		}
		parent, err = objects.build(c.Format, parent, e)
		if err != nil {
			return nil, err
		}
	}
	u.Tip = parent
	// Verify the proposed bytes before even a private Git process sees
	// them. roundTrip subsequently matches every stored byte and object
	// identity against this exact, closed set.
	increment, err := objects.walk(ctx, c.Format, u.Tip, u.Expected)
	if err != nil {
		return nil, err
	}
	if len(increment) != len(next) || (len(next) == 2 && increment[0].ID != u.Intermediate) {
		return nil, ErrInvalid
	}
	if err := c.verify(ctx, append(base.line, increment...)); err != nil {
		return nil, err
	}
	b, err := newBare(ctx, c.Format)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := b.close(); closeErr != nil {
			pack, err = nil, closeErr
		}
	}()
	actual, err := b.roundTrip(ctx, c.Format, objects)
	if err != nil {
		return nil, err
	}
	return b.pack(ctx, actual, base.objects, IsScoped(next[0]))
}
