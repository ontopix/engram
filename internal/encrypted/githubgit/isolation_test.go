//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package githubgit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/gitraw"
)

func TestStrictDestination(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")
	ctx := t.Context()
	b := binding()
	for _, url := range []string{
		"https://github.com/x/y.git", "ssh://git@github.com/x/y.git", "git@github.com.evil:x/y.git",
		"git@github.com:/x/y.git", "git@GitHub.com:x/y.git", "git@github.com:x/y", "git@github.com:x/y.git\n",
		"git@github.com:x/y%20z.git", "git@github.com:x/y'.git", "git@github.com:x/y.git?other",
		"git@github.com:x/y.git.git", "git@github.com:x/abc..git",
		"git@github.com:../x.git", "git@github.com:x/..git", "git@github.com:x/...git",
		"git@github.com:a/b/c.git", "git@github.com:-o/foo.git", "git@github.com:x/$HOME.git",
	} {
		bad := b
		bad.Destination = sha256.Sum256([]byte(url))
		if _, err := Open(ctx, url, bad, false); !errors.Is(err, outergit.ErrInvalid) {
			t.Errorf("accepted URL %q", url)
		}
	}
	for _, ref := range []string{
		"main", "refs/tags/main", "refs/heads/", "refs/heads/a..b", "refs/heads/.hidden", "refs/heads/foo.lock",
		"refs/heads/branch:tag", "refs/heads/invalid\n", "refs/heads/a//b", "refs/heads/" + strings.Repeat("x", 241),
	} {
		bad := b
		bad.Ref = ref
		if _, err := Open(ctx, testURL, bad, false); !errors.Is(err, outergit.ErrInvalid) {
			t.Errorf("accepted ref %q", ref)
		}
	}
	bad := b
	bad.Format = gitraw.SHA256
	if _, err := Open(ctx, testURL, bad, false); !errors.Is(err, outergit.ErrInvalid) {
		t.Fatal("SHA-256 admitted")
	}
	if _, err := Open(ctx, testURL+"x.git", b, true); !errors.Is(err, outergit.ErrInvalid) {
		t.Fatal("unbound repository")
	}
	if _, err := Open(ctx, testURL, b, true); !errors.Is(err, outergit.ErrUnavailable) {
		t.Fatal("missing agent accepted")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := Open(canceled, testURL, b, false); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation")
	}
}

func TestSSHCommand(t *testing.T) {
	// No SSH invocation. The synthetic Unix socket has no agent behind it.
	dir, err := os.MkdirTemp(tempRoot(), "engram-socket-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "agent")
	socket, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	t.Setenv("SSH_AUTH_SOCK", path)
	t.Setenv("GIT_SSH_COMMAND", "unsafe")
	t.Setenv("SSH_ASKPASS", "unsafe")
	t.Setenv("GIT_TRACE_PACKET", "unsafe")
	t.Setenv("HOME", dir)
	tr, err := Open(t.Context(), testURL, binding(), false)
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := tr.(*transport).command(t.Context(), "upload-pack")
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Path != "/usr/bin/ssh" || cmd.Dir != "/" || !reflect.DeepEqual(cmd.Env, []string{"LC_ALL=C", "SSH_AUTH_SOCK=" + path}) {
		t.Fatal("ambient process state")
	}
	if !slices.Equal(cmd.Args[1:3], []string{"-F", "/dev/null"}) || !slices.Equal(cmd.Args[len(cmd.Args)-2:], []string{"git@github.com", "git-upload-pack 'synthetic-owner/outer.git'"}) {
		t.Fatal("untrusted destination")
	}
	for _, arg := range []string{"-a", "-T", "-oStrictHostKeyChecking=yes", "-oBatchMode=yes", "-oIdentityFile=none", "-oIdentityAgent=SSH_AUTH_SOCK", "-oPreferredAuthentications=publickey", "-oUpdateHostKeys=no", "-oControlPath=none", "-oProxyCommand=none", "-oClearAllForwardings=yes"} {
		if !slices.Contains(cmd.Args, arg) {
			t.Errorf("missing %s", arg)
		}
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.(*transport).command(t.Context(), "receive-pack"); !errors.Is(err, outergit.ErrChanged) {
		t.Fatal("agent replaced")
	}
	if _, err := Open(t.Context(), testURL, binding(), false); !errors.Is(err, outergit.ErrUnavailable) {
		t.Fatal("regular file as agent")
	}
}

func TestNoAmbientRepository(t *testing.T) {
	r, foreign := fixture(t), fixture(t)
	marker := []byte("synthetic unreachable marker")
	id := bytes.TrimSpace(foreign.git(t, marker, "hash-object", "-w", "--stdin"))
	empty := foreign.git(t, nil, "cat-file", "--batch-all-objects", "--batch-check")
	dir := t.TempDir()
	trace := filepath.Join(dir, "trace")
	cfg := filepath.Join(dir, ".gitconfig")
	if err := os.WriteFile(cfg, []byte("[broken\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"HOME": dir, "XDG_CONFIG_HOME": dir, "GIT_CONFIG_GLOBAL": cfg, "GIT_CONFIG_SYSTEM": cfg,
		"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "include.path", "GIT_CONFIG_VALUE_0": cfg,
		"GIT_EXEC_PATH": dir, "GIT_TRACE": trace, "GIT_TRACE2_EVENT": trace, "GIT_TRACE_PACKET": trace,
		"GIT_DIR": string(foreign), "GIT_WORK_TREE": dir, "GIT_COMMON_DIR": string(foreign),
		"GIT_ALTERNATE_OBJECT_DIRECTORIES": filepath.Join(string(foreign), "objects"),
		"GIT_OBJECT_DIRECTORY":             filepath.Join(string(foreign), "objects"),
		"GIT_TEMPLATE_DIR":                 dir, "GIT_PROTOCOL": "version=2", "GIT_DEFAULT_HASH": "sha256",
		"GIT_SSH_COMMAND": cfg, "SSH_AUTH_SOCK": cfg,
	} {
		t.Setenv(key, value)
	}
	c := client(r.transport(true))
	a := create(t, c)
	frames, err := c.Transport.Objects(t.Context(), c.Binding, a.Tip)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(frames)
	if frames.Close() != nil || err != nil || bytes.Contains(got, id) || bytes.Contains(got, marker) {
		t.Fatal("foreign object in batch")
	}
	if !bytes.Equal(empty, foreign.git(t, nil, "cat-file", "--batch-all-objects", "--batch-check")) || len(foreign.git(t, nil, "for-each-ref")) != 0 {
		t.Fatal("foreign database changed")
	}
	if _, err := os.Stat(trace); !os.IsNotExist(err) {
		t.Fatal("inherited trace")
	}
}

func TestControlIsPrivateToOneOperation(t *testing.T) {
	m, err := newControl()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(m.dir)
	defer m.close()
	finish, err := m.begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.begin(); !errors.Is(err, outergit.ErrBlocked) {
		t.Fatal("concurrent connection", err)
	}
	sock, err := net.ListenUnix("unix", &net.UnixAddr{Name: m.path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	if err := finish(); err != nil || m.socket == nil {
		t.Fatal("no master", err)
	}
	finish, err = m.begin()
	if err != nil {
		t.Fatal(err)
	}
	if err = finish(); err != nil {
		t.Fatal(err)
	}
	if os.Rename(m.path, m.path+".old") != nil {
		t.Fatal("rename")
	}
	replacement, err := net.ListenUnix("unix", &net.UnixAddr{Name: m.path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.begin(); !errors.Is(err, outergit.ErrChanged) {
		t.Fatal("replaced socket admitted", err)
	}
	replacement.Close()
	sock.Close()
	if err = os.Remove(m.path + ".old"); err != nil {
		t.Fatal(err)
	}
	// Simulate OpenSSH removing an expired socket between commands.
	finish, err = m.begin()
	if err != nil || m.socket != nil {
		t.Fatal("missing socket kept", err)
	}
	if err = finish(); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(m.dir, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err = m.begin(); !errors.Is(err, outergit.ErrChanged) {
		t.Fatal("public directory admitted")
	}
	if err = os.Chmod(m.dir, 0700); err != nil {
		t.Fatal(err)
	}
	m.close()
	if _, err = os.Stat(m.dir); !os.IsNotExist(err) {
		t.Fatal("private directory leaked")
	}
	if _, err = m.begin(); !errors.Is(err, outergit.ErrChanged) {
		t.Fatal("closed master reused")
	}
}

func TestOperationChecksAgentAndControlBeforeSSH(t *testing.T) {
	dir, err := os.MkdirTemp(tempRoot(), "engram-agent-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "agent")
	sock, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer sock.Close()
	t.Setenv("SSH_AUTH_SOCK", path)
	var paths []string
	for range 2 {
		tr, closeOp, err := OpenOperation(t.Context(), testURL, binding(), false)
		if err != nil {
			t.Fatal(err)
		}
		defer closeOp()
		cmd, err := tr.(*transport).command(t.Context(), "upload-pack")
		if err != nil || cmd.Path != "/usr/bin/ssh" || !slices.Contains(cmd.Args, "-oControlMaster=auto") ||
			!slices.Contains(cmd.Args, "-oControlPersist=12s") || !slices.Contains(cmd.Args, "-oStrictHostKeyChecking=yes") {
			t.Fatal("missing SSH constraints", err)
		}
		for _, arg := range cmd.Args {
			if p, ok := strings.CutPrefix(arg, "-oControlPath="); ok {
				if !filepath.IsAbs(p) || filepath.Dir(filepath.Dir(p)) != tempRoot() {
					t.Fatal("unsafe master path")
				}
				paths = append(paths, p)
			}
		}
	}
	if len(paths) != 2 || paths[0] == paths[1] {
		t.Fatal("shared control path")
	}
	m, err := newControl()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(m.dir)
	if err = os.Symlink(path, m.path); err != nil {
		t.Fatal(err)
	}
	if _, err = m.begin(); !errors.Is(err, outergit.ErrChanged) {
		t.Fatal("accepted foreign control path")
	}
	m.close()
	if _, err = os.Lstat(m.path); err != nil {
		t.Fatal("closed an unowned socket")
	}
}
