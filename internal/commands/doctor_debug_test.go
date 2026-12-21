//go:build darwin || linux

package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/optemp"
)

func doctorChecks(t *testing.T, stdout []byte) []map[string]any {
	t.Helper()
	var envelope wireEnvelope
	if err := json.Unmarshal(stdout, &envelope); err != nil {
		t.Fatal(err)
	}
	result := decodeObject(t, envelope.Result)
	var out []map[string]any
	for _, check := range result["checks"].([]any) {
		out = append(out, check.(map[string]any))
	}
	return out
}

func TestDoctorReportsAndCleansDebugDirectories(t *testing.T) {
	root := managedFixture(t)
	prepareDoctorIntegration(t, root)
	tmp := t.TempDir()

	ws, err := optemp.Open(context.Background(), optemp.Options{Root: tmp, Debug: true, MinBudget: 1})
	if err != nil {
		t.Fatal(err)
	}
	kept, err := ws.Close(nil)
	if err != nil || kept == "" {
		t.Fatalf("kept %q, %v", kept, err)
	}

	app := cli.NewApp()
	RegisterDoctor(app)
	var stdout, stderr bytes.Buffer
	status := app.Run(context.Background(), []string{"--tmp-dir", tmp, "doctor", root, "--format", "json"}, &stdout, &stderr)
	if status != 0 || stderr.Len() != 0 {
		t.Fatalf("status = %d, stderr = %q", status, stderr.String())
	}
	if strings.Contains(stdout.String(), kept) {
		t.Fatal("doctor JSON carries the debug path")
	}
	found := false
	for _, check := range doctorChecks(t, stdout.Bytes()) {
		if check["name"] == "temporary.debug" {
			found = true
			if check["class"] != "required" || check["status"] != "warning" || check["path"] != nil ||
				!strings.HasPrefix(check["detail"].(string), "1 debug directories") {
				t.Fatalf("check = %#v", check)
			}
		}
	}
	if !found {
		t.Fatal("no temporary.debug check")
	}

	stdout.Reset()
	status = app.Run(context.Background(), []string{"--tmp-dir", tmp, "doctor", "--clean-debug", "--format", "json"}, &stdout, &stderr)
	if status != 0 {
		t.Fatalf("clean-debug status = %d, stderr = %q", status, stderr.String())
	}
	checks := doctorChecks(t, stdout.Bytes())
	if len(checks) != 1 || checks[0]["name"] != "temporary.debug" || checks[0]["detail"] != "removed 1 debug directories" {
		t.Fatalf("checks = %#v", checks)
	}
	if count, _, _ := optemp.DebugReport(optemp.Options{Root: tmp}); count != 0 {
		t.Fatalf("%d debug directories remain", count)
	}
}
