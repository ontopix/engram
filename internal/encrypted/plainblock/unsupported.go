//go:build !((darwin && arm64 && !ios) || (linux && (amd64 || arm64) && !android))

package plainblock

import (
	"context"
	"os"
)

// A copied marker still vetoes ordinary transport via IsMarked.
func source(context.Context, string) (*os.Root, error) { return nil, errSource }

func readRegular(*os.Root, string, int64) ([]byte, os.FileMode, error) {
	return nil, 0, errSource
}
