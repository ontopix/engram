//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package commands

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/encrypted/keyfile"
)

// A capability failure names the failing stage and nothing else: no path,
// no key material and no canary from the environment.
func TestEncryptedCapabilityReportsOnlyStage(t *testing.T) {
	app := cli.NewApp()
	registerEncrypted(app, "")
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	seed := bytes.Repeat([]byte{7}, 32)
	identity := []byte("AGE-SECRET-KEY-PQ-1" + strings.Repeat("Q", 58))
	data, err := keyfile.Encode(keyfile.Material{Identity: identity, WriterSeed: seed}, nil)
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(base, "private-key-canary.key")
	if err := keyfile.Write(key, data, false); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENGRAM_AGE_DIR", filepath.Join(base, "private-tool-canary"))
	blocked := filepath.Join(base, "state-canary-file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ state, stage string }{
		{filepath.Join(blocked, "below"), "private state directory"},
		{filepath.Join(base, "state-canary"), "age and age-keygen"},
	} {
		t.Setenv("ENGRAM_STATE_DIR", tc.state)
		var out, diag bytes.Buffer
		args := []string{"--format", "json", "export", "--encrypted", "https://example.invalid/canary.git", filepath.Join(base, "target-canary"),
			"--ref", "refs/heads/main", "--pin", strings.Repeat("a", 40), "--private-key", key}
		exit := app.Run(t.Context(), args, &out, &diag)
		var reply struct {
			Error  cli.ProtocolError
			Result map[string]any
		}
		if exit != 2 || diag.Len() != 0 || json.Unmarshal(out.Bytes(), &reply) != nil ||
			reply.Error.Kind != cli.ErrorCapability || !bytes.Contains(out.Bytes(), []byte(tc.stage)) ||
			reply.Result == nil || len(reply.Result) != 0 || bytes.Contains(out.Bytes(), []byte("canary")) ||
			bytes.Contains(out.Bytes(), []byte(base)) || bytes.Contains(out.Bytes(), []byte("AGE-SECRET")) {
			t.Fatalf("unsafe or imprecise diagnostic at %s: %s", tc.stage, out.String())
		}
	}
}
