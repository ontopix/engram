package access

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const (
	ringHeader      = "engram-keyring/v1-draft.2"
	directoryHeader = "engram-access/v1-draft.2"
)

// Read one fixed field at a time. Never split the entire plaintext or
// convert a line containing a secret to a string.
type decoder []byte

func (d *decoder) line() []byte {
	line, rest, ok := bytes.Cut(*d, []byte{'\n'})
	if !ok {
		return nil
	}
	*d = rest
	return line
}

func (d *decoder) field(name string) []byte {
	b, ok := bytes.CutPrefix(d.line(), []byte(name+" "))
	if !ok {
		return nil
	}
	return b
}

func decimal(b []byte) int64 {
	if len(b) == 0 || len(b) > 19 || len(b) > 1 && b[0] == '0' {
		return -1
	}
	for _, ch := range b {
		if ch < '0' || ch > '9' {
			return -1
		}
	}
	n, err := strconv.ParseInt(string(b), 10, 64)
	if err != nil {
		return -1
	}
	return n
}

func (d *decoder) header(format string, want Scope) error {
	if len(*d) > MaxControlBytes {
		return ErrLimit
	}
	if err := want.validate(); err != nil {
		return err
	}
	if !bytes.Equal(d.line(), []byte(format)) || !bytes.Equal(d.field("channel"), []byte(want.Channel)) ||
		decimal(d.field("revision")) != want.Revision || decimal(d.field("epoch")) != want.Epoch {
		return ErrFormat
	}
	return nil
}

func header(format string, s Scope) string {
	return fmt.Sprintf("%s\nchannel %s\nrevision %d\nepoch %d\n", format, s.Channel, s.Revision, s.Epoch)
}

// ParseDirectory requires authenticated plaintext and the independent signed
// scope. Historical expiry is checked only for the current access decision.
func (c Codec) ParseDirectory(ctx context.Context, want Scope, text []byte) (Directory, error) {
	in := decoder(text)
	if err := in.header(directoryHeader, want); err != nil {
		return Directory{}, err
	}
	d := Directory{
		Scope: want, Recipient: string(in.field("recipient")),
		Expires: decimal(in.field("expires")), Recovery: string(in.field("recovery")),
	}
	count := decimal(in.field("members"))
	if count < 0 {
		return Directory{}, ErrFormat
	}
	if count > MaxMembers {
		return Directory{}, ErrLimit
	}
	d.Members = make([]Member, count)
	for i := range d.Members {
		recipient, rest, _ := bytes.Cut(in.field("member"), []byte{' '})
		role, key, ok := bytes.Cut(rest, []byte{' '})
		if !ok || len(key) == 0 {
			return Directory{}, ErrFormat
		}
		m := Member{Recipient: string(recipient), Role: Role(role)}
		if !bytes.Equal(key, []byte("-")) {
			m.WriterKey = string(key)
		}
		d.Members[i] = m
	}
	if len(in) != 0 {
		return Directory{}, ErrFormat
	}
	if err := c.validateDirectory(ctx, d, true); err != nil {
		return Directory{}, err
	}
	return d, nil
}

// EncodeDirectory validates and sorts a private copy. Its result is private
// input to the controller's single-recipient directory encryption only.
func (c Codec) EncodeDirectory(ctx context.Context, d Directory) ([]byte, error) {
	if len(d.Members) > MaxMembers {
		return nil, ErrLimit
	}
	d = d.clone()
	if err := c.validateDirectory(ctx, d, false); err != nil {
		return nil, err
	}
	return directoryText(d)
}

// Called only after token lengths and the total recipient bytes have
// been bounded. Include every separator before allocating an output.
func directorySize(d Directory) int {
	n := len(header(directoryHeader, d.Scope)) + len("recipient \nexpires \nrecovery \nmembers \n") +
		len(d.Recipient) + len(strconv.FormatInt(d.Expires, 10)) + len(d.Recovery) + len(strconv.Itoa(len(d.Members)))
	for _, m := range d.Members {
		n += len("member   \n") + len(m.Recipient) + len(m.Role) + max(1, len(m.WriterKey))
	}
	return n
}

func directoryText(d Directory) ([]byte, error) {
	size := directorySize(d)
	if size > MaxControlBytes {
		return nil, ErrLimit
	}
	out := make([]byte, 0, size)
	out = append(out, header(directoryHeader, d.Scope)...)
	out = fmt.Appendf(out, "recipient %s\nexpires %d\nrecovery %s\nmembers %d\n",
		d.Recipient, d.Expires, d.Recovery, len(d.Members))
	for _, m := range d.Members {
		key := m.WriterKey
		if key == "" {
			key = "-"
		}
		out = fmt.Appendf(out, "member %s %s %s\n", m.Recipient, m.Role, key)
	}
	if len(out) != size {
		return nil, ErrLimit
	}
	return out, nil
}

func (c Codec) validateDirectory(ctx context.Context, d Directory, ordered bool) error {
	if err := d.Scope.validate(); err != nil {
		return err
	}
	if d.Expires < 0 || d.Recipient == d.Recovery {
		return ErrFormat
	}
	if len(d.Members) > MaxMembers || len(d.Recipient) > MaxControlBytes ||
		len(d.Recovery) > MaxControlBytes-len(d.Recipient) {
		return ErrLimit
	}
	if err := c.recipient(ctx, d.Recipient); err != nil {
		return err
	}
	if err := c.recipient(ctx, d.Recovery); err != nil {
		return err
	}
	remaining := MaxControlBytes - len(d.Recipient) - len(d.Recovery)
	writers := make(map[string]bool)
	prints := make(map[string]string)
	seen := make(map[string]bool)
	var previous string
	for _, m := range d.Members {
		if len(m.Recipient) > remaining {
			return ErrLimit
		}
		remaining -= len(m.Recipient)
		if m.Role == Recovery || m.Recipient == d.Recipient || m.Recipient == d.Recovery {
			return ErrFormat
		}
		if err := c.validateMember(ctx, m); err != nil {
			return err
		}
		if m.Role == Writer {
			if writers[m.WriterKey] {
				return ErrFormat
			}
			writers[m.WriterKey] = true
		}
		fp := hashText([]byte(m.Recipient))
		if seen[fp] || ordered && fp <= previous {
			return ErrFormat
		}
		previous, seen[fp], prints[m.Recipient] = fp, true, fp
	}
	if d.Revision == 1 && len(writers) == 0 {
		return ErrFormat
	}
	if !ordered {
		slices.SortFunc(d.Members, func(a, b Member) int {
			return strings.Compare(prints[a.Recipient], prints[b.Recipient])
		})
	}
	return checkContext(ctx)
}
