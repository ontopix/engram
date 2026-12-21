//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package localbare

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1" // Git object identity only.
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/gitraw"
)

// Match the smaller outergit synthetic profile, including joint limits on
// the old closure and new objects. Bound unreachable storage separately.
const (
	maxObjects = 4096
	maxCommits = 512
	maxBytes   = 96 << 20
	maxBlob    = 32 << 20
	maxPack    = maxBytes + maxObjects*128 + 1<<20
	maxDisk    = 128 << 20
)

func loosePath(root, id string) string {
	return filepath.Join(root, "objects", id[:2], id[2:])
}

func (c *catalog) inventory(ctx context.Context, root string, format gitraw.ObjectFormat) error {
	return c.scan(ctx, root, format, false)
}

func (c *catalog) scan(ctx context.Context, root string, format gitraw.ObjectFormat, persistent bool) error {
	c.files = make(map[string]os.FileInfo)
	dir := filepath.Join(root, "objects")
	return entries(ctx, dir, func(prefix string, info os.FileInfo) error {
		if !info.IsDir() {
			return outergit.ErrChanged
		}
		if prefix == "info" || prefix == "pack" {
			return nil
		}
		if len(prefix) != 2 {
			return outergit.ErrChanged
		}
		before := len(c.files)
		err := entries(ctx, filepath.Join(dir, prefix), func(suffix string, file os.FileInfo) error {
			id := prefix + suffix
			if !file.Mode().IsRegular() || !validID(format, id) || file.Size() < 1 {
				return outergit.ErrChanged
			}
			if file.Size() > maxDisk || (!persistent && (len(c.files) >= maxObjects || file.Size() > maxDisk-c.disk)) {
				return outergit.ErrLimit
			}
			c.files[id] = file
			c.disk += file.Size()
			return nil
		})
		if err == nil && len(c.files) == before {
			return outergit.ErrChanged
		}
		return err
	})
}

type cancelReader struct {
	ctx context.Context
	r   io.Reader
}

func (r cancelReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p[:min(len(p), 32<<10)])
}

// The emitter explicitly disables deltas. Bound every declared and actual
// expansion before handing any input to Git. Git checks the pack checksum.
func preflight(ctx context.Context, data []byte, f gitraw.ObjectFormat) (int, error) {
	end := len(data) - f.RawWidth()
	if end < 12 || string(data[:4]) != "PACK" || binary.BigEndian.Uint32(data[4:8]) != 2 {
		return 0, outergit.ErrInvalid
	}
	count := int(binary.BigEndian.Uint32(data[8:12]))
	if count == 0 {
		return 0, outergit.ErrInvalid
	}
	if count > maxObjects {
		return 0, outergit.ErrLimit
	}
	in := bytes.NewReader(data[12:end])
	remaining := maxBytes
	for range count {
		first, err := in.ReadByte()
		if err != nil {
			return 0, outergit.ErrInvalid
		}
		var limit int
		switch (first >> 4) & 7 {
		case 1:
			limit = 512
		case 2:
			limit = 2048
		case 3:
			limit = maxBlob
		default:
			return 0, outergit.ErrInvalid
		}
		size := int(first & 15)
		b := first
		for shift := 4; b&128 != 0; shift += 7 {
			if shift > 25 {
				return 0, outergit.ErrLimit
			}
			b, err = in.ReadByte()
			if err != nil {
				return 0, outergit.ErrInvalid
			}
			size |= int(b&127) << shift
		}
		if size > min(limit, remaining) {
			return 0, outergit.ErrLimit
		}
		remaining -= size
		z, err := zlib.NewReader(in)
		if err != nil {
			return 0, outergit.ErrInvalid
		}
		n, err := io.Copy(io.Discard, io.LimitReader(cancelReader{ctx, z}, int64(size)+1))
		if z.Close() != nil || err != nil || n != int64(size) {
			return 0, failure(ctx, outergit.ErrInvalid)
		}
	}
	if in.Len() != 0 {
		return 0, outergit.ErrInvalid
	}
	return count, ctx.Err()
}

type batch struct {
	bytes.Buffer
	seen  map[string]bool
	total int
}

// Git loose objects are zlib(type SP size NUL data). Never give an
// untrusted stored size to Git or use it to allocate the response. The
// outergit frame reader subsequently recomputes every advertised OID.
func (b *batch) appendFile(ctx context.Context, dir, id string, info os.FileInfo) (gitraw.ObjectType, []byte, error) {
	if info == nil || b.seen[id] {
		return "", nil, outergit.ErrInvalid
	}
	if len(b.seen) >= maxObjects {
		return "", nil, outergit.ErrLimit
	}
	compressed, err := readFile(loosePath(dir, id), info, maxBlob+1<<20)
	if err != nil {
		return "", nil, err
	}
	src := bytes.NewReader(compressed)
	z, err := zlib.NewReader(src)
	if err != nil {
		return "", nil, outergit.ErrInvalid
	}
	limit := min(maxBytes-b.total, maxBlob)
	raw, err := io.ReadAll(io.LimitReader(cancelReader{ctx, z}, int64(limit)+64))
	if z.Close() != nil || err != nil {
		return "", nil, failure(ctx, outergit.ErrInvalid)
	}
	if len(raw) >= limit+64 {
		return "", nil, outergit.ErrLimit
	}
	header, data, ok := bytes.Cut(raw, []byte{0})
	kind, length, _ := bytes.Cut(header, []byte{' '})
	if !ok || len(header) > 32 || src.Len() != 0 || string(length) != strconv.Itoa(len(data)) {
		return "", nil, outergit.ErrInvalid
	}
	switch gitraw.ObjectType(kind) {
	case gitraw.TypeCommit:
		limit = min(limit, 512)
	case gitraw.TypeTree:
		limit = min(limit, 2048)
	case gitraw.TypeBlob:
	default:
		return "", nil, outergit.ErrInvalid
	}
	if len(data) > limit {
		return "", nil, outergit.ErrLimit
	}
	// Check identities before following edges. Leave leaf verification
	// to outergit so that a corrupt suffix blob cannot hide a valid
	// administrative prefix from Receive.
	if gitraw.ObjectType(kind) != gitraw.TypeBlob {
		var actual string
		if len(id) == gitraw.SHA1.HexWidth() {
			sum := sha1.Sum(raw)
			actual = hex.EncodeToString(sum[:])
		} else {
			sum := sha256.Sum256(raw)
			actual = hex.EncodeToString(sum[:])
		}
		if actual != id {
			return "", nil, outergit.ErrInvalid
		}
	}
	b.total += len(data)
	b.seen[id] = true
	fmt.Fprintf(&b.Buffer, "%s %s\n", id, header)
	b.Write(data)
	b.WriteByte('\n')
	return gitraw.ObjectType(kind), data, nil
}

// Select by raw edges, never by walking every file in the store. A failed
// ref operation can leave loose objects behind. They are charged to the
// physical budget but are not part of this response or a later candidate.
func (c catalog) closure(ctx context.Context, dir string, format gitraw.ObjectFormat) (*batch, error) {
	return c.after(ctx, dir, format, nil)
}

func (c catalog) after(ctx context.Context, dir string, format gitraw.ObjectFormat, base *outergit.ScopedBase) (*batch, error) {
	return c.window(ctx, dir, format, base, maxCommits, false)
}

func (c catalog) window(ctx context.Context, dir string, format gitraw.ObjectFormat, base *outergit.ScopedBase, depth int, cut bool) (*batch, error) {
	out := &batch{seen: make(map[string]bool)}
	if c.tip == "" {
		return out, nil
	}
	queue := []string{c.tip}
	queued := map[string]bool{c.tip: true}
	add := func(oid gitraw.OID) {
		id := oid.String()
		if !queued[id] && !base.Has(id) {
			queue = append(queue, id)
			queued[id] = true
		}
	}
	commits := 0
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id := queue[0]
		queue = queue[1:]
		kind, data, err := out.appendFile(ctx, dir, id, c.files[id])
		if err != nil {
			return nil, err
		}
		if id == c.tip && kind != gitraw.TypeCommit {
			return nil, outergit.ErrInvalid
		}
		switch kind {
		case gitraw.TypeCommit:
			commits++
			if commits > maxCommits {
				return nil, outergit.ErrLimit
			}
			commit, err := gitraw.ParseCommit(format, data)
			if err != nil || len(commit.Parents) > 1 {
				return nil, outergit.ErrInvalid
			}
			add(commit.Tree)
			if !cut || commits < depth {
				for _, p := range commit.Parents {
					add(p)
				}
			}
		case gitraw.TypeTree:
			tree, err := gitraw.ParseTree(format, data)
			if err != nil {
				return nil, outergit.ErrInvalid
			}
			for _, file := range tree {
				if file.Mode != gitraw.ModeGitlink {
					add(file.OID)
				}
			}
		}
		if len(queued) > maxObjects {
			return nil, outergit.ErrLimit
		}
	}
	return out, nil
}
