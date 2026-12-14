//go:build ed25519lab

package bundle

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/access"
	"github.com/ontopix/engram/internal/encrypted/ageprovider"
	"github.com/ontopix/engram/internal/encrypted/wire"
)

// Scope the private exchange to two independent, disposable test readers.
// The only secret from Python passes through a dedicated inherited pipe.
func xGenerate(ctx context.Context, dir, name string) (*xStory, []byte, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	defer r.Close()
	defer w.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err = r.SetReadDeadline(deadline); err != nil {
			return nil, nil, err
		}
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/python3", "-I", "-B", "-c",
		"import sys; sys.path.insert(0, '.'); import native_cross; native_cross.main()",
		"--story", name, "--age", filepath.Join(dir, "age"), "--keygen", filepath.Join(dir, "age-keygen"))
	cmd.Dir = xDir
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin", "TMPDIR=/private/tmp"}
	cmd.ExtraFiles = []*os.File{w}
	cmd.WaitDelay = time.Second
	output := limitedBuffer{ctx: ctx, limit: 2 << 20}
	cmd.Stdout = &output
	if err = cmd.Start(); err != nil {
		return nil, nil, err
	}
	_ = w.Close()
	key, readErr := io.ReadAll(io.LimitReader(r, 78))
	_ = r.Close()
	raw, err := output.result(cmd.Wait(), ErrCapability)
	if err != nil || readErr != nil || len(key) != 77 {
		clear(key)
		return nil, nil, fmt.Errorf("synthetic native fixture unavailable: %w", ErrCapability)
	}
	defer clear(raw)
	var s xStory
	if json.Unmarshal(raw, &s) != nil || len(s.Plain) > 0 || s.Opener == "" || len(s.DataDigest) != 3 || len(s.DirectoryDigest) != 3 {
		clear(key)
		return nil, nil, errVector
	}
	return &s, key, nil
}

func (x *xInputs) nativeAudit(ctx context.Context, c Codec) error {
	var previous *Verified
	count := 0
	err := x.check(ctx, func(i int, bind Binding) (*Opened, error) {
		r := x.records[i]
		id := x.Frames[i].ID
		lookup := func(_ context.Context, want string) (access.VerifiedData, error) {
			if want != id || bind.Policy != r.Policy || bind.Channel != r.Channel {
				return access.VerifiedData{}, errVector
			}
			return access.VerifiedData{
				Scope:    access.Scope{Channel: r.Channel, Revision: r.Revision, Epoch: r.Epoch},
				RecordID: id, PolicyID: r.Policy, WriterFingerprint: bind.Writer,
			}, nil
		}
		var opened *Opened
		var result error
		stage := "authority"
		open := func(ctx context.Context, d access.VerifiedData, identity []byte) error {
			stage = "authenticated data"
			parts := make([]Part, 0, len(r.Files))
			for _, f := range r.Files {
				parts = append(parts, Part{Path: f.Path, Length: f.Size, Digest: f.SHA256, Data: x.blobs[i][f.Path]})
			}
			decrypt := func(ctx context.Context, in io.Reader, out io.Writer) error {
				plain, err := x.native.Decrypt(ctx, ageprovider.Data, 1, identity, io.NopCloser(in))
				if err != nil {
					return err
				}
				defer clear(plain)
				if digest(plain) != x.DataDigest[i+1] {
					return errVector
				}
				_, err = out.Write(plain)
				return err
			}
			opened, result = c.Open(ctx, bind, parts, decrypt)
			if result != nil {
				return result
			}
			stage = "inner lineage"
			v, err := c.Verify(ctx, opened, previous, nil)
			if err != nil {
				result = err
				return err
			}
			if v.OperationID() != opened.operation || v.Range() != opened.span {
				return errVector
			}
			previous = v
			count++
			return nil
		}
		if err := x.history.OpenData(ctx, x.ring, id, lookup, open); err != nil {
			if result != nil {
				return nil, fmt.Errorf("%s: %w", stage, result)
			}
			return nil, fmt.Errorf("%s: %w", stage, err)
		}
		if opened == nil {
			return nil, errVector
		}
		return opened, nil
	})
	if err != nil {
		return err
	}
	if count != 3 || previous == nil || previous.Range().Tip.String() != x.Expected[len(x.Expected)-1].InnerTip {
		return errVector
	}
	return nil
}

func TestDraftTwoNativeCross(t *testing.T) {
	if os.Getenv("ENGRAM_TEST_NATIVE_CROSS") != "1" {
		t.Skip("requires trusted synthetic interop tools")
	}
	dir := os.Getenv("ENGRAM_TEST_AGE_DIR")
	pin, err := hex.DecodeString(os.Getenv("ENGRAM_ED25519_LAB_SHA256"))
	if err != nil || len(pin) != 32 {
		t.Fatal("missing approved point validator digest")
	}
	for _, name := range []string{"worked", "handover"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			provider, err := ageprovider.Open(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			strict := wire.SodiumLabValidator(ctx, os.Getenv("ENGRAM_ED25519_LAB_HELPER"), [32]byte(pin), 3*time.Second)
			s, key, err := xGenerate(ctx, dir, name)
			if err != nil {
				t.Fatal(err)
			}
			defer clear(key)
			n := map[string]int{"worked": 9, "handover": 11}
			if len(s.Frames) != n[name] {
				t.Fatal("incomplete story")
			}
			scratch := t.TempDir()
			if err := os.Chmod(scratch, 0700); err != nil {
				t.Fatal(err)
			}
			c := Codec{Limits: SyntheticLimits(), Scratch: scratch}
			x := xInputs{xStory: s, native: provider, identity: key, strict: strict}
			if err := x.nativeAudit(ctx, c); err != nil {
				t.Fatal(err)
			}
			if entries, err := os.ReadDir(scratch); err != nil || len(entries) != 0 {
				t.Fatal("quarantine residue")
			}
			t.Logf("verified %d records, 3 private policies and 3 managed ranges (%s outside, %s inside)", len(s.Frames), s.Outer, s.Inner)
		})
	}
}
