//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package localrepo

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/ontopix/engram/internal/encrypted/bundle"
)

// A local bundle restore can produce a pack, index and optional reverse
// index. Check the entire directory before invoking Git. Keep partial
// clones, alternates, auxiliary indexes and unexpected files out. This
// check does not supply authority or replace the raw closure audit.
func verifiedPacks(ctx context.Context, root string, settings map[string]string, entries []os.DirEntry) bool {
	width := 20
	if settings["extensions.objectformat"] == "sha256" {
		width = 32
	}
	dir := filepath.Join(root, ".git", "objects", "pack")
	limits := bundle.ScopedLimits()
	left := limits.DiskBytes
	count := limits.Objects
	files := make(map[string]os.FileInfo)
	packs := make(map[string]bool)
	for _, entry := range entries {
		name := entry.Name()
		stem, ext, ok := strings.Cut(name, ".")
		id, prefix := strings.CutPrefix(stem, "pack-")
		if !prefix || !ok || len(id) != 2*width || strings.Trim(id, "0123456789abcdef") != "" ||
			(ext != "pack" && ext != "idx" && ext != "rev") || ctx.Err() != nil {
			return false
		}
		info, err := entry.Info()
		if err != nil || !regular(info) || info.Mode().Perm()&0022 != 0 || info.Size() <= 0 || info.Size() > left {
			return false
		}
		left -= info.Size()
		files[name] = info
		packs[stem] = true
	}
	for stem := range packs {
		if files[stem+".pack"] == nil || files[stem+".idx"] == nil {
			return false
		}
		name := filepath.Join(dir, stem+".pack")
		n, ok := packHeader(name, files[stem+".pack"], width)
		if !ok || n > count {
			return false
		}
		count -= n
	}
	for stem := range packs {
		rev := "--no-rev-index"
		if files[stem+".rev"] != nil {
			rev = "--rev-index"
		}
		cmd := exec.CommandContext(ctx, Git, "--no-pager", "--no-optional-locks", "--no-lazy-fetch", "--no-replace-objects",
			"-c", "core.hooksPath=/dev/null", "-c", "protocol.allow=never", "-c", "maintenance.auto=false",
			"index-pack", "--verify", "--threads=1", rev, filepath.Join(dir, stem+".pack"))
		cmd.Dir = root
		cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1"}
		if cmd.Run() != nil {
			return false
		}
	}
	after, err := os.ReadDir(dir)
	if err != nil || len(after) != len(files) {
		return false
	}
	for _, entry := range after {
		before := files[entry.Name()]
		info, err := entry.Info()
		if err != nil || before == nil || !regular(info) || !os.SameFile(info, before) ||
			info.Mode() != before.Mode() || info.Size() != before.Size() || !info.ModTime().Equal(before.ModTime()) {
			return false
		}
	}
	return ctx.Err() == nil
}

func packHeader(name string, expected os.FileInfo, width int) (int, bool) {
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !regular(info) || !os.SameFile(expected, info) || info.Size() < int64(12+width) {
		return 0, false
	}
	var header [12]byte
	if _, err = f.ReadAt(header[:], 0); err != nil || string(header[:4]) != "PACK" {
		return 0, false
	}
	version := binary.BigEndian.Uint32(header[4:8])
	if version != 2 && version != 3 {
		return 0, false
	}
	checksum := make([]byte, width)
	if _, err = f.ReadAt(checksum, info.Size()-int64(width)); err != nil || filepath.Base(name) != "pack-"+hex.EncodeToString(checksum)+".pack" {
		return 0, false
	}
	return int(binary.BigEndian.Uint32(header[8:])), true
}
