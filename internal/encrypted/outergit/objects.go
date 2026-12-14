package outergit

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1" // Git object identity only, never authentication.
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"strconv"
	"strings"

	"github.com/ontopix/engram/internal/gitraw"
)

// Fixed local caps for the in-memory synthetic experiment (§4.5). In addition
// to the raw data budget, allow at most 128 bytes of framing per object.
const (
	maxObjects = 4096
	maxCommits = 512
	maxBytes   = 96 << 20
	maxFrames  = maxBytes + maxObjects*128
	maxPack    = maxFrames + 1<<20
)

type objectSet map[string]gitraw.Object

func (s objectSet) put(format gitraw.ObjectFormat, kind gitraw.ObjectType, data []byte) (gitraw.OID, error) {
	oid, err := objectID(format, kind, data)
	if err != nil {
		return gitraw.OID{}, err
	}
	id := oid.String()
	if old, ok := s[id]; ok && (old.Type != kind || !bytes.Equal(old.Data, data)) {
		return gitraw.OID{}, ErrInvalid
	}
	s[id] = gitraw.Object{OID: oid, Type: kind, Data: data}
	return oid, nil
}

func objectID(format gitraw.ObjectFormat, kind gitraw.ObjectType, data []byte) (gitraw.OID, error) {
	var h hash.Hash
	switch format {
	case gitraw.SHA1:
		h = sha1.New()
	case gitraw.SHA256:
		h = sha256.New()
	default:
		return gitraw.OID{}, ErrInvalid
	}
	fmt.Fprintf(h, "%s %d\x00", kind, len(data))
	h.Write(data)
	id := hex.EncodeToString(h.Sum(nil))
	oid, err := gitraw.ParseOID(format, id)
	if err != nil || strings.Trim(id, "0") == "" {
		return gitraw.OID{}, ErrInvalid
	}
	return oid, nil
}

func readObjects(ctx context.Context, format gitraw.ObjectFormat, src io.Reader) (objectSet, error) {
	s, err := readFrames(ctx, format, src)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// Only a fully framed batch can supply evidence. A hash mismatch poisons
// the whole batch for acceptance. Keep the claimed ID unavailable, including
// for parent traversal, but finish checking independent frames so a corrupt
// suffix tree or blob cannot hide a provable administrative prefix.
func readFrames(ctx context.Context, format gitraw.ObjectFormat, src io.Reader) (objectSet, error) {
	r := bufio.NewReaderSize(io.LimitReader(src, maxFrames+1), 128)
	s := make(objectSet)
	var batchErr error
	remaining := maxBytes
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line, err := r.ReadSlice('\n')
		if err == io.EOF && len(line) == 0 {
			return s, batchErr
		}
		if err != nil || len(line) >= 128 {
			return nil, failure(ctx, ErrInvalid)
		}
		if len(s) >= maxObjects {
			return nil, ErrLimit
		}
		id, fields, _ := strings.Cut(string(line[:len(line)-1]), " ")
		kind, length, _ := strings.Cut(fields, " ")
		n, err := strconv.ParseUint(length, 10, 63)
		if !validID(format, id) || err != nil || length != strconv.FormatUint(n, 10) {
			return nil, ErrInvalid
		}
		if _, ok := s[id]; ok {
			return nil, ErrInvalid
		}
		var limit uint64
		switch gitraw.ObjectType(kind) {
		case gitraw.TypeCommit:
			limit = 512
		case gitraw.TypeTree:
			limit = 2048
		case gitraw.TypeBlob:
			limit = partSize
		default:
			return nil, ErrInvalid
		}
		if n > limit || n > uint64(remaining) {
			return nil, ErrLimit
		}
		remaining -= int(n)
		data := make([]byte, int(n))
		if _, err := io.ReadFull(r, data); err != nil {
			return nil, failure(ctx, ErrInvalid)
		}
		if end, err := r.ReadByte(); err != nil || end != '\n' {
			return nil, failure(ctx, ErrInvalid)
		}
		oid, err := objectID(format, gitraw.ObjectType(kind), data)
		if err != nil || oid.String() != id {
			s[id] = gitraw.Object{}
			batchErr = ErrInvalid
			continue
		}
		s[id] = gitraw.Object{OID: oid, Type: gitraw.ObjectType(kind), Data: data}
	}
}
