//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/encrypted/labsign"
	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/encrypted/wire"
	"github.com/ontopix/engram/internal/pubkeys"
)

// The outer repository has one format and a fixed layout. No file names,
// inner object IDs, author names, messages or private scope labels appear
// here. Verification keys and the number and sizes of boxes are observable.
type signer struct {
	Pair string
	Key  [ed25519.PublicKeySize]byte
}

func signing(k pubkeys.Key) signer {
	return signer{k.Fingerprint(), [ed25519.PublicKeySize]byte(k.Signing)}
}

func writers(tree *pubkeys.Tree) []signer {
	out := make([]signer, 0)
	for _, k := range tree.Effective("") {
		out = append(out, signing(k))
	}
	return out
}

type record struct {
	Channel, Destination, Ref string
	Number                    int
	Parent, Previous          string
	Author                    signer
	Roots                     []signer
	Payload                   string
}

const prefix = outergit.ScopedProfile + "\n"
const (
	chunkSize  = 32 << 20
	maxPacket  = 96 << 20
	maxBoxes   = 256
	maxArchive = (2 << 20) + 128
)

func (r record) binding() bundle.Binding {
	policy, _ := json.Marshal(r.Roots)
	return bundle.Binding{Channel: r.Channel, Policy: hash(policy), Writer: hash(r.Author.Key[:])}
}

type box struct {
	ring, data, archive []byte
}
type publication struct {
	record
	boxes      []box
	id, digest string
}
type history []publication

func (h history) last() publication {
	if len(h) > 0 {
		return h[len(h)-1]
	}
	return publication{}
}
func (h history) index(id string) int {
	for i := range h {
		if h[i].id == id {
			return i
		}
	}
	return -1
}

func (h history) next(b outergit.Binding, author signer, tree *pubkeys.Tree) (record, error) {
	last := h.last()
	r := record{Channel: last.Channel, Destination: hex.EncodeToString(b.Destination[:]), Ref: b.Ref,
		Number: last.Number + 1, Parent: last.id, Previous: last.digest, Author: author, Roots: writers(tree)}
	if len(r.Roots) == 0 {
		return record{}, ErrAccess
	}
	permitted := last.Roots
	if len(h) == 0 {
		var id [16]byte
		rand.Read(id[:])
		r.Channel = hex.EncodeToString(id[:])
		permitted = r.Roots
	}
	if !slices.Contains(permitted, author) {
		return record{}, ErrAccess
	}
	return r, nil
}

// Encode lengths as four-byte big-endian integers. The signature covers
// this exact framing, including order and count, before decryption.
func (s *session) sign(r record, boxes []box) (outergit.Envelope, error) {
	if len(boxes) < 1 || len(boxes) > maxBoxes {
		return outergit.Envelope{}, ErrLimit
	}
	packet := binary.BigEndian.AppendUint32(nil, uint32(len(boxes)))
	for _, b := range boxes {
		for _, p := range [][]byte{b.ring, b.data} {
			if len(p) == 0 || len(p) > maxPacket-len(packet)-4 {
				return outergit.Envelope{}, ErrLimit
			}
			packet = binary.BigEndian.AppendUint32(packet, uint32(len(p)))
			packet = append(packet, p...)
		}
	}
	// Optional, strictly increasing sidecar indices. The signed payload
	// digest includes the complete trailer. Old readers reject extra bytes.
	for i, b := range boxes {
		if len(b.archive) == 0 {
			continue
		}
		if len(b.archive) > maxArchive || len(b.archive) > maxPacket-len(packet)-8 {
			return outergit.Envelope{}, ErrLimit
		}
		packet = binary.BigEndian.AppendUint32(packet, uint32(i))
		packet = binary.BigEndian.AppendUint32(packet, uint32(len(b.archive)))
		packet = append(packet, b.archive...)
	}
	r.Payload = hash(packet)
	body, err := json.Marshal(r)
	if err != nil {
		return outergit.Envelope{}, ErrTrust
	}
	raw := append([]byte(prefix), body...)
	e := outergit.Envelope{Kind: outergit.Data, Record: raw, Signature: ed25519.Sign(s.keys.Writer, labsign.ControlDigest(raw)), Payloads: map[string][]byte{}}
	for len(packet) > 0 {
		n := min(len(packet), chunkSize)
		e.Payloads[part(len(e.Payloads))] = packet[:n:n]
		packet = packet[n:]
	}
	return e, nil
}

func part(i int) string { return fmt.Sprintf("parts/%08d", i) }

func decodePacket(raw []byte) ([]box, error) {
	if len(raw) < 4 || len(raw) > maxPacket {
		return nil, ErrLimit
	}
	count := binary.BigEndian.Uint32(raw)
	raw = raw[4:]
	if count < 1 || count > maxBoxes {
		return nil, ErrLimit
	}
	boxes := make([]box, count)
	for i := range boxes {
		for j, dst := range [](*[]byte){&boxes[i].ring, &boxes[i].data} {
			if len(raw) < 4 {
				return nil, ErrTrust
			}
			n := int(binary.BigEndian.Uint32(raw))
			raw = raw[4:]
			if n < 1 || n > len(raw) || j == 0 && n > 2<<20 || j == 1 && n > 64<<20 {
				return nil, ErrLimit
			}
			*dst = raw[:n:n]
			raw = raw[n:]
			stanzas, err := ageprovider.StanzaCount(*dst)
			if err != nil || stanzas < 1 || stanzas > 256 || j == 1 && stanzas != 1 {
				return nil, ErrTrust
			}
		}
	}
	for prev := -1; len(raw) != 0; {
		if len(raw) < 8 {
			return nil, ErrTrust
		}
		i, n := int(binary.BigEndian.Uint32(raw)), int(binary.BigEndian.Uint32(raw[4:]))
		raw = raw[8:]
		if i <= prev || i >= len(boxes) || n < 28 || n > maxArchive || n > len(raw) {
			return nil, ErrTrust
		}
		boxes[i].archive = raw[:n:n]
		raw = raw[n:]
		prev = i
	}
	return boxes, nil
}

func canonical(data []byte, out any) bool {
	if json.Unmarshal(data, out) != nil {
		return false
	}
	again, err := json.Marshal(out)
	defer clear(again)
	return err == nil && bytes.Equal(data, again)
}
func identifier(x string, size int) bool {
	return len(x) == size && strings.Trim(x, "0123456789abcdef") == "" && strings.Trim(x, "0") != ""
}

// Authenticate against the PREVIOUS root set. At genesis the signer is
// compared to the independently supplied .pub pair, never just a key in
// the incoming record. SHA-256 links complement the Git parent links.
func (s *session) verify(ctx context.Context, b outergit.Binding, line []outergit.Entry) (history, error) {
	return s.verifyAfter(ctx, b, line, nil, false)
}

// A restored line has already been authenticated by the private cache.
// Otherwise prior is the exact previously authenticated outer prefix.
func (s *session) verifyAfter(ctx context.Context, b outergit.Binding, line []outergit.Entry, prior history, restored bool) (history, error) {
	if len(line) == 0 || len(prior) > len(line) || b != s.binding() {
		return nil, ErrTrust
	}
	out := slices.Clip(prior)
	var controls []labsign.Control
	var points [][32]byte
	validated := map[[32]byte]bool{}
	for i := len(prior); i < len(line); i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		e := line[i]
		prev := out.last()
		var r record
		if !outergit.IsScoped(e.Envelope) || !canonical(e.Record[len(prefix):], &r) ||
			r.Number < 1 || r.Ref != b.Ref || r.Destination != hex.EncodeToString(b.Destination[:]) ||
			!identifier(r.Channel, 32) || r.Parent != e.Parent ||
			len(r.Roots) < 1 || len(r.Roots) > 256 {
			return nil, ErrTrust
		}
		// A non-genesis start is possible only for the single, AEAD-sealed
		// tip at the exact persisted observation. Verify every new link below.
		if restored && i == 0 && r.Number > 1 {
			if len(line) != 1 || e.ID != s.state.Pin || !identifier(r.Previous, 64) || !identifier(r.Parent, b.Format.HexWidth()) {
				return nil, ErrTrust
			}
		} else if r.Number != prev.Number+1 || r.Parent != prev.id || r.Previous != prev.digest {
			return nil, ErrTrust
		} else if i == 0 {
			if r.Author != s.state.Anchor || !slices.Contains(r.Roots, r.Author) {
				return nil, ErrTrust
			}
		} else if r.Channel != prev.Channel || !slices.Contains(prev.Roots, r.Author) {
			return nil, ErrTrust
		}
		if !restored {
			controls = append(controls, labsign.Control{Key: r.Author.Key, Body: e.Record, Signature: e.Signature})
		}
		seen := map[[32]byte]bool{}
		for j, k := range r.Roots {
			if !identifier(k.Pair, 64) || j > 0 && r.Roots[j-1].Pair >= k.Pair || seen[k.Key] {
				return nil, ErrTrust
			}
			if !restored && !validated[k.Key] {
				points = append(points, k.Key)
			}
			validated[k.Key] = true
			seen[k.Key] = true
		}
		raw := e.Payloads[part(0)]
		if len(e.Payloads) > 1 {
			// A scratch page can already contain the entire packet
			// contiguously. Never append into borrowed or read-only memory.
			end := len(raw)
			contiguous := true
			for j := 1; j < len(e.Payloads); j++ {
				b := e.Payloads[part(j)]
				if len(b) == 0 || end+len(b) > cap(raw) || &raw[:cap(raw)][end] != &b[0] {
					contiguous = false
					break
				}
				end += len(b)
			}
			if contiguous {
				raw = raw[:end:end]
			} else {
				raw = nil
				for j := range len(e.Payloads) {
					raw = append(raw, e.Payloads[part(j)]...)
				}
			}
		}
		if hash(raw) != r.Payload {
			return nil, ErrTrust
		}
		boxes, err := decodePacket(raw)
		if err != nil {
			return nil, err
		}
		if n, err := ageprovider.StanzaCount(boxes[0].ring); err != nil || n != len(r.Roots) {
			return nil, ErrTrust
		}
		digest := hash(append(bytes.Clone(e.Record), e.Signature...))
		out = append(out, publication{r, boxes, e.ID, digest})
	}
	if len(controls) > 0 {
		if err := s.profile.VerifyControls(ctx, controls, points); err != nil {
			if err == wire.ErrCapability {
				return nil, capPointRecords
			}
			return nil, ErrTrust
		}
	}
	return out, nil
}
