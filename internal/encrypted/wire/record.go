// Package wire implements the public framing and signature checks of the
// experimental engram-encrypted-git/v1-draft.2 profile. It does not validate
// Git objects, age ciphertexts, private directories, bundles or live authority.
// In particular, even a correctly signed history is not permission to publish.
package wire

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	Profile   = "engram-encrypted-git/v1-draft.2"
	Authorize = "authorize"
	Policy    = "policy"
	Data      = "data"

	MaxRecordBytes  = 64 << 10
	MaxRefBytes     = 1024
	MaxControlBytes = 2 << 20
	PartBytes       = 32 << 20
	MaxParts        = 32
	MaxEpoch        = 4096
	MaxWriters      = 256
)

// Error is a closed diagnostic category. Never include a path, key, caller
// error, private association or fragment of input in transport diagnostics.
type Error string

func (e Error) Error() string { return "encrypted wire: " + string(e) }

// Is also classifies unsupported profiles and budget failures as capability
// failures under section 4.5, while preserving the specific failure category.
func (e Error) Is(target error) bool {
	return target == ErrCapability && (e == ErrProfile || e == ErrLimit)
}

const (
	ErrProfile    Error = "unsupported profile"
	ErrLimit      Error = "limit exceeded"
	ErrRecord     Error = "malformed record"
	ErrFiles      Error = "invalid payloads"
	ErrBinding    Error = "binding mismatch"
	ErrLink       Error = "invalid chain linkage"
	ErrTransition Error = "invalid transition"
	ErrTarget     Error = "invalid policy target"
	ErrCapability Error = "required capability unavailable"
	ErrKey        Error = "invalid signing key"
	ErrRole       Error = "invalid signing role"
	ErrSignature  Error = "invalid signature"
	ErrDispatch   Error = "invalid update"
	ErrDeadline   Error = "expired authorization"
)

// Binding contains the independently pinned public channel and destination
// parameters. Ref is the full UTF-8 ref, not its hex representation.
type Binding struct {
	Channel, Ref, Outer string
}

// Record uses empty strings for absent links and targets. Deadline is a Unix
// second for authorize (including zero), and must be zero otherwise.
type Record struct {
	Binding
	Sequence         int64
	Parent, Previous string
	Kind             string
	Revision, Epoch  int64
	Policy, Target   string
	Deadline         int64
	Files            []File
}

type File struct {
	Path   string
	Size   int64
	SHA256 string
}

// ParseRecord checks canonical wire syntax and the kind-specific layout.
// It makes no claim about the signature, actual files or predecessor.
func ParseRecord(raw []byte) (Record, error) {
	if len(raw) > MaxRecordBytes {
		return Record{}, ErrLimit
	}
	const header = 14
	lines := strings.SplitN(string(raw), "\n", header+MaxParts+2)
	if lines[0] != Profile {
		return Record{}, ErrProfile
	}
	if len(lines) < header+1 || lines[len(lines)-1] != "" {
		return Record{}, ErrRecord
	}
	if len(lines) > header+MaxParts+1 {
		return Record{}, ErrLimit
	}

	// Match field names and all separators by comparing with the only
	// allowed serialization below. Never normalize bytes before verification.
	field := func(i int) string {
		_, value, _ := strings.Cut(lines[i], " ")
		return value
	}
	encoded := field(2)
	if len(encoded) > 2*MaxRefBytes {
		return Record{}, ErrLimit
	}
	ref, err := hex.DecodeString(encoded)
	if err != nil {
		return Record{}, ErrRecord
	}
	r := Record{
		Binding:  Binding{Channel: field(1), Ref: string(ref), Outer: field(3)},
		Sequence: decimal(field(4)), Parent: optional(field(5)), Previous: optional(field(6)),
		Kind: field(7), Revision: decimal(field(8)), Epoch: decimal(field(9)),
		Policy: optional(field(10)), Target: optional(field(11)),
	}
	if r.Kind == Authorize {
		r.Deadline = decimal(field(12))
	}
	if decimal(field(13)) != int64(len(lines)-header-1) {
		return Record{}, ErrRecord
	}
	for _, line := range lines[header : len(lines)-1] {
		parts := strings.SplitN(line, " ", 4)
		if len(parts) != 4 {
			return Record{}, ErrRecord
		}
		r.Files = append(r.Files, File{Path: parts[1], Size: decimal(parts[2]), SHA256: parts[3]})
	}
	canonical, err := r.MarshalText()
	if err != nil {
		return Record{}, err
	}
	if string(canonical) != string(raw) {
		return Record{}, ErrRecord
	}
	return r, nil
}

// MarshalText produces the exact bytes for a purpose-specific Ed25519 signer.
func (r Record) MarshalText() ([]byte, error) {
	if err := r.validate(); err != nil {
		return nil, err
	}
	deadline := "-"
	if r.Kind == Authorize {
		deadline = strconv.FormatInt(r.Deadline, 10)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nchannel %s\nref %x\nouter %s\nsequence %d\nparent %s\nprevious %s\n",
		Profile, r.Channel, r.Ref, r.Outer, r.Sequence, token(r.Parent), token(r.Previous))
	fmt.Fprintf(&b, "kind %s\nrevision %d\nepoch %d\npolicy %s\ntarget %s\ndeadline %s\nfiles %d\n",
		r.Kind, r.Revision, r.Epoch, token(r.Policy), token(r.Target), deadline, len(r.Files))
	writeFiles(&b, r.Files)
	if b.Len() > MaxRecordBytes {
		return nil, ErrLimit
	}
	return []byte(b.String()), nil
}

func writeFiles(b *strings.Builder, files []File) {
	for _, f := range files {
		fmt.Fprintf(b, "file %s %d %s\n", f.Path, f.Size, f.SHA256)
	}
}

func (r Record) validate() error {
	if len(r.Ref) > MaxRefBytes || len(r.Files) > MaxParts || r.Epoch > MaxEpoch {
		return ErrLimit
	}
	if !r.Binding.valid() || r.Sequence < 1 || r.Revision < 0 || r.Epoch < 0 || r.Epoch > r.Revision {
		return ErrRecord
	}
	if r.Sequence == 1 {
		if r.Parent != "" || r.Previous != "" {
			return ErrRecord
		}
	} else if !oid(r.Outer, r.Parent) || !digest(r.Previous) {
		return ErrRecord
	}
	if r.Sequence <= 2 {
		if r.Policy != "" {
			return ErrRecord
		}
	} else if !digest(r.Policy) {
		return ErrRecord
	}
	if r.Kind == Authorize {
		if !digest(r.Target) || r.Deadline < 0 || len(r.Files) != 0 {
			return ErrRecord
		}
		if r.Sequence == 1 {
			if r.Revision != 0 || r.Epoch != 0 {
				return ErrRecord
			}
			return nil
		}
	} else if r.Target != "" || r.Deadline != 0 {
		return ErrRecord
	}
	if r.Sequence == 1 || r.Revision < 1 || r.Epoch < 1 {
		return ErrRecord
	}
	switch r.Kind {
	case Authorize:
		return nil
	case Policy:
		if len(r.Files) != 2 || r.Files[0].Path != "access.age" || r.Files[1].Path != "keys.age" {
			return ErrFiles
		}
		for _, f := range r.Files {
			if f.Size > MaxControlBytes {
				return ErrLimit
			}
			if f.Size < 1 || !digest(f.SHA256) {
				return ErrFiles
			}
		}
	case Data:
		if len(r.Files) == 0 {
			return ErrFiles
		}
		for i, f := range r.Files {
			if f.Size > PartBytes {
				return ErrLimit
			}
			if f.Path != fmt.Sprintf("parts/%08d", i) || !digest(f.SHA256) ||
				f.Size < 1 || (i < len(r.Files)-1 && f.Size != PartBytes) {
				return ErrFiles
			}
		}
	default:
		return ErrRecord
	}
	return nil
}

func (b Binding) valid() bool {
	if !lowerHex(b.Channel, 32) || (b.Outer != "sha1" && b.Outer != "sha256") {
		return false
	}
	ref := b.Ref
	if len(ref) > MaxRefBytes || !utf8.ValidString(ref) || !strings.HasPrefix(ref, "refs/heads/") ||
		strings.HasSuffix(ref, ".") || strings.Contains(ref, "..") || strings.Contains(ref, "@{") {
		return false
	}
	for component := range strings.SplitSeq(ref, "/") {
		if component == "" || component[0] == '.' || strings.HasSuffix(component, ".lock") {
			return false
		}
	}
	for _, c := range ref {
		if c <= ' ' || c == 0x7f || strings.ContainsRune("~^:?*[\\", c) {
			return false
		}
	}
	return true
}

func oid(format, s string) bool {
	return (format == "sha1" && lowerHex(s, 40)) || (format == "sha256" && lowerHex(s, 64))
}

func digest(s string) bool { return lowerHex(s, 2*sha256.Size) }

func lowerHex(s string, size int) bool {
	if len(s) != size {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func decimal(s string) int64 {
	n, err := strconv.ParseUint(s, 10, 63)
	if err != nil {
		return -1
	}
	return int64(n)
}

func optional(s string) string {
	if s == "-" {
		return ""
	}
	return s
}

func token(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// PolicyTarget hashes the two canonical file lines, not the concatenated
// blobs. This framing operation does not certify that either file is age.
func PolicyTarget(access, keys []byte) (string, error) {
	if len(access) > MaxControlBytes || len(keys) > MaxControlBytes {
		return "", ErrLimit
	}
	if len(access) == 0 || len(keys) == 0 {
		return "", ErrFiles
	}
	return target([]File{
		{Path: "access.age", Size: int64(len(access)), SHA256: hash(access)},
		{Path: "keys.age", Size: int64(len(keys)), SHA256: hash(keys)},
	}), nil
}

func target(files []File) string {
	var b strings.Builder
	writeFiles(&b, files)
	return hash([]byte(b.String()))
}

// RecordID computes a framing identifier only. A 64-byte signature blob is
// not evidence of authenticity until verified with the right signing role.
func RecordID(raw, signature []byte) (string, error) {
	if _, err := ParseRecord(raw); err != nil {
		return "", err
	}
	if len(signature) != ed25519.SignatureSize {
		return "", ErrSignature
	}
	return recordID(raw, signature), nil
}

func recordID(raw, signature []byte) string {
	h := sha256.New()
	h.Write(raw)
	h.Write(signature)
	return hex.EncodeToString(h.Sum(nil))
}
