//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestNoDiagnosticLeaks(t *testing.T) {
	full := "--private-key /private/key --state /private/state --store /private/store --remote https://private.invalid/example/store.git --owner sentinel --plaintext sentinel --accepted sentinel --stage /private/out"
	for _, args := range []string{full, strings.Replace(full, "--private-key /private/key ", "", 1), full + " extra"} {
		input := strings.NewReader(strings.Repeat("x", 500))
		var out, diagnostic bytes.Buffer
		if run(t.Context(), strings.Fields(args), input, &out, &diagnostic) != 2 || out.Len() != 0 || diagnostic.Len() == 0 ||
			strings.Contains(diagnostic.String(), "/private") || strings.Contains(diagnostic.String(), "sentinel") || strings.Contains(diagnostic.String(), "xxxx") {
			t.Fatalf("leaking output or incorrect status: %q", diagnostic.String())
		}
		if input.Len() != 500 {
			t.Fatal("read standard input without a sealed key")
		}
	}
}
