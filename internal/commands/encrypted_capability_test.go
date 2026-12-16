//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package commands

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ontopix/engram/internal/cli"
)

func TestEncryptedCapabilityReportsOnlyStage(t *testing.T) {
	app := cli.NewApp()
	registerEncrypted(app, "")
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "private-home-canary")
	t.Setenv("ENGRAM_AGE_DIR", filepath.Join(base, "private-tool-canary"))
	for _, stage := range []string{"private encrypted home", "age and age-keygen"} {
		var out, diag bytes.Buffer
		app.Stdin = bytes.NewReader(bytes.Repeat([]byte{'x'}, 32))
		exit := app.Run(t.Context(), []string{"--format", "json", "encrypted", "status", "--home", home}, &out, &diag)
		var reply struct {
			Error  cli.ProtocolError
			Result map[string]any
		}
		if exit != 2 || diag.Len() != 0 || json.Unmarshal(out.Bytes(), &reply) != nil ||
			reply.Error.Kind != cli.ErrorCapability || !bytes.Contains(out.Bytes(), []byte(stage)) ||
			reply.Result == nil || len(reply.Result) != 0 || bytes.Contains(out.Bytes(), []byte("canary")) ||
			bytes.Contains(out.Bytes(), []byte(base)) || bytes.Contains(out.Bytes(), bytes.Repeat([]byte{'x'}, 32)) {
			t.Fatalf("unsafe or imprecise diagnostic at %s", stage)
		}
		if stage == "private encrypted home" {
			if err := os.Mkdir(home, 0700); err != nil {
				t.Fatal(err)
			}
		}
	}
}
