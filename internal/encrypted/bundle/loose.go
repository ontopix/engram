package bundle

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1" // Git identity and pack checksum only.
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"

	"github.com/ontopix/engram/internal/gitraw"
)

// ObjectPack frames a bounded, already selected inventory for the system
// Git's unpack-objects. No refs, external bases, filenames or filters.
// Git checks the pack, then callers compare the installed raw bytes.
func ObjectPack(ctx context.Context, format gitraw.ObjectFormat, set map[gitraw.OID]gitraw.Object) ([]byte, error) {
	l := ScopedLimits()
	if len(set) == 0 || len(set) > l.Objects {
		return nil, ErrLimit
	}
	var sum hash.Hash
	switch format {
	case gitraw.SHA1:
		sum = sha1.New()
	case gitraw.SHA256:
		sum = sha256.New()
	default:
		return nil, ErrInvalid
	}
	var b bytes.Buffer
	b.WriteString("PACK")
	b.Write(binary.BigEndian.AppendUint32(nil, 2))
	b.Write(binary.BigEndian.AppendUint32(nil, uint32(len(set))))
	z, _ := zlib.NewWriterLevel(&b, zlib.BestSpeed)
	for id, obj := range set {
		if ctx.Err() != nil {
			return nil, failure(ctx, ErrCanceled)
		}
		n := len(obj.Data)
		l.ExpandedBytes -= int64(n)
		if l.ExpandedBytes < 0 || int64(n) > l.ObjectBytes {
			return nil, ErrLimit
		}
		if id != obj.OID || id.Format() != format || !id.Valid() {
			return nil, ErrHistory
		}
		sum.Reset()
		fmt.Fprintf(sum, "%s %d\x00", obj.Type, n)
		sum.Write(obj.Data)
		if hex.EncodeToString(sum.Sum(nil)) != id.String() {
			return nil, ErrHistory
		}
		var kind byte
		switch obj.Type {
		case gitraw.TypeCommit:
			kind = 1
		case gitraw.TypeTree:
			kind = 2
		case gitraw.TypeBlob:
			kind = 3
		default:
			return nil, ErrHistory
		}
		lead := kind<<4 | byte(n&15)
		for n >>= 4; n != 0; n >>= 7 {
			b.WriteByte(lead | 0x80)
			lead = byte(n & 127)
		}
		b.WriteByte(lead)
		z.Reset(&b)
		if _, err := z.Write(obj.Data); err != nil || z.Close() != nil {
			return nil, ErrCapability
		}
	}
	sum.Reset()
	sum.Write(b.Bytes())
	return sum.Sum(b.Bytes()), nil
}
