package ageprovider

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

// These are syntax fixtures only. There is deliberately no valid MAC or
// encrypted content. Real authentication is covered in native_test.go.
func framing(n int) []byte {
	var buf bytes.Buffer
	buf.WriteString(intro)
	for i := range n {
		arg := make([]byte, 1120)
		arg[0], arg[1] = byte(i), byte(i>>8)
		buf.WriteString(hybrid + base64.RawStdEncoding.EncodeToString(arg) + "\n")
		buf.WriteString(strings.Repeat("A", fieldLen) + "\n")
	}
	buf.WriteString(footer + strings.Repeat("A", fieldLen) + "\n")
	buf.Write(make([]byte, nonceLen+tagLen))
	return buf.Bytes()
}

func TestClosedStanzas(t *testing.T) {
	for _, n := range []int{1, 2, maxStanzas} {
		c := framing(n)
		if got, err := StanzaCount(c); err != nil || got != n || len(c) != encryptedSize(0, n) {
			t.Fatalf("bad count at %d", n)
		}
	}
	if _, err := StanzaCount(framing(maxStanzas + 1)); err != ErrLimit {
		t.Fatal("accepted oversized stanza list")
	}
	c := framing(3)
	// Every replacement preserves the line length. No unknown or ignored
	// recipient may slip through, including one after a usable stanza.
	for _, name := range []string{"X25519", "scrypt", "ssh-ed25519", "ssh-rsa", "plugin", "random-grease", "unknown", "MLKEM768X25519", "mlkem768p256"} {
		for i := range 3 {
			bad := bytes.Clone(c)
			start := len(intro) + i*stanzaLen + len("-> ")
			copy(bad[start:], name+strings.Repeat(" ", len("mlkem768x25519")-len(name)))
			checkStructuralRejection(t, bad, 3)
		}
	}
	duplicate := bytes.Clone(c)
	copy(duplicate[len(intro)+stanzaLen:], c[len(intro):len(intro)+stanzaLen])
	checkStructuralRejection(t, duplicate, 3)
	for _, extra := range []string{"-> ignored\n\n", "-> plugin arg\nYWJj\n", "-> X25519 a\nZg\n", "# comment\n", "\n"} {
		for _, i := range []int{0, 1, 3} {
			start := len(intro) + i*stanzaLen
			bad := bytes.Join([][]byte{c[:start], []byte(extra), c[start:]}, nil)
			checkStructuralRejection(t, bad, 3)
		}
	}
}

func checkStructuralRejection(t *testing.T, data []byte, expected int) {
	t.Helper()
	if n, err := StanzaCount(data); n != 0 || err != ErrFormat {
		t.Fatal("accepted malformed header")
	}
	// A zero provider cannot execute age. ErrFormat instead of ErrCapability
	// shows that the standalone gate rejected the header before invocation.
	id := []byte(privatePrefix + strings.Repeat("Q", privateLen-len(privatePrefix)))
	out, err := new(Provider).Decrypt(t.Context(), Keyring, expected, id, input(data))
	if out != nil || err != ErrFormat {
		t.Fatalf("bad input reached the process boundary: %v", err)
	}
}

func TestStrictFraming(t *testing.T) {
	c := framing(1)
	for _, bad := range [][]byte{
		nil, []byte("abc"), []byte("xyz"), framing(0), c[:headerSize(1)-1],
		[]byte("-----BEGIN AGE ENCRYPTED FILE-----\n"),
		append([]byte(" "), c...),
		bytes.Replace(c, []byte("v1\n"), []byte("v1\r\n"), 1),
		bytes.Replace(c, []byte("v1\n"), []byte("v2\n"), 1),
		bytes.Replace(c, []byte(hybrid), []byte(hybrid+" "), 1),
		bytes.Replace(c, []byte(hybrid), []byte(hybrid+"arg "), 1),
		bytes.Replace(c, []byte(footer), []byte("---\t"), 1),
	} {
		checkStructuralRejection(t, bad, 1)
	}
	for _, end := range []int{len(intro) + len(hybrid) + argumentLen, len(intro) + stanzaLen - 1, headerSize(1) - 1} {
		for _, replacement := range []byte{'=', 'B', ' ', '\r', '\n', '_', '-'} {
			bad := bytes.Clone(c)
			bad[end-1] = replacement // B has nonzero unused bits in both field sizes.
			checkStructuralRejection(t, bad, 1)
		}
		bad := bytes.Clone(c)
		bad[end] = ' '
		checkStructuralRejection(t, bad, 1)
	}
	if _, err := StanzaCount(c[:len(c)-1]); err != ErrFormat {
		t.Fatal("accepted impossibly short payload")
	}
}

func TestPayloadLengthGaps(t *testing.T) {
	// Only the very first chunk can contain a tag and no plaintext.
	// Each subsequent chunk needs at least one byte plus a 16-byte tag.
	for _, n := range []int{1, 2, maxStanzas} {
		const full = (64 << 10) + 16
		b := framing(n)
		start := len(b) - 16 // Exclude the fixture's single empty-message tag.
		b = append(b, make([]byte, 2*full+1)...)
		for _, size := range []int{16, 17, full, full + 17, 2 * full, 2*full + 17} {
			if got, err := StanzaCount(b[:start+size]); got != n || err != nil {
				t.Fatalf("rejected representable payload length %d", size)
			}
		}
		for _, base := range []int{full, 2 * full} {
			for extra := 1; extra <= 16; extra++ {
				if got, err := StanzaCount(b[:start+base+extra]); got != 0 || err != ErrFormat {
					t.Fatalf("accepted impossible payload length %d", base+extra)
				}
			}
		}
	}
}

func FuzzStanzaCount(f *testing.F) {
	f.Add(framing(1))
	f.Add(framing(2))
	f.Add([]byte(intro + hybrid))
	f.Fuzz(func(t *testing.T, b []byte) {
		n, err := StanzaCount(b)
		if err == nil && (n < 1 || n > maxStanzas || len(b) < encryptedSize(0, n)) {
			t.Fatal("unbounded stanza result")
		}
	})
}
