package githubgit

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/ontopix/engram/internal/encrypted/outergit"
)

// Match outergit's in-memory profile. Charge delta instructions and
// reconstructed objects separately, before spawning the Git decoder.
const (
	maxObjects = 4096
	maxCommits = 512
	maxData    = 96 << 20
	maxBlob    = 32 << 20
	maxFrames  = maxData + maxObjects*128
	maxPack    = maxFrames + 1<<20
)

func preflight(ctx context.Context, pack []byte, download bool) (int, error) {
	if len(pack) > maxPack {
		return 0, outergit.ErrLimit
	}
	if len(pack) < 32 || string(pack[:4]) != "PACK" || binary.BigEndian.Uint32(pack[4:8]) != 2 {
		return 0, outergit.ErrInvalid
	}
	count := int(binary.BigEndian.Uint32(pack[8:12]))
	if count == 0 {
		return 0, outergit.ErrInvalid
	}
	if count > maxObjects {
		return 0, outergit.ErrLimit
	}
	end := len(pack) - 20 // SHA-1 trailer checked by index-pack.
	r := bytes.NewReader(pack[12:end])
	offsets := make(map[int]bool)
	inflated, expanded := maxData, maxData
	for range count {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		offset := end - r.Len()
		first, err := r.ReadByte()
		if err != nil {
			return 0, outergit.ErrInvalid
		}
		size := int(first & 15)
		b := first
		for shift := 4; b&128 != 0; shift += 7 {
			if shift > 25 {
				return 0, outergit.ErrLimit
			}
			b, err = r.ReadByte()
			if err != nil {
				return 0, outergit.ErrInvalid
			}
			size |= int(b&127) << shift
		}
		kind := (first >> 4) & 7
		limit := maxBlob
		switch kind {
		case 1:
			limit = 512
		case 2:
			limit = 2048
		case 3:
		case 6, 7:
			// outergit emits only whole objects. An upload-pack may
			// use internal deltas but gets no local bases or --fix-thin.
			if !download || !deltaBase(r, kind, offset, offsets) {
				return 0, outergit.ErrInvalid
			}
		default:
			return 0, outergit.ErrInvalid
		}
		if size > min(limit, inflated) {
			return 0, outergit.ErrLimit
		}
		inflated -= size
		target, err := inflate(ctx, r, size, kind >= 6)
		if err != nil {
			return 0, err
		}
		if target > expanded {
			return 0, outergit.ErrLimit
		}
		expanded -= target
		offsets[offset] = true
	}
	if r.Len() != 0 {
		return 0, outergit.ErrInvalid
	}
	return count, ctx.Err()
}

func deltaBase(r *bytes.Reader, kind byte, offset int, offsets map[int]bool) bool {
	if kind == 7 {
		var ref [20]byte
		_, err := io.ReadFull(r, ref[:])
		return err == nil
	}
	distance := 0
	for {
		b, err := r.ReadByte()
		distance = distance<<7 | int(b&127)
		if err != nil || distance > offset {
			return false
		}
		if b&128 == 0 {
			return offsets[offset-distance]
		}
		distance++
	}
}

func inflate(ctx context.Context, r *bytes.Reader, size int, delta bool) (int, error) {
	z, err := zlib.NewReader(r)
	if err != nil {
		return 0, outergit.ErrInvalid
	}
	defer z.Close()
	// Require actual zlib EOF including checksum. Read at most one byte
	// beyond the declared size and parse both delta sizes before Git.
	in := io.LimitReader(&stream{ctx: ctx, r: z}, int64(size)+1)
	target, prefix := size, 0
	if delta {
		var head [20]byte
		prefix = min(size, len(head))
		if _, err := io.ReadFull(in, head[:prefix]); err != nil {
			return 0, failure(ctx, outergit.ErrInvalid)
		}
		sizes := bytes.NewReader(head[:prefix])
		base, e1 := binary.ReadUvarint(sizes)
		result, e2 := binary.ReadUvarint(sizes)
		if e1 != nil || e2 != nil {
			return 0, outergit.ErrInvalid
		}
		if base > maxBlob || result > maxBlob {
			return 0, outergit.ErrLimit
		}
		target = int(result)
	}
	n, err := io.Copy(io.Discard, in)
	if err != nil || int(n)+prefix != size {
		return 0, failure(ctx, outergit.ErrInvalid)
	}
	return target, nil
}

func gitCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	options := []string{
		"--no-pager", "--no-replace-objects", "--no-optional-locks",
		"-c", "core.hooksPath=/dev/null", "-c", "core.attributesFile=/dev/null",
		"-c", "core.fsmonitor=false", "-c", "gc.auto=0", "-c", "maintenance.auto=false",
		"-c", "protocol.allow=never", "-c", "core.logAllRefUpdates=false",
	}
	cmd := exec.CommandContext(ctx, gitPath(), append(options, args...)...)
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

type limitedOutput struct {
	buf   bytes.Buffer
	limit int
}

func (w *limitedOutput) Write(p []byte) (int, error) {
	if len(p) > w.limit-w.buf.Len() {
		return 0, outergit.ErrLimit
	}
	return w.buf.Write(p)
}

func local(ctx context.Context, dir string, input []byte, limit int, args ...string) ([]byte, error) {
	cmd := gitCommand(ctx, dir, args...)
	out := &limitedOutput{limit: limit}
	cmd.Stdin, cmd.Stdout = bytes.NewReader(input), out
	if cmd.Run() != nil {
		return nil, failure(ctx, outergit.ErrUnavailable)
	}
	return out.buf.Bytes(), ctx.Err()
}

// A full download must supply the entire closure of the advertised tip.
func decode(ctx context.Context, pack []byte, tip string) (*batch, error) {
	out, err := unpack(ctx, pack, true)
	if err != nil {
		return nil, err
	}
	if err := out.closure(ctx, tip); err != nil {
		return nil, err
	}
	return out, ctx.Err()
}

// Both full and incremental downloads may contain internal deltas.
// Outgoing packs must use whole objects. Resolve deltas in a fresh
// quarantine without alternates or prior objects, then enumerate the
// entire database for the caller's full or joint closure check.
func unpack(ctx context.Context, pack []byte, download bool) (out *batch, err error) {
	count, err := preflight(ctx, pack, download)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(tempRoot(), "engram-outer-pack-*")
	if err != nil {
		return nil, outergit.ErrUnavailable
	}
	defer func() {
		if os.RemoveAll(dir) != nil {
			out, err = nil, outergit.ErrUnavailable
		}
	}()
	if _, err := local(ctx, dir, nil, 256, "init", "--quiet", "--bare", "--template=", "--initial-branch=unused", "--object-format=sha1", "."); err != nil {
		return nil, err
	}
	if _, err := local(ctx, dir, pack, 128, "index-pack", "--stdin", "--threads=1"); err != nil {
		return nil, err
	}
	frames, err := local(ctx, dir, nil, maxFrames, "cat-file", "--batch-all-objects", "--batch")
	if err != nil {
		return nil, err
	}
	out = &batch{frames: frames, objects: make(map[string]object, count)}
	if err := out.inspect(ctx, count); err != nil {
		return nil, err
	}
	return out, ctx.Err()
}
