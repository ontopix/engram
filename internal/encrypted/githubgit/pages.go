package githubgit

import (
	"context"
	"io"
	"strconv"
	"strings"

	"github.com/ontopix/engram/internal/encrypted/outergit"
)

// Always request the advertised tip. When deepening an existing page,
// report its shallow boundary and the tip already received. The server
// may send one new boundary and must remove the exact previous one.
func deepen(r io.Reader, w io.Writer, q outergit.Page, boundary *string) error {
	request := pkt("want " + q.Tip + " no-progress ofs-delta shallow")
	if q.Shallow != "" {
		request += pkt("shallow " + q.Shallow)
	}
	request += pkt("deepen "+strconv.Itoa(q.Offset+q.Depth)) + "0000"
	if _, err := io.WriteString(w, request); err != nil {
		return outergit.ErrUnavailable
	}
	removed := false
	for i := 0; i <= 2; i++ {
		line, err := packet(r)
		if err != nil {
			return err
		}
		if line == "" {
			if (q.Shallow != "") != removed {
				return outergit.ErrInvalid
			}
			return nil
		}
		verb, id, _ := strings.Cut(line, " ")
		if !validID(id) {
			return outergit.ErrInvalid
		}
		switch {
		case verb == "shallow" && *boundary == "" && id != q.Shallow:
			*boundary = id
		case verb == "unshallow" && id == q.Shallow && !removed:
			removed = true
		default:
			return outergit.ErrInvalid
		}
	}
	return outergit.ErrInvalid
}

func (t *transport) ScopedPage(ctx context.Context, b outergit.Binding, q outergit.Page) ([]byte, error) {
	if b != t.binding || !validID(q.Tip) || !validID(q.Cursor) || q.Offset < 0 || q.Depth <= 0 || q.Depth > maxCommits ||
		q.Offset+q.Depth <= q.Offset || (q.Offset == 0) != (q.Shallow == "") || (q.Offset == 0 && q.Cursor != q.Tip) || (q.Shallow != "" && !validID(q.Shallow)) {
		return nil, outergit.ErrInvalid
	}
	call, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var boundary string
	req := readRequest{want: q.Tip, page: &q, boundary: &boundary}
	if q.Shallow != "" {
		req.have = q.Tip
	}
	_, pack, err := t.readRemote(call, req)
	if err != nil {
		return nil, err
	}
	data, err := unpack(call, pack, true)
	if err != nil {
		return nil, err
	}
	if data.commits == 0 || data.commits > q.Depth {
		return nil, outergit.ErrInvalid
	}
	id := q.Cursor
	for i := 1; i <= data.commits; i++ {
		obj, ok := data.objects[id]
		if !ok || obj.kind != "commit" || len(obj.links) < 1 {
			return nil, outergit.ErrInvalid
		}
		if i == data.commits {
			if boundary != "" && (id != boundary || i != q.Depth) || boundary == "" && len(obj.links) != 1 {
				return nil, outergit.ErrInvalid
			}
			break
		}
		if len(obj.links) != 2 {
			return nil, outergit.ErrInvalid
		}
		id = obj.links[1].id
	}
	return data.frames, nil
}
