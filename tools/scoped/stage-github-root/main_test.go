//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestNoDiagnosticLeaks(t *testing.T) {
	args := strings.Fields("--home /private/home --store /private/store --remote https://private.invalid/example/store.git --owner sentinel --plaintext sentinel --accepted sentinel --stage /private/out")
	for _, n := range []int{0, 31, 32, 33, 500} {
		input := strings.NewReader(strings.Repeat("x", n))
		var out, diagnostic bytes.Buffer
		if run(t.Context(), args, input, &out, &diagnostic) != 2 || out.Len() != 0 || diagnostic.Len() == 0 || strings.Contains(diagnostic.String(), "/private") || strings.Contains(diagnostic.String(), "sentinel") || strings.Contains(diagnostic.String(), "xxxx") {
			t.Fatal("unbounded output or incorrect status")
		}
		if n > 33 && input.Len() != n-33 {
			t.Fatal("unbounded unlock read")
		}
	}
}
