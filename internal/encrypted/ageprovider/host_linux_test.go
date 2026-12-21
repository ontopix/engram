//go:build linux && !android && (amd64 || arm64)

package ageprovider

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A source rename between hashing and launch cannot redirect the child.
// Cover both ExtraFiles layouts, with and without the private pipe.
func TestNativeDescriptorLaunch(t *testing.T) {
	p := native(t)
	data, err := os.ReadFile(filepath.Join(p.dir, age.name))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), age.name)
	if err := os.WriteFile(path, data, 0500); err != nil {
		t.Fatal(err)
	}
	image := age.verified(path)
	if image == nil {
		t.Fatal("missing verified descriptor")
	}
	defer image.Close()
	if err := os.Rename(path, path+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("unusable"), 0500); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	for _, pipe := range [][]byte{nil, {}} {
		cmd := command(ctx, path, "--version")
		bindExecutable(cmd, image, pipe != nil)
		out, err := invoke(ctx, cmd, pipe, 32, ErrCapability)
		if err != nil || string(out) != version+"\n" {
			t.Fatal("lost verified executable after path change")
		}
	}
}
