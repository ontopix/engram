package githubgit

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/encrypted/outergit"
)

// Use smart Git v0 directly over SSH. This lets us cap the remote's
// bytes before Git decodes them and send the exact inspected pack.
// A diagnostic (including a move notice) invalidates the exchange.
type rejectDiagnostic struct{ cancel context.CancelFunc }

func (w rejectDiagnostic) Write([]byte) (int, error) {
	w.cancel()
	return 0, outergit.ErrUnavailable
}

func (t *transport) exchange(ctx context.Context, verb string, allowStatusFlush bool, use func(context.Context, io.Reader, io.Writer) error) (result error) {
	if t.begin != nil {
		finish, err := t.begin()
		if err != nil {
			return err
		}
		defer func() {
			if err := finish(); err != nil {
				result = err
			}
		}()
	}
	call, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd, err := t.command(call, verb)
	if err != nil {
		return err
	}
	cmd.Stderr = rejectDiagnostic{cancel}
	cmd.WaitDelay = time.Second
	in, err := cmd.StdinPipe()
	if err != nil {
		return outergit.ErrUnavailable
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return outergit.ErrUnavailable
	}
	if cmd.Start() != nil {
		return failure(ctx, outergit.ErrUnavailable)
	}
	stop := context.AfterFunc(call, func() {
		in.Close()
		out.Close()
	})
	defer stop()
	err = use(call, out, in)
	closeErr := in.Close()
	if err == nil {
		// GitHub can terminate a successful report-status with a second
		// flush. Only a fully verified update may consume it. A fifth byte
		// proves surplus output without buffering an unbounded response.
		tail, end := io.ReadAll(io.LimitReader(out, 5))
		if end != nil || closeErr != nil || len(tail) != 0 && (!allowStatusFlush || string(tail) != "0000") {
			err = outergit.ErrUnavailable
		}
	}
	if err != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	if waitErr != nil || call.Err() != nil {
		return outergit.ErrUnavailable
	}
	return nil
}

// Packet counts are also bounded. At most HEAD and the one branch,
// followed by a flush, then one NAK or two status lines and a flush.
func packet(r io.Reader) (string, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return "", outergit.ErrUnavailable
	}
	if string(header[:]) == "0000" {
		return "", nil
	}
	size, err := strconv.ParseUint(string(header[:]), 16, 16)
	if err != nil || size <= 4 {
		return "", outergit.ErrInvalid
	}
	if size > 8192 {
		return "", outergit.ErrLimit
	}
	data := make([]byte, size-4)
	if _, err := io.ReadFull(r, data); err != nil {
		return "", outergit.ErrUnavailable
	}
	line := strings.TrimSuffix(string(data), "\n")
	if line == "" || strings.ContainsAny(line, "\r\n") {
		return "", outergit.ErrInvalid
	}
	return line, nil
}

func pkt(line string) string { return fmt.Sprintf("%04x%s\n", len(line)+5, line) }

type listing struct {
	tip  string
	caps map[string]bool
}

// Only upload-pack may advertise HEAD, and only alongside its exact
// branch. Accept a lone upload flush provisionally for empty Git servers.
// receive-pack must always supply an explicit capability advertisement.
func (t *transport) discover(r io.Reader, writing bool) (listing, error) {
	line, err := packet(r)
	if err != nil {
		return listing{}, err
	}
	if line == "" && !writing {
		return listing{}, nil
	}
	first, features, ok := strings.Cut(line, "\x00")
	empty := first == zeroID+" capabilities^{}"
	if !empty {
		t.creation.Store(false)
	}
	if !ok || features == "" || strings.ContainsRune(features, 0) {
		return listing{}, outergit.ErrInvalid
	}
	a := listing{caps: make(map[string]bool)}
	for cap := range strings.SplitSeq(strings.TrimPrefix(features, " "), " ") {
		if cap == "" || a.caps[cap] || strings.ContainsAny(cap, "\t\v\f") {
			return listing{}, outergit.ErrInvalid
		}
		if strings.HasPrefix(cap, "object-format=") && cap != "object-format=sha1" ||
			strings.HasPrefix(cap, "symref=") && cap != "symref=HEAD:"+t.binding.Ref {
			return listing{}, outergit.ErrChanged
		}
		a.caps[cap] = true
	}
	if !empty {
		id, ref, _ := strings.Cut(first, " ")
		if !validID(id) {
			return listing{}, outergit.ErrInvalid
		}
		if !writing && ref == "HEAD" {
			next, err := packet(r)
			if err != nil {
				return listing{}, err
			}
			if next != id+" "+t.binding.Ref {
				return listing{}, outergit.ErrChanged
			}
		} else if ref != t.binding.Ref {
			return listing{}, outergit.ErrChanged
		}
		a.tip = id
	}
	last, err := packet(r)
	if err != nil {
		return listing{}, err
	}
	if last != "" {
		t.creation.Store(false)
		return listing{}, outergit.ErrChanged
	}
	return a, nil
}

// A scoped request selects the advertised tip on this same connection.
// Only an authenticated local prefix may supply a have.
type readRequest struct {
	want, have string
	scoped     bool
	page       *outergit.Page
	boundary   *string
}

func (t *transport) readRemote(ctx context.Context, req readRequest) (string, []byte, error) {
	var tip string
	var pack []byte
	err := t.exchange(ctx, "upload-pack", false, func(_ context.Context, r io.Reader, w io.Writer) error {
		a, err := t.discover(r, false)
		if err != nil {
			return err
		}
		tip = a.tip
		if req.scoped && tip == "" {
			return outergit.ErrChanged
		}
		if (!req.scoped && req.want == "") || (req.scoped && req.have == tip) {
			if _, err := io.WriteString(w, "0000"); err != nil {
				return outergit.ErrUnavailable
			}
			return nil
		}
		if !req.scoped && tip != req.want {
			return outergit.ErrChanged
		}
		if !a.caps["no-progress"] || !a.caps["ofs-delta"] {
			return outergit.ErrUnavailable
		}
		// No thin pack, sidebands or tags. An incremental
		// request needs an exact acknowledgment of the retained commit.
		request := pkt("want "+tip+" no-progress ofs-delta") + "0000"
		if q := req.page; q != nil {
			if !a.caps["shallow"] {
				return outergit.ErrUnavailable
			}
			if err = deepen(r, w, *q, req.boundary); err != nil {
				return err
			}
			request = ""
		}
		ackWant := "NAK"
		if req.have != "" {
			request += pkt("have " + req.have)
			ackWant = "ACK " + req.have
		}
		request += pkt("done")
		if _, err := io.WriteString(w, request); err != nil {
			return outergit.ErrUnavailable
		}
		if ack, err := packet(r); err != nil || ack != ackWant {
			return outergit.ErrInvalid
		}
		// A large inventory cannot fit in one bounded exchange. Stop
		// after the header instead of downloading and discarding the pack.
		var header [12]byte
		if _, err := io.ReadFull(r, header[:]); err != nil {
			return outergit.ErrInvalid
		}
		if string(header[:4]) != "PACK" || binary.BigEndian.Uint32(header[4:8]) != 2 {
			return outergit.ErrInvalid
		}
		if binary.BigEndian.Uint32(header[8:]) > maxObjects {
			return outergit.ErrLimit
		}
		pack, err = io.ReadAll(io.LimitReader(io.MultiReader(bytes.NewReader(header[:]), r), maxPack+1))
		if err != nil {
			return outergit.ErrUnavailable
		}
		if len(pack) > maxPack {
			return outergit.ErrLimit
		}
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	return tip, pack, nil
}

type publication struct {
	update    outergit.Update
	pack      []byte
	release   func(context.Context) ([]byte, error)
	attempted bool
	moved     bool
}

// A nil publication is a read-only probe for explicit absence. A real update
// compares in the same receive session and carries exactly one old/new/ref
// command. The service must still atomically enforce the supplied old ID.
func (t *transport) writeRemote(ctx context.Context, p *publication) error {
	return t.exchange(ctx, "receive-pack", p != nil, func(call context.Context, r io.Reader, w io.Writer) error {
		a, err := t.discover(r, true)
		if err != nil {
			return err
		}
		if !a.caps["report-status"] {
			return outergit.ErrUnavailable
		}
		if p == nil {
			if a.tip != "" {
				return outergit.ErrChanged
			}
			if _, err := io.WriteString(w, "0000"); err != nil {
				return outergit.ErrUnavailable
			}
			return nil
		}
		u := p.update
		if a.tip != u.Expected {
			if a.tip != "" && u.Expected != "" && p.release != nil {
				// End this session without a command. An incomplete listing
				// or a failed flush is never evidence for a retry.
				if _, err := io.WriteString(w, "0000"); err != nil {
					return outergit.ErrUnavailable
				}
				p.moved = true
				return nil
			}
			return outergit.ErrChanged
		}
		if p.release != nil {
			p.pack, err = p.release(call)
			if err != nil {
				return err
			}
			if call.Err() != nil || len(p.pack) == 0 {
				return outergit.ErrBlocked
			}
		}
		old := u.Expected
		if old == "" {
			old = zeroID
		}
		request := pkt(old+" "+u.Tip+" "+u.Ref+"\x00 report-status") + "0000"
		if _, err := io.WriteString(w, request); err != nil {
			return outergit.ErrUnavailable
		}
		p.attempted = true
		if n, err := w.Write(p.pack); err != nil || n != len(p.pack) {
			return outergit.ErrUncertain
		}
		for _, expected := range []string{"unpack ok", "ok " + u.Ref, ""} {
			if reply, err := packet(r); err != nil || reply != expected {
				return outergit.ErrUncertain
			}
		}
		return nil
	})
}
