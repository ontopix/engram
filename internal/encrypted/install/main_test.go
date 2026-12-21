//go:build (darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android)

package install

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/checkout/host"
)

// The checkout boundary admits only the host's trusted Git. Pin PATH so a
// runner with another Git first on PATH (such as Homebrew's) exercises the
// same executable as production.
func TestMain(m *testing.M) {
	if err := os.Setenv("PATH", filepath.Dir(host.Git)+":/usr/bin:/bin"); err != nil {
		os.Exit(2)
	}
	os.Exit(m.Run())
}
