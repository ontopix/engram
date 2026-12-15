package checkout

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/checker"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/checkout/host"
	"github.com/ontopix/engram/internal/gitpresent"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedread"
)

type output struct {
	buf      bytes.Buffer
	limit    int
	exceeded bool
}

func (b *output) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buf.Len() {
		b.exceeded = true
		return 0, ErrLimit
	}
	return b.buf.Write(p)
}

func isolatedGit(ctx context.Context, dir string, args ...string) *exec.Cmd {
	global := []string{"--no-pager", "--no-replace-objects", "--no-optional-locks", "--no-lazy-fetch",
		"-c", "core.hooksPath=" + os.DevNull, "-c", "core.attributesFile=" + os.DevNull, "-c", "core.fsmonitor=false",
		"-c", "protocol.allow=never", "-c", "maintenance.auto=false", "-c", "gc.auto=0"}
	cmd := exec.CommandContext(ctx, host.Git, append(global, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CONFIG_COUNT=0", "GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL="}
	cmd.WaitDelay = time.Second
	return cmd
}

func run(ctx context.Context, dir string, in []byte, limit int, args ...string) ([]byte, error) {
	if host.Git == "" {
		return nil, ErrCapability
	}
	cmd := isolatedGit(ctx, dir, args...)
	buf := &output{limit: limit}
	cmd.Stdin, cmd.Stdout = bytes.NewReader(in), buf
	err := cmd.Run()
	if buf.exceeded {
		return nil, ErrLimit
	}
	if err != nil || ctx.Err() != nil {
		return nil, failure(ctx, ErrCapability)
	}
	return buf.buf.Bytes(), nil
}

func (p *inventoryPlan) write(ctx context.Context, dir, branch string) error {
	short := strings.TrimPrefix(branch, "refs/heads/")
	if short == "" || short == "HEAD" || strings.HasPrefix(short, "-") ||
		strings.Count(short, "/") > maxDepth-4 {
		return ErrInvalid
	}
	if _, err := run(ctx, dir, nil, 0, "check-ref-format", branch); err != nil {
		return err
	}
	for _, name := range []string{".git", ".git/objects", ".git/objects/info", ".git/objects/pack",
		".git/refs", ".git/refs/heads", ".git/refs/tags", ".git/info"} {
		p.entries[name] = entry{dir: true}
	}
	for name := filepath.Dir(".git/" + branch); strings.HasPrefix(name, ".git/refs/heads/"); name = filepath.Dir(name) {
		p.entries[name] = entry{dir: true}
	}
	p.entries[".git/HEAD"] = entry{exact: true, data: []byte("ref: " + branch + "\n")}
	p.entries[".git/"+branch] = entry{exact: true, data: []byte(p.tip.String() + "\n")}
	p.entries[".git/config"] = entry{}
	p.entries[".git/info/exclude"] = entry{exact: true, data: []byte(".engram/cache/\n")}
	p.entries[".git/index"] = entry{}
	if len(p.entries) > maxEntries || len(".git/"+branch) > 1024 {
		return ErrLimit
	}
	if _, err := run(ctx, dir, nil, 0, "init", "--quiet", "--template=", "--object-format="+string(p.tip.Format()), "--initial-branch="+short, "."); err != nil {
		return err
	}
	for _, pair := range [][2]string{{"core.logAllRefUpdates", "false"}, {"core.hooksPath", os.DevNull},
		{"core.attributesFile", os.DevNull}, {"core.fsmonitor", "false"}, {"core.fileMode", "true"}} {
		if _, err := run(ctx, dir, nil, 0, "config", "--local", pair[0], pair[1]); err != nil {
			return err
		}
	}
	if !host.TrustedGit() || gitpresent.Configure(ctx, dir) != nil {
		return failure(ctx, ErrCapability)
	}
	if p.packed {
		if err := p.writePacks(ctx, dir); err != nil {
			return err
		}
	} else {
		pack, err := bundle.ObjectPack(ctx, p.tip.Format(), p.objects)
		if err != nil {
			return failure(ctx, ErrInvalid)
		}
		if _, err = run(ctx, dir, pack, 0, "unpack-objects", "-q"); err != nil {
			return err
		}
	}
	if _, err := run(ctx, dir, nil, 0, "read-tree", p.tip.String()); err != nil {
		return err
	}
	if _, err := run(ctx, dir, nil, 0, "update-ref", "--no-deref", branch, p.tip.String(), ""); err != nil {
		return err
	}
	// No checkout machinery or conversion. Exclusive creates also reject
	// case/normalization aliases on the actual destination filesystem.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ErrCapability
	}
	defer root.Close()
	for _, name := range slices.Sorted(maps.Keys(p.entries)) {
		if name == "." || name == ".git" || strings.HasPrefix(name, ".git/") {
			continue
		}
		if ctx.Err() != nil {
			return failure(ctx, ErrCanceled)
		}
		e := p.entries[name]
		if e.dir {
			if root.Mkdir(name, 0700) != nil {
				return ErrChanged
			}
			continue
		}
		f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_EXCL, e.mode)
		if err != nil {
			return ErrChanged
		}
		_, err = f.Write(e.data)
		modeErr := f.Chmod(e.mode)
		if f.Close() != nil || err != nil || modeErr != nil {
			return ErrCapability
		}
	}
	return nil
}

// Only Git's local filesystem probes and the settings written here and by
// gitpresent may survive. In particular there is no include, transport,
// alternate worktree, partial clone, driver, upstream or credential config.
func (p *inventoryPlan) checkConfig(ctx context.Context, dir string) error {
	want := map[string]string{
		"core.repositoryformatversion": "0", "core.bare": "false", "core.filemode": "true",
		"core.logallrefupdates": "false", "core.hookspath": os.DevNull,
		"core.attributesfile": os.DevNull, "core.fsmonitor": "false", "core.autocrlf": "false",
		"core.sparsecheckout": "false", "core.sparsecheckoutcone": "false", "index.sparse": "false",
	}
	if p.tip.Format() == gitraw.SHA256 {
		want["core.repositoryformatversion"] = "1"
		want["extensions.objectformat"] = "sha256"
	}
	raw, err := run(ctx, dir, nil, 4096, "config", "--file", ".git/config", "--no-includes", "--null", "--list")
	if err != nil {
		return err
	}
	for len(raw) != 0 {
		pair, rest, ok := bytes.Cut(raw, []byte{0})
		key, value, found := strings.Cut(string(pair), "\n")
		if !ok || !found {
			return ErrInvalid
		}
		switch key {
		case "core.ignorecase", "core.precomposeunicode":
			if value != "true" && value != "false" {
				return ErrInvalid
			}
		default:
			if required, exists := want[key]; !exists || required != value {
				return ErrInvalid
			}
			delete(want, key)
		}
		raw = rest
	}
	if len(want) != 0 {
		return ErrInvalid
	}
	return nil
}

// Read back every object, reachable or otherwise. Compare complete raw
// frames, not just names, pack counts or the projected tip.
func (p *inventoryPlan) compareObjects(ctx context.Context, dir string) error {
	if host.Git == "" {
		return ErrCapability
	}
	w := &objectCheck{ctx: ctx, want: p.objects, seen: make(map[gitraw.OID]bool)}
	cmd := isolatedGit(ctx, dir, "cat-file", "--batch-all-objects", "--batch")
	cmd.Stdout = w
	if err := cmd.Run(); err != nil || !w.complete() {
		return failure(ctx, ErrInvalid)
	}
	return nil
}

// Check the canonical cat-file frames as they arrive. A large restored
// history must not require another full, contiguous plaintext allocation.
type objectCheck struct {
	ctx    context.Context
	want   map[gitraw.OID]gitraw.Object
	seen   map[gitraw.OID]bool
	header []byte
	body   []byte
	frame  bool
}

func (w *objectCheck) complete() bool {
	return w.ctx.Err() == nil && !w.frame && len(w.header) == 0 && len(w.seen) == len(w.want)
}

func (w *objectCheck) Write(data []byte) (int, error) {
	size := len(data)
	for len(data) != 0 {
		if w.ctx.Err() != nil {
			return size - len(data), ErrCanceled
		}
		if w.frame {
			n := min(len(data), len(w.body))
			if !bytes.Equal(data[:n], w.body[:n]) {
				return size - len(data), ErrInvalid
			}
			data, w.body = data[n:], w.body[n:]
			if len(data) == 0 {
				break
			}
			if data[0] != '\n' {
				return size - len(data), ErrInvalid
			}
			w.frame = false
			data = data[1:]
			continue
		}
		line, rest, found := bytes.Cut(data, []byte{'\n'})
		if len(w.header)+len(line) > 128 {
			return size - len(data), ErrInvalid
		}
		w.header = append(w.header, line...)
		if !found {
			break
		}
		name, _, _ := strings.Cut(string(w.header), " ")
		format := gitraw.SHA1
		if len(name) == gitraw.SHA256.HexWidth() {
			format = gitraw.SHA256
		}
		id, err := gitraw.ParseOID(format, name)
		obj, ok := w.want[id]
		if err != nil || !ok || w.seen[id] || string(w.header) != fmt.Sprintf("%s %s %d", id, obj.Type, len(obj.Data)) {
			return size - len(data), ErrInvalid
		}
		w.seen[id] = true
		w.body, w.frame, w.header = obj.Data, true, w.header[:0]
		data = rest
	}
	return size, nil
}

func (p *inventoryPlan) audit(ctx context.Context, dir, branch string) error {
	if err := p.checkConfig(ctx, dir); err != nil {
		return err
	}
	if err := p.compareObjects(ctx, dir); err != nil {
		return err
	}
	var want bytes.Buffer
	for _, name := range slices.Sorted(maps.Keys(p.entries)) {
		e := p.entries[name]
		if e.id.Valid() {
			fmt.Fprintf(&want, "10%04o %s 0\t%s\x00", e.mode.Perm(), e.id, name)
		}
	}
	got, err := run(ctx, dir, nil, want.Len(), "ls-files", "--stage", "--full-name", "-z")
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want.Bytes()) {
		return ErrInvalid
	}
	if !host.TrustedGit() {
		return ErrCapability
	}
	store, err := managedread.Open(ctx, dir)
	if err != nil {
		return failure(ctx, ErrCapability)
	}
	repo := store.Repository()
	if repo.Root != dir || repo.GitDir != filepath.Join(dir, ".git") || repo.CommonGitDir != repo.GitDir ||
		repo.HeadRef != branch || repo.Head == nil || *repo.Head != p.tip || repo.Format != p.tip.Format() {
		return ErrInvalid
	}
	// compareObjects matched every byte of the verified closure. Audit
	// the checkout-specific presentation without retaining old snapshots.
	a, err := store.InspectAcceptedState(ctx)
	if err != nil || a.Tip != p.tip || a.Validation.Status != checker.StatusComplete || a.Validation.HasErrors() {
		return failure(ctx, ErrInvalid)
	}
	return nil
}
