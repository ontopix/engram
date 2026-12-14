package wire

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"strings"
	"testing"
)

const exampleTarget = "8d1edccc50170f8792ad17a816f498642a8e20ea66e24cbe42ba0829d6cacfc7"

const firstRecord = "engram-encrypted-git/v1-draft.2\n" +
	"channel 0123456789abcdef0123456789abcdef\n" +
	"ref 726566732f68656164732f77697265\n" +
	"outer sha1\nsequence 1\nparent -\nprevious -\nkind authorize\n" +
	"revision 0\nepoch 0\npolicy -\ntarget " + exampleTarget + "\ndeadline 100\nfiles 0\n"

func TestCanonicalTranscript(t *testing.T) {
	// Section 4.3's intentionally invalid ciphertexts are framing fixtures only.
	if got := must(PolicyTarget([]byte("abc"), []byte("xyz"))); got != exampleTarget {
		t.Fatalf("target %s", got)
	}
	f := genesis()
	if string(f.chain[0].Record) != firstRecord {
		t.Fatal("wrong A1 bytes")
	}
	const lines = "file access.age 3 ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad\n" +
		"file keys.age 3 3608bca1e44ea6c4d268eb6db02260269892c0b42b86bbf1e77a6fa16c3c9282\n"
	if !bytes.HasSuffix(f.chain[1].Record, []byte("policy -\ntarget -\ndeadline -\nfiles 2\n"+lines)) {
		t.Fatal("wrong P1 file lines")
	}
	// Reproducible local synthetic vectors, pending independent E0 review.
	want := []struct{ signature, id string }{
		{"11c6af37a17efe6905e300512d42f2197df755c0bee868d43963f95d4f9d8863c419f99b710304ce785aa69aeaaf892b3decd04c5b4e73213a26f09875027d0f",
			"59436390dedba69f191ca3963a94b9bbe11f6cbb5502dcf93a7da20aeb2edb45"},
		{"50eed8667220b4455efb263b80df5cd39d296ae38782190c41b3bc3a03af2076bbeee8a46df0c45596590319e6cb9ccf46d9ae8d27fece145f6c2b0912e4150d",
			"f970f84764c7b971b65ce235c7c9b0b6f7ed7069e7a63c71a79672b0288850eb"},
		{"d41075eb70c74a8647e7a303084c367acffe73a0cb19d633d20e5cbae91b5083b17011d86a87f57164e3bd3fa7e3c56ed7a9f1f75cc48944a74d0c83d86c8100",
			"494a3cea3be7235ced7cc753d2d7fc1cfc6d069c817a66441494a2a93665dc2e"},
	}
	for i, c := range f.chain {
		r := must(ParseRecord(c.Record))
		if !bytes.Equal(must(r.MarshalText()), c.Record) {
			t.Fatalf("non-canonical record %d", i)
		}
		sum := sha256.Sum256(bytes.Join([][]byte{c.Record, c.Signature}, nil))
		if got := f.id(i); got != hex.EncodeToString(sum[:]) {
			t.Fatalf("wrong record ID %d", i)
		}
		if hex.EncodeToString(c.Signature) != want[i].signature || f.id(i) != want[i].id {
			t.Fatalf("synthetic vector %d changed", i)
		}
	}
	for _, size := range []int{0, ed25519.SignatureSize - 1, ed25519.SignatureSize + 1, 128} {
		if id, err := RecordID([]byte(firstRecord), make([]byte, size)); err != ErrSignature || id != "" {
			t.Fatal("accepted framed or malformed signature")
		}
	}
}

func TestRejectNoncanonicalRecords(t *testing.T) {
	f := genesis()
	for _, tc := range []struct {
		index    int
		old, new string
	}{
		{0, "v1-draft.2", "v1-draft.1"}, {0, "v1-draft.2", "v1-draft.3"},
		{0, "\n", "\r\n"}, {0, "\n", "\n\n"}, {0, "files 0\n", "files 0"},
		{0, "files 0\n", "files 0\n\n"}, {0, "files 0", "files 0\nextra 0"},
		{0, "channel ", "channel  "}, {0, "channel ", "channel\t"}, {0, "channel ", "CHANNEL "},
		{0, "abcdef", "abcdeF"}, {0, "abcdef", "abcde"}, {0, "abcdef", "abcdeg"},
		{0, "ref 72", "ref 7"}, {0, "ref 72", "ref ff"}, {0, "2f68", "2F68"},
		{0, "outer sha1", "outer SHA1"}, {0, "outer sha1", "outer sha512"},
		{0, "sequence 1", "sequence +1"}, {0, "sequence 1", "sequence 01"}, {0, "sequence 1", "sequence 0"},
		{0, "parent -", "parent " + strings.Repeat("a", 40)}, {0, "previous -", "previous " + strings.Repeat("0", 64)},
		{0, "authorize", "authorization"}, {0, "revision 0\nepoch 0", "epoch 0\nrevision 0"},
		{0, "revision 0", "revision 1"}, {0, "epoch 0", "epoch -1"}, {0, "policy -", "policy "},
		{0, "target " + exampleTarget, "target -"}, {0, "target " + exampleTarget, "target " + strings.ToUpper(exampleTarget)},
		{0, "deadline 100", "deadline -"}, {0, "deadline 100", "deadline 9223372036854775808"},
		{0, "deadline 100", "deadline  100"}, {0, "files 0", "files 00"},
		{0, "files 0", "files 1\nfile keys.age 1 " + exampleTarget},
		{1, "parent " + f.chain[0].OID, "parent -"}, {1, "previous " + f.id(0), "previous -"},
		{1, "target -", "target " + exampleTarget}, {1, "deadline -", "deadline 0"},
		{1, "files 2", "files 1"}, {1, "file access.age", "file keys.age"},
		{1, "file keys.age", "file signature"}, {1, "file keys.age", "file ../keys.age"},
		{1, "age 3 ", "age 03 "}, {1, "age 3 ", "age 0 "}, {1, "age 3 ", "age 2097153 "},
		{1, "ba7816", "Ba7816"}, {1, "ba7816", "ba781"}, {1, "file access", "extra access"},
		{2, "policy " + f.policy, "policy -"}, {2, "policy " + f.policy, "policy " + f.policy + "0"},
		{2, "parts/00000000", "record"}, {2, "parts/00000000", "parts/00000001"},
		{2, "parts/00000000", "parts/0"}, {2, "parts/00000000", "parts/00000000\x00"},
		{2, "parts/00000000 7", "parts/00000000 33554433"},
	} {
		raw := string(f.chain[tc.index].Record)
		altered := strings.Replace(raw, tc.old, tc.new, 1)
		if raw == altered {
			t.Fatalf("test mutation did not match %q", tc.old)
		}
		if _, err := ParseRecord([]byte(altered)); err == nil {
			t.Errorf("accepted replacement %q -> %q", tc.old, tc.new)
		}
	}
	if _, err := ParseRecord(make([]byte, MaxRecordBytes+1)); err != ErrLimit {
		t.Fatalf("large record: %v", err)
	}
}

func TestBindingAndLimits(t *testing.T) {
	r := must(ParseRecord([]byte(firstRecord)))
	for _, ref := range []string{
		"refs/tags/wire", "refs/heads/", "refs/heads/.hidden", "refs/heads/x..y", "refs/heads/x.lock/y",
		"refs/heads/x/", "refs/heads/final.", "refs/heads/x//y", "refs/heads/a@{b", "refs/heads/\xff",
		"refs/heads/x:y", "refs/heads/a b", "refs/heads/*", "refs/heads/x\x7f", "refs/heads/a\\b",
	} {
		r.Ref = ref
		if _, err := r.MarshalText(); err == nil {
			t.Errorf("accepted ref %q", ref)
		}
	}
	r.Ref = "refs/heads/π/" + strings.Repeat("x", MaxRefBytes-len("refs/heads/π/"))
	for _, d := range []int64{0, math.MaxInt64} {
		r.Deadline = d
		if got := must(ParseRecord(must(r.MarshalText()))); got.Ref != r.Ref || got.Deadline != d {
			t.Fatal("ref bytes or deadline changed")
		}
	}
	r.Ref += "x"
	if _, err := r.MarshalText(); err != ErrLimit {
		t.Fatal("unbounded ref")
	}
	r = must(ParseRecord(genesis().chain[2].Record))
	r.Sequence, r.Revision, r.Epoch = math.MaxInt64, MaxEpoch, MaxEpoch
	r.Files = nil
	for i := range MaxParts {
		r.Files = append(r.Files, File{Path: fmt.Sprintf("parts/%08d", i), Size: PartBytes, SHA256: exampleTarget})
	}
	if got := must(ParseRecord(must(r.MarshalText()))); len(got.Files) != MaxParts {
		t.Fatal("maximum data layout refused")
	}
	r.Files[MaxParts-1].Size = 1
	must(r.MarshalText())
	r.Files[0].Size--
	if _, err := r.MarshalText(); err != ErrFiles {
		t.Fatal("accepted short non-final part")
	}
	r.Files[0].Size++
	r.Files[MaxParts-1].Size = 0
	if _, err := r.MarshalText(); err != ErrFiles {
		t.Fatal("accepted empty final part")
	}
	r.Files[MaxParts-1].Size = PartBytes
	r.Files = append(r.Files, File{"parts/00000032", 1, exampleTarget})
	if _, err := r.MarshalText(); err != ErrLimit {
		t.Fatal("accepted 33 parts")
	}
	r.Files = r.Files[:1]
	r.Epoch++
	r.Revision++
	if _, err := r.MarshalText(); err != ErrLimit {
		t.Fatal("accepted epoch 4097")
	}
	large := make([]byte, MaxControlBytes+1)
	must(PolicyTarget(large[:MaxControlBytes], large[:MaxControlBytes]))
	if _, err := PolicyTarget(large, []byte("x")); err != ErrLimit {
		t.Fatal("unbounded control file")
	}
	if _, err := PolicyTarget(nil, []byte("x")); err != ErrFiles {
		t.Fatal("empty control file")
	}
}

func FuzzCanonicalRecord(f *testing.F) {
	for _, c := range genesis().chain {
		f.Add(c.Record)
	}
	f.Add([]byte(strings.Replace(firstRecord, "v1-draft.2", "v1-draft.1", 1)))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, raw []byte) {
		r, err := ParseRecord(raw)
		if err != nil {
			return
		}
		canonical, err := r.MarshalText()
		if err != nil || !bytes.Equal(canonical, raw) {
			t.Fatal("accepted record did not round-trip exactly")
		}
		if _, err := ParseRecord(bytes.TrimSuffix(raw, []byte{'\n'})); err == nil {
			t.Fatal("accepted record without its final LF")
		}
	})
}
