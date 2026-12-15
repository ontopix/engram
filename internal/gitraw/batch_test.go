package gitraw

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestBatchReadsBinaryAndMissingObjects(t *testing.T) {
	for _, format := range []ObjectFormat{SHA1, SHA256} {
		t.Run(string(format), func(t *testing.T) {
			root := makeRepository(t, format)
			repository, err := Discover(t.Context(), root)
			if err != nil {
				t.Fatal(err)
			}
			data := bytes.Repeat([]byte{0xff, 0, '\n', '\r', ' '}, 50000)
			store := func(data []byte) OID {
				t.Helper()
				hash := testGitOK(t, root, data, "hash-object", "-w", "--stdin")
				oid, err := ParseOID(format, stringLine(hash))
				if err != nil {
					t.Fatal(err)
				}
				return oid
			}
			blob, empty := store(data), store(nil)
			missing := mustOID(t, format, 'a')
			err = repository.WithBatch(t.Context(), func(reader Reader) error {
				for _, id := range []OID{blob, missing, empty, blob} {
					object, err := reader.ReadObject(t.Context(), id)
					if id == missing {
						if !errors.Is(err, ErrMissingObject) {
							t.Errorf("missing object error = %v", err)
						}
						continue
					}
					if err != nil {
						return err
					}
					want := data
					if id == empty {
						want = nil
					}
					if object.OID != id || object.Type != TypeBlob || !bytes.Equal(object.Data, want) {
						t.Errorf("invalid response for %s: %s (%d bytes)", id, object.Type, len(object.Data))
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBatchRejectsInvalidFrames(t *testing.T) {
	oid := mustOID(t, SHA1, 'a')
	id := oid.String()
	for name, response := range map[string]string{
		"no header":             "",
		"unterminated header":   id + " blob 0",
		"oversized header":      id + " blob " + strings.Repeat("1", 8192) + "\n",
		"wrong id":              strings.Repeat("b", 40) + " blob 0\n\n",
		"wrong missing id":      strings.Repeat("b", 40) + " missing\n",
		"unknown type":          id + " unknown 0\n\n",
		"extra field":           id + " blob 0 x\n\n",
		"negative size":         id + " blob -1\n",
		"noncanonical size":     id + " blob 00\n\n",
		"overflow":              id + " blob 18446744073709551616\n",
		"truncated huge object": id + " blob 9223372036854775807\nx",
		"truncated object":      id + " blob 4\nxy\n",
		"no terminator":         id + " blob 2\nxy",
		"wrong terminator":      id + " blob 2\nxyz\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := readBatchResponse(bufio.NewReader(strings.NewReader(response)), oid, 1<<63-1)
			var raw *Error
			if !errors.As(err, &raw) || raw.Kind != FailureGit || raw.OID != oid {
				t.Fatalf("frame error = %v", err)
			}
		})
	}
}

func TestBatchObjectBudget(t *testing.T) {
	id := mustOID(t, SHA1, 'a')
	header := id.String() + " blob 4\n"
	// No body follows. A limit failure must precede any payload read.
	if _, err := readBatchResponse(bufio.NewReader(strings.NewReader(header)), id, 3); !errors.Is(err, ErrObjectLimit) {
		t.Fatalf("oversized frame: %v", err)
	}
	obj, err := readBatchResponse(bufio.NewReader(strings.NewReader(header+"data\n")), id, 4)
	if err != nil || string(obj.Data) != "data" {
		t.Fatalf("exact limit: %v, %v", obj, err)
	}
}

// Unlike a truncated protocol frame, a correctly framed but malformed Git
// tree is E601. Its commit's trustworthy parent still has to be projected.
func TestBatchMalformedTreeKeepsParentEvidence(t *testing.T) {
	root := makeRepository(t, SHA1)
	repository, err := Discover(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	literal := func(kind string, data []byte) OID {
		t.Helper()
		result := testGitOK(t, root, data, "hash-object", "--literally", "-w", "-t", kind, "--stdin")
		oid, err := ParseOID(SHA1, stringLine(result))
		if err != nil {
			t.Fatal(err)
		}
		return oid
	}
	tree := literal("tree", []byte("100644 note.md\x00short"))
	tip := literal("commit", rawCommit(tree, *repository.Head))
	audit, err := AuditLineage(t.Context(), repository, tip)
	if err != nil || !audit.Complete || !hasFinding(audit, "E601") || len(audit.Commits) != 2 ||
		audit.Commits[0].ID != *repository.Head || audit.Commits[0].Snapshot == nil || audit.Commits[1].Snapshot != nil {
		t.Fatalf("malformed tree audit = %#v, %v", audit, err)
	}
}

func TestBatchStartFailureAndCancellation(t *testing.T) {
	tip := mustOID(t, SHA1, 'a')
	repository := &Repository{Format: SHA1, Head: &tip, runner: gitRunner{executable: filepath.Join(t.TempDir(), "absent")}}
	if _, err := repository.Audit(t.Context()); !errors.Is(err, ErrCapability) {
		t.Fatalf("start error = %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := repository.Audit(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancelled audit = %v", err)
	}
}

func TestBatchProcessFailuresInvalidateAudit(t *testing.T) {
	// Serve one complete commit and its empty tree, then wait for EOF.
	const valid = `
tree=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
printf '%s commit 47\ntree %s\n\n\n' "$oid" "$tree"
read -r request && [ "$request" = "$tree" ] || exit 20
printf '%s tree 0\n\n' "$tree"
if read -r extra; then exit 21; fi
`
	for _, test := range []struct {
		name, script string
		wantFailure  bool
	}{
		{"clean EOF", valid, false},
		{"exit before reply", "exit 22", true},
		{"truncated reply", `printf '%s commit 47\ntree ' "$oid"`, true},
		{"trailing output", valid + "echo extra", true},
		{"failed exit after valid replies", valid + "exit 23", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			repository := scriptedRepository(t, test.script)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			audit, err := repository.Audit(ctx)
			if test.wantFailure {
				var raw *Error
				if !errors.As(err, &raw) || raw.Kind != FailureGit || (audit != nil && audit.Complete) {
					t.Fatalf("process failure = %#v, %v", audit, err)
				}
				if test.name == "failed exit after valid replies" {
					var exit *exec.ExitError
					if !errors.As(err, &exit) || exit.ExitCode() != 23 {
						t.Fatalf("lost exit status: %v", err)
					}
				}
				return
			}
			if err != nil || !audit.Complete || len(audit.Findings) != 0 || len(audit.Commits) != 1 {
				t.Fatalf("clean shutdown = %#v, %v", audit, err)
			}
		})
	}
}

func TestBatchCancellationInterruptsBlockedRead(t *testing.T) {
	// Hold the response open until the caller cancels during the payload.
	repository := scriptedRepository(t, `
printf '%s commit 47\ntree ' "$oid"
: > "$BATCH_STARTED"
read -r extra
`)
	started := filepath.Join(t.TempDir(), "started")
	t.Setenv("BATCH_STARTED", started)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := repository.Audit(ctx)
		done <- err
	}()
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("audit ended before cancellation: %v", err)
		case <-time.After(5 * time.Millisecond):
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("interrupted audit = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("audit did not stop after cancellation")
	}
}

func scriptedRepository(t *testing.T, script string) *Repository {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake Git process requires a POSIX shell")
	}
	executable := filepath.Join(t.TempDir(), "git")
	script = "#!/bin/sh\nread -r oid || exit 19\n" + script + "\n"
	if err := os.WriteFile(executable, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	tip := mustOID(t, SHA1, 'a')
	return &Repository{Format: SHA1, Head: &tip, runner: gitRunner{executable: executable}}
}

func TestOrderedGroups(t *testing.T) {
	for _, format := range []ObjectFormat{SHA1, SHA256} {
		t.Run(string(format), func(t *testing.T) {
			root := makeRepository(t, format)
			r, err := Discover(t.Context(), root)
			if err != nil {
				t.Fatal(err)
			}
			b := bytes.Repeat([]byte{0, 255, '\n'}, 24000)
			id, err := ParseOID(format, stringLine(testGitOK(t, root, b, "hash-object", "-w", "--stdin")))
			if err != nil {
				t.Fatal(err)
			}
			missing := mustOID(t, format, 'a')
			var ids []OID
			for range 56 {
				ids = append(ids, id, missing)
			}
			n := 0
			err = r.WithBatch(t.Context(), func(reader Reader) error {
				return reader.(*BatchReader).ReadGroup(t.Context(), ids, func(oid OID) int64 { return int64(len(b)) }, func(oid OID, obj Object, miss bool) error {
					if oid != ids[n] || miss != (oid == missing) || !miss && (obj.OID != id || !bytes.Equal(b, obj.Data)) {
						t.Fatal("mismatched frame", n)
					}
					n++
					return nil
				})
			})
			if err != nil || n != len(ids) {
				t.Fatal(n, err)
			}
		})
	}
}

func TestGroupRefusals(t *testing.T) {
	a, b := mustOID(t, SHA1, 'a'), mustOID(t, SHA1, 'b')
	first := a.String() + " blob 1\nX\n"
	bound := func(OID) int64 { return 1 }
	for name, wire := range map[string]string{
		"order": b.String() + " missing\n" + first, "repeated": first + first,
		"oversized": first + b.String() + " blob 2\nXX\n", "truncated": first + b.String() + " blob 1\nX",
	} {
		t.Run(name, func(t *testing.T) {
			r := BatchReader{format: SHA1, input: &bytes.Buffer{}, output: bufio.NewReader(strings.NewReader(wire))}
			n := 0
			err := r.ReadGroup(t.Context(), []OID{a, b}, bound, func(OID, Object, bool) error { n++; return nil })
			if err == nil || n > 1 || name == "oversized" && !errors.Is(err, ErrObjectLimit) {
				t.Fatal(n, err)
			}
		})
	}
}
