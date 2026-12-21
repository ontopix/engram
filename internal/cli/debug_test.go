package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/optemp"
)

func TestParseDebugAndTmpDirGlobals(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"--debug", "--tmp-dir", "/scratch", "status"},
		{"status", "--tmp-dir", "/scratch", "--debug"},
	} {
		invocation, failure := Parse(nil, args)
		if failure != nil {
			t.Fatalf("%v: %v", args, failure.Error)
		}
		globals := invocation.Globals
		if !globals.Debug || globals.TmpDir != "/scratch" || !globals.TmpDirSet {
			t.Fatalf("%v: globals = %#v", args, globals)
		}
	}
	invocation, failure := Parse(nil, []string{"status"})
	if failure != nil || invocation.Globals.Debug || invocation.Globals.TmpDirSet {
		t.Fatalf("defaults = %#v, %v", invocation, failure)
	}
	for name, args := range map[string][]string{
		"repeated debug":   {"--debug", "status", "--debug"},
		"repeated tmp-dir": {"--tmp-dir", "/a", "status", "--tmp-dir", "/b"},
		"missing value":    {"status", "--tmp-dir"},
		"option as value":  {"--tmp-dir", "--debug", "status"},
		"empty value":      {"--tmp-dir", "", "status"},
	} {
		if _, failure := Parse(nil, args); failure == nil || failure.Error.Kind != ErrorUsage {
			t.Errorf("%s: accepted %v", name, args)
		}
	}
}

func TestParseDoctorCleanDebug(t *testing.T) {
	t.Parallel()
	if _, failure := Parse(nil, []string{"doctor", "--clean-debug"}); failure != nil {
		t.Fatal(failure.Error)
	}
	for _, args := range [][]string{
		{"doctor", "--clean-debug", "--recover"},
		{"doctor", "--clean-debug", "--check-history"},
		{"doctor", "path", "--clean-debug"},
		{"--store", "path", "doctor", "--clean-debug"},
	} {
		if _, failure := Parse(nil, args); failure == nil || failure.Error.Kind != ErrorUsage {
			t.Errorf("accepted %v", args)
		}
	}
}

func debugApp(env map[string]string, handler HandlerFunc) *App {
	app := NewApp()
	if env != nil {
		app.Getenv = func(name string) string { return env[name] }
	}
	app.Handlers[CommandStatus] = handler
	return app
}

func TestEnvironmentGlobals(t *testing.T) {
	t.Parallel()
	var seen GlobalOptions
	record := HandlerFunc(func(_ context.Context, invocation *Invocation) Result {
		seen = invocation.Globals
		return Result{Outcome: OutcomeOK}
	})
	run := func(env map[string]string, args ...string) int {
		var stdout, stderr bytes.Buffer
		seen = GlobalOptions{}
		return debugApp(env, record).Run(context.Background(), args, &stdout, &stderr)
	}
	if run(map[string]string{"ENGRAM_DEBUG": "1", "ENGRAM_TMPDIR": "/env"}, "status") != 0 || !seen.Debug || seen.TmpDir != "/env" {
		t.Fatalf("environment not applied: %#v", seen)
	}
	if run(map[string]string{"ENGRAM_TMPDIR": "/env"}, "--tmp-dir", "/flag", "status") != 0 || seen.TmpDir != "/flag" {
		t.Fatalf("--tmp-dir does not override ENGRAM_TMPDIR: %#v", seen)
	}
	if run(map[string]string{"ENGRAM_DEBUG": "0"}, "status") != 0 || seen.Debug {
		t.Fatal("ENGRAM_DEBUG=0 enabled debug")
	}
	if run(map[string]string{"ENGRAM_DEBUG": "yes"}, "status") != 2 {
		t.Fatal("invalid ENGRAM_DEBUG accepted")
	}
	if run(nil, "status") != 0 || seen.Debug || seen.TmpDirSet {
		t.Fatalf("nil Getenv read the environment: %#v", seen)
	}
}

func TestDebugEnvelopeAndKeptLine(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("operation workspaces are unsupported on " + runtime.GOOS)
	}
	keep := HandlerFunc(func(ctx context.Context, invocation *Invocation) Result {
		ws, err := optemp.Open(ctx, optemp.Options{Root: invocation.Globals.TmpDir, Debug: invocation.Globals.Debug, MinBudget: 1})
		if err != nil {
			return Result{Outcome: OutcomeError, Error: &ProtocolError{Kind: ErrorCapability, Message: err.Error()}}
		}
		if _, err := ws.Close(nil); err != nil {
			return Result{Outcome: OutcomeError, Error: &ProtocolError{Kind: ErrorIO, Message: err.Error()}}
		}
		return Result{Outcome: OutcomeOK, Value: map[string]any{"done": true}}
	})
	root := t.TempDir()

	var stdout, stderr bytes.Buffer
	status := debugApp(nil, keep).Run(context.Background(), []string{"--format", "json", "--tmp-dir", root, "status"}, &stdout, &stderr)
	if status != 0 || stderr.Len() != 0 || strings.Contains(stdout.String(), `"debug"`) {
		t.Fatalf("without debug: status %d, stdout %q, stderr %q", status, stdout.String(), stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	status = debugApp(nil, keep).Run(context.Background(), []string{"--format", "json", "--debug", "--tmp-dir", root, "status"}, &stdout, &stderr)
	if status != 0 {
		t.Fatalf("status %d, stderr %q", status, stderr.String())
	}
	var envelope map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope["debug"] != true {
		t.Fatalf("envelope = %s", stdout.String())
	}
	if strings.Contains(stdout.String(), root) || strings.Contains(stdout.String(), "debug-") {
		t.Fatalf("JSON carries a path: %s", stdout.String())
	}
	lines := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "engram: debug files kept in ") ||
		!strings.HasSuffix(lines[0], "; they may contain plaintext memory") || !strings.Contains(lines[0], "/debug-") {
		t.Fatalf("stderr = %q", stderr.String())
	}

	// Error envelopes carry the flag too.
	fail := HandlerFunc(func(context.Context, *Invocation) Result {
		return Result{Outcome: OutcomeError, Error: &ProtocolError{Kind: ErrorIO, Message: "boom"}}
	})
	stdout.Reset()
	debugApp(map[string]string{"ENGRAM_DEBUG": "1"}, fail).Run(context.Background(), []string{"--format", "json", "status"}, &stdout, &stderr)
	if !strings.Contains(stdout.String(), `"debug":true`) {
		t.Fatalf("error envelope = %s", stdout.String())
	}
}
