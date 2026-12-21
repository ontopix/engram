package bundle

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ontopix/engram/internal/gitraw"
)

// Keep the original offsets. index-pack --fix-thin can append objects,
// which must never be confused with objects supplied by the sender.
type inventory struct {
	offsets map[int]bool
	refs    map[gitraw.OID]bool
	end     int
}

// Preflight the wire pack before invoking Git. Bound the inflated payload
// of each entry and the declared delta result. Git alone resolves deltas,
// validates instructions, verifies the checksum and builds the index.
func inspect(ctx context.Context, pack []byte, format gitraw.ObjectFormat, l Limits) (*inventory, error) {
	width := format.RawWidth()
	if width == 0 || len(pack) < 12+width || string(pack[:4]) != "PACK" {
		return nil, ErrInvalid
	}
	version := binary.BigEndian.Uint32(pack[4:8])
	count := binary.BigEndian.Uint32(pack[8:12])
	if (version != 2 && version != 3) || count == 0 {
		return nil, ErrInvalid
	}
	if uint64(count) > uint64(l.Objects) {
		return nil, ErrLimit
	}
	inv := &inventory{offsets: make(map[int]bool), refs: make(map[gitraw.OID]bool), end: len(pack) - width}
	r := bytes.NewReader(pack[12:inv.end])
	inflated, expanded := l.ExpandedBytes, l.ExpandedBytes
	for range count {
		if ctx.Err() != nil {
			return nil, failure(ctx, ErrCanceled)
		}
		offset := inv.end - r.Len()
		kind, size, err := entryHeader(r)
		if err != nil {
			return nil, err
		}
		if size > l.ObjectBytes || size > inflated {
			return nil, ErrLimit
		}
		inflated -= size
		switch kind {
		case 1, 2, 3: // commit, tree, blob
		case 6: // OFS_DELTA must point to an earlier entry boundary.
			distance, err := baseDistance(r, offset)
			if err != nil || !inv.offsets[offset-distance] {
				return nil, ErrInvalid
			}
		case 7:
			var ref [32]byte
			if _, err := io.ReadFull(r, ref[:width]); err != nil {
				return nil, ErrInvalid
			}
			id, _ := gitraw.ParseOID(format, hex.EncodeToString(ref[:width]))
			inv.refs[id] = true
		default:
			return nil, ErrInvalid
		}
		result, err := checkInflation(ctx, r, size, kind >= 6, l.ObjectBytes)
		if err != nil {
			return nil, err
		}
		if result > expanded {
			return nil, ErrLimit
		}
		expanded -= result
		inv.offsets[offset] = true
	}
	if r.Len() != 0 {
		return nil, ErrInvalid
	}
	return inv, nil
}

func entryHeader(r *bytes.Reader) (byte, int64, error) {
	first, err := r.ReadByte()
	if err != nil {
		return 0, 0, ErrInvalid
	}
	size := int64(first & 15)
	b := first
	// A supported entry is at most 1 GiB, so five groups suffice.
	for shift := 4; b&128 != 0; shift += 7 {
		if shift > 25 {
			return 0, 0, ErrLimit
		}
		b, err = r.ReadByte()
		if err != nil {
			return 0, 0, ErrInvalid
		}
		size |= int64(b&127) << shift
	}
	return (first >> 4) & 7, size, nil
}

func baseDistance(r *bytes.Reader, offset int) (int, error) {
	var distance int64
	for {
		b, err := r.ReadByte()
		distance = distance<<7 | int64(b&127)
		if err != nil || distance > int64(offset) {
			return 0, ErrInvalid
		}
		if b&128 == 0 {
			return int(distance), nil
		}
		distance++
	}
}

func checkInflation(ctx context.Context, r *bytes.Reader, size int64, delta bool, limit int64) (int64, error) {
	z, err := zlib.NewReader(r)
	if err != nil {
		return 0, ErrInvalid
	}
	defer z.Close()
	// One byte beyond the declaration detects an overrun. Require the
	// actual zlib EOF so a bad checksum cannot be hidden by that bound.
	input := &streamReader{ctx: ctx, r: io.LimitReader(z, size+1), left: size}
	result := size
	if delta {
		var head [20]byte
		n, err := io.ReadFull(input, head[:min(size, 20)])
		if err != nil {
			return 0, failure(ctx, ErrInvalid)
		}
		sizes := bytes.NewReader(head[:n])
		base, err := binary.ReadUvarint(sizes)
		if err != nil {
			return 0, ErrInvalid
		}
		target, err := binary.ReadUvarint(sizes)
		if err != nil {
			return 0, ErrInvalid
		}
		if base > uint64(limit) || target > uint64(limit) {
			return 0, ErrLimit
		}
		result = int64(target)
	}
	if _, err := io.Copy(io.Discard, input); err != nil || input.left != 0 {
		return 0, failure(ctx, ErrInvalid)
	}
	return result, nil
}

// The only pre-existing objects in db belong to the already audited base.
// Neither a local checkout nor another range is available to index-pack.
func (inv *inventory) index(ctx context.Context, db database, pack []byte, format gitraw.ObjectFormat, prefix objects) (map[gitraw.OID]bool, error) {
	status, err := db.run(ctx, bytes.NewReader(pack), 128, "index-pack", "--stdin", "--fix-thin", "--threads=1")
	if err != nil {
		return nil, failure(ctx, ErrInvalid)
	}
	hash, ok := strings.CutPrefix(strings.TrimSuffix(string(status), "\n"), "pack\t")
	if _, err := gitraw.ParseOID(format, hash); !ok || err != nil {
		return nil, ErrCapability
	}
	file, err := os.Open(filepath.Join(string(db), "objects", "pack", "pack-"+hash+".idx"))
	if err != nil {
		return nil, ErrCapability
	}
	defer file.Close()
	out, err := db.run(ctx, file, int64(len(inv.offsets)+len(inv.refs))*128, "show-index", "--object-format="+string(format))
	if err != nil {
		return nil, err
	}
	sent := make(map[gitraw.OID]bool)
	added := make(map[gitraw.OID]bool)
	for line := range strings.SplitSeq(strings.TrimSuffix(string(out), "\n"), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return nil, ErrInvalid
		}
		offset, err := strconv.Atoi(fields[0])
		id, idErr := gitraw.ParseOID(format, fields[1])
		if err != nil || idErr != nil || sent[id] || added[id] {
			return nil, ErrInvalid
		}
		_, old := prefix[id]
		switch {
		case inv.offsets[offset] && !old:
			delete(inv.offsets, offset)
			sent[id] = true
		case offset >= inv.end && old && inv.refs[id]:
			added[id] = true
		default:
			return nil, ErrInvalid
		}
	}
	if len(inv.offsets) != 0 {
		return nil, ErrInvalid
	}
	for id := range inv.refs {
		if !sent[id] && !added[id] {
			return nil, ErrInvalid
		}
	}
	return sent, nil
}
