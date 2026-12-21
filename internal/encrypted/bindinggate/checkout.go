//go:build darwin && arm64 && !ios

package bindinggate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/ontopix/engram/internal/encrypted/checkout"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/gitraw"
)

type observation struct {
	installation, branch [32]byte
}

// E4 supplies the canonical, private parent and path commitment. Also bind
// the installed directories and local config. A commit can replace a loose
// ref and the index. Neither the accepted tip nor the working draft forms
// part of this persistent identity. The caller verifies the exact tip anew.
func inspect(ctx context.Context, p Pin, tip string) (observation, error) {
	var zero observation
	if !id(tip, gitraw.ObjectFormat(p.Target.Inner).HexWidth()) {
		return zero, ErrBinding
	}
	dest, err := checkout.DestinationID(p.Path)
	if err != nil || dest != p.Target.Checkout || ctx.Err() != nil {
		return zero, ErrBinding
	}
	git := filepath.Join(p.Path, ".git")
	h := sha256.New()
	fmt.Fprintf(h, "bindinggate/physical/v1\x00%s\x00", dest)
	for _, path := range []string{p.Path, git, filepath.Join(git, "objects"), filepath.Join(git, "refs"), filepath.Join(git, "refs/heads")} {
		info, ok := directory(path)
		if !ok || path == p.Path && info.Mode() != os.ModeDir|0700 {
			return zero, ErrBinding
		}
		identity(h, info)
	}
	// Require a standalone loose-files installation. A gitfile, private
	// worktree config, old-style remote, shared repository or unfinished
	// config/ref update cannot be interpreted as an unconfigured checkout.
	for _, sub := range []string{"objects/info", "objects/pack"} {
		if _, ok := directory(filepath.Join(git, sub)); !ok {
			return zero, ErrBinding
		}
	}
	for _, name := range []string{
		"commondir", "gitdir", "worktrees", "config.worktree", "config.worktree.lock", "config.lock",
		"branches", "remotes", "refs/remotes", "refs/replace", "packed-refs",
		"objects/info/alternates", "objects/info/http-alternates", "shallow",
		"HEAD.lock", p.Target.Branch + ".lock",
	} {
		if _, err := os.Lstat(filepath.Join(git, name)); !os.IsNotExist(err) {
			return zero, ErrBinding
		}
	}
	if !empty(filepath.Join(git, "objects/pack")) {
		return zero, ErrBinding
	}
	branchDir := filepath.Join(git, "refs/heads")
	parts := strings.Split(strings.TrimPrefix(p.Target.Branch, "refs/heads/"), "/")
	for _, part := range parts[:len(parts)-1] {
		branchDir = filepath.Join(branchDir, part)
		if _, ok := directory(branchDir); !ok {
			return zero, ErrBinding
		}
	}
	// A replacement loose ref at the very same tip must invalidate a
	// decision. Compare file identities separately from the installation
	// so an explicitly authorized post-commit check can follow a new tip.
	branch := sha256.New()
	if string(readFile(filepath.Join(git, "HEAD"), wireRefLimit, branch)) != "ref: "+p.Target.Branch+"\n" ||
		string(readFile(filepath.Join(git, p.Target.Branch), 65, branch)) != tip+"\n" {
		return zero, ErrBinding
	}
	// Presence is only a topology check. History and object verification
	// belong to the controller's managed audit.
	fanout := filepath.Join(git, "objects", tip[:2])
	if _, ok := directory(fanout); !ok {
		return zero, ErrBinding
	}
	if _, ok := regular(filepath.Join(fanout, tip[2:])); !ok {
		return zero, ErrBinding
	}

	config := readFile(filepath.Join(git, "config"), 8192, h)
	if !validConfig(ctx, config, gitraw.ObjectFormat(p.Target.Inner)) {
		return zero, ErrBinding
	}
	h.Write(config)
	return observation{[32]byte(h.Sum(nil)), [32]byte(branch.Sum(nil))}, nil
}

const wireRefLimit = wire.MaxRefBytes + 6 // "ref: " and LF

func owned(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Ino != 0 && st.Birthtimespec.Sec > 0 && st.Uid == uint32(os.Geteuid()) &&
		info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0022) == 0
}

func identity(w io.Writer, info os.FileInfo) {
	stat := info.Sys().(*syscall.Stat_t)
	fmt.Fprintf(w, "%d/%d/%d/%d\x00", stat.Dev, stat.Ino, stat.Birthtimespec.Sec, stat.Birthtimespec.Nsec)
}

func directory(path string) (os.FileInfo, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || !owned(info) {
		return nil, false
	}
	const local, ignoreOwnership = 0x1000, 0x200000 // Darwin mount flags
	var fs syscall.Statfs_t
	return info, syscall.Statfs(path, &fs) == nil && fs.Flags&(local|ignoreOwnership) == local
}

func regular(path string) (os.FileInfo, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || !owned(info) ||
		info.Sys().(*syscall.Stat_t).Nlink != 1 || info.Size() <= 0 {
		return nil, false
	}
	return info, true
}

func readFile(path string, limit int64, evidence io.Writer) []byte {
	info, ok := regular(path)
	if !ok || info.Size() > limit {
		return nil
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(raw)) != info.Size() {
		return nil
	}
	identity(evidence, opened)
	return raw
}

func empty(path string) bool {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	_, err = f.Readdirnames(1)
	return err == io.EOF
}

// Feed only bounded bytes to the system parser outside the checkout.
// No repository discovery, include expansion, ambient Git settings, trace,
// shell, templates or child diagnostics cross this boundary.
func validConfig(ctx context.Context, raw []byte, format gitraw.ObjectFormat) bool {
	if len(raw) == 0 || raw[len(raw)-1] != '\n' || !utf8.Valid(raw) || bytes.ContainsAny(raw, "\x00\r\\") {
		return false
	}
	// Git's key list omits empty sections. Reject unknown sections too,
	// including an otherwise empty [remote "..."] or [includeIf "..."].
	for line := range strings.SplitSeq(string(raw), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "[") {
			switch strings.ToLower(strings.TrimSpace(line)) {
			case "[core]", "[extensions]", "[index]", "[user]":
			default:
				return false
			}
		}
	}
	// Use the same system Git as localbare, without the xcrun launcher.
	cmd := exec.CommandContext(ctx, "/Library/Developer/CommandLineTools/usr/bin/git", "--no-pager", "--no-optional-locks", "--no-lazy-fetch",
		"config", "--file", "-", "--no-includes", "--null", "--list")
	cmd.Dir = "/"
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL="}
	cmd.WaitDelay = time.Second
	cmd.Stdin = bytes.NewReader(raw)
	var output, diag bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &diag
	if cmd.Run() != nil || diag.Len() != 0 || ctx.Err() != nil {
		return false
	}
	seen := make(map[string]string)
	for output.Len() > 0 {
		pair, err := output.ReadString(0)
		if err != nil {
			return false
		}
		key, value, ok := strings.Cut(strings.TrimSuffix(pair, "\x00"), "\n")
		if _, exists := seen[key]; !ok || exists {
			return false
		}
		seen[key] = value
		if !allowedSetting(key, value) {
			return false
		}
	}
	if seen["core.bare"] != "false" || seen["core.filemode"] != "true" {
		return false
	}
	if format == gitraw.SHA256 {
		return seen["core.repositoryformatversion"] == "1" && seen["extensions.objectformat"] == "sha256"
	}
	return format == gitraw.SHA1 && seen["core.repositoryformatversion"] == "0" && seen["extensions.objectformat"] == ""
}

// Closed union of E4's installed reader and the synthetic local writer.
// This excludes all remote, upstream, URL, credential and publication keys.
func allowedSetting(key, value string) bool {
	switch key {
	case "core.repositoryformatversion":
		return value == "0" || value == "1"
	case "extensions.objectformat":
		return value == "sha256"
	case "core.filemode":
		return value == "true"
	case "core.logallrefupdates", "core.ignorecase", "core.precomposeunicode":
		return value == "true" || value == "false"
	case "core.hookspath", "core.attributesfile":
		return value == os.DevNull
	case "core.bare", "core.autocrlf", "core.fsmonitor", "core.sparsecheckout", "core.sparsecheckoutcone", "index.sparse":
		return value == "false"
	case "user.name", "user.email":
		return strings.TrimSpace(value) != "" && !strings.ContainsAny(value, "\r\n<>") &&
			(key != "user.email" || strings.HasSuffix(value, ".invalid"))
	}
	return false
}
