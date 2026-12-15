//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package checkout

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/ontopix/engram/internal/encrypted/checkout/host"
	"github.com/ontopix/engram/internal/guard"
)

// Enrollment is a physical observation, never authority to adopt a checkout.
// Receipt covers the entire installation. Fixed excludes only the writer
// configuration, owned guard and veto marker. Writer pins the physical
// config and guard so that even an identical replacement during marking
// is detectable. The controller checks the marker separately with plainblock.
type Enrollment struct {
	Receipt               Receipt
	Fixed, Writer, Config [sha256.Size]byte
	ConfigID              [sha256.Size]byte
	Guard, Marked         bool
}

// InspectEnrollment measures an already installed checkout without invoking
// Git. Only a controller holding a verified predecessor and an explicit
// pending transition may accept a different Receipt.
func InspectEnrollment(ctx context.Context, destination string, prior Receipt) (Enrollment, error) {
	if ctx == nil || !prior.valid() {
		return Enrollment{}, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	parent, err := privateParent(destination)
	if err != nil {
		return Enrollment{}, err
	}
	original := filepath.Join(filepath.Dir(destination), prior.Name)
	if err := absent(original); err != nil {
		return Enrollment{}, err
	}
	s := stage{destination: destination, parent: parent, receipt: prior, installed: true}
	if err := s.acquire(false); err != nil {
		return Enrollment{}, err
	}
	defer s.close()
	sum, nodes, err := s.inspect(ctx, nil, false)
	if err != nil {
		return Enrollment{}, err
	}
	s.receipt.Digest = sum
	root, err := os.OpenRoot(destination)
	if err != nil {
		return Enrollment{}, ErrCapability
	}
	defer root.Close()
	out := Enrollment{Receipt: s.receipt}
	fixed, writer := sha256.New(), sha256.New()
	fmt.Fprintf(fixed, "%q %q %s\n", destination, prior.Name, parent)
	var hooks bool
	var configMode os.FileMode
	for _, node := range nodes {
		if ctx.Err() != nil {
			return Enrollment{}, failure(ctx, ErrCanceled)
		}
		// Use the original bounded inventory and its deterministic order.
		// Every other path, including any extra hook or lock, stays in Fixed.
		id, digest, err := enrollmentEntry(root, node)
		if err != nil {
			return Enrollment{}, err
		}
		h := fixed
		switch node.name {
		case ".git/config":
			h = writer
			configMode = node.info.Mode()
			out.ConfigID = sha256.Sum256([]byte(id))
			out.Config = digest
		case ".git/hooks":
			if node.info.Mode() != os.ModeDir|0700 {
				return Enrollment{}, ErrChanged
			}
			h = writer
			hooks = true
		case ".git/hooks/pre-commit":
			if node.info.Mode() != 0700 || digest != sha256.Sum256(guard.Program()) {
				return Enrollment{}, ErrChanged
			}
			h = writer
			out.Guard = true
		case ".git/engram-encrypted-v1":
			if node.info.Mode() != 0600 || node.info.Size() != 65 {
				return Enrollment{}, ErrChanged
			}
			out.Marked = true
			continue
		}
		fmt.Fprintf(h, "%q %d %s %x\n", node.name, node.info.Mode(), id, digest)
	}
	if hooks != out.Guard || hooks && configMode != 0600 || out.Config == ([32]byte{}) || absent(original) != nil {
		return Enrollment{}, ErrChanged
	}
	if _, err := s.match(ctx, nil); err != nil {
		return Enrollment{}, err
	}
	out.Fixed = [32]byte(fixed.Sum(nil))
	out.Writer = [32]byte(writer.Sum(nil))
	return out, nil
}

func enrollmentEntry(root *os.Root, node observed) (string, [32]byte, error) {
	var digest [32]byte
	f, err := root.OpenFile(node.name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", digest, ErrChanged
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !unchanged(node.info, info) {
		return "", digest, ErrChanged
	}
	id := host.Identity(f, info)
	if id == "" {
		return "", digest, ErrCapability
	}
	if !info.IsDir() {
		h := sha256.New()
		if n, err := io.Copy(h, io.LimitReader(f, info.Size()+1)); err != nil || n != info.Size() {
			return "", digest, ErrChanged
		}
		digest = [32]byte(h.Sum(nil))
	}
	// A crash can precede the writer or marker's last durability barrier.
	switch node.name {
	case ".git/config", ".git/hooks/pre-commit", ".git/hooks", ".git/engram-encrypted-v1", ".git":
		if f.Sync() != nil {
			return "", digest, ErrUncertain
		}
	}
	return id, digest, nil
}
