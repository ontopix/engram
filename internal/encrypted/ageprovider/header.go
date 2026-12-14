package ageprovider

import (
	"bytes"
	"encoding/base64"
)

// Only the closed header shape of the draft is checked here. The pinned age
// executable parses the file and performs all cryptographic operations.
const (
	intro  = "age-encryption.org/v1\n"
	hybrid = "-> mlkem768x25519 "
	footer = "--- "
	// One raw base64 argument (1120 bytes), one body and one MAC (32 each).
	argumentLen = 1494
	fieldLen    = 43
	stanzaLen   = len(hybrid) + argumentLen + 1 + fieldLen + 1
	nonceLen    = 16
	tagLen      = 16
	chunkLen    = 64 << 10
	maxStanzas  = 256 + 1
)

// Call only with bounded lengths and stanza counts.
func headerSize(count int) int {
	return len(intro) + count*stanzaLen + len(footer) + fieldLen + 1
}

func encryptedSize(plain, count int) int {
	chunks := max(1, (plain+chunkLen-1)/chunkLen)
	return headerSize(count) + nonceLen + plain + chunks*tagLen
}

// StanzaCount checks binary framing only. One stanza can also be data, so
// callers must separately enforce the 2 MiB limit on signed control files
// before reading them. Decrypt enforces this again using the supplied kind.
// Compare the ring count against members + 1 once the directory is available.
func StanzaCount(ciphertext []byte) (int, error) {
	if len(ciphertext) > maxData {
		return 0, ErrLimit
	}
	n, err := countHeader(ciphertext)
	if err != nil {
		return 0, err
	}
	if n > 1 && len(ciphertext) > maxControl {
		return 0, ErrLimit
	}
	// A full chunk can itself be final. Any following chunk needs at
	// least one plaintext byte plus its tag. Only an empty file can
	// have a single tag with no plaintext.
	payload := len(ciphertext) - headerSize(n) - nonceLen
	tail := payload % (chunkLen + tagLen)
	if payload < tagLen || (payload > tagLen && tail > 0 && tail <= tagLen) {
		return 0, ErrFormat
	}
	return n, nil
}

func countHeader(b []byte) (int, error) {
	b, ok := bytes.CutPrefix(b, []byte(intro))
	if !ok {
		return 0, ErrFormat
	}
	seen := make(map[string]bool)
	for bytes.HasPrefix(b, []byte(hybrid)) {
		if len(seen) == maxStanzas {
			return 0, ErrLimit
		}
		if len(b) < stanzaLen {
			return 0, ErrFormat
		}
		arg := b[len(hybrid) : len(hybrid)+argumentLen+1]
		body := b[len(hybrid)+len(arg) : stanzaLen]
		if !validLine(arg, 1120) || !validLine(body, 32) || seen[string(arg)] {
			return 0, ErrFormat
		}
		seen[string(arg)] = true
		b = b[stanzaLen:]
	}
	mac, ok := bytes.CutPrefix(b, []byte(footer))
	if len(seen) == 0 || !ok || len(mac) < fieldLen+1 || !validLine(mac[:fieldLen+1], 32) {
		return 0, ErrFormat
	}
	return len(seen), nil
}

func validLine(line []byte, size int) bool {
	// Go's strict decoder still ignores CR and LF within an encoding.
	data := line[:len(line)-1]
	if line[len(data)] != '\n' || bytes.ContainsAny(data, "\r\n") {
		return false
	}
	var decoded [1120]byte
	n, err := base64.RawStdEncoding.Strict().Decode(decoded[:], data)
	return err == nil && n == size
}
