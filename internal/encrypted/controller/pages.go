//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

package controller

import (
	"context"
	"os"
	"syscall"

	"github.com/ontopix/engram/internal/encrypted/outergit"
)

// Bound the scratch space consumed by untrusted cold pages. Use a
// fraction of available space on this host. The budget is independent
// of the number of records in a valid channel. Each individual page
// still has the same object and expansion bounds as an ordinary fetch.
type pageFiles struct {
	dir       string
	remaining uint64
	mappings  [][]byte
}

func (p *pageFiles) attach(ctx context.Context, dir string) context.Context {
	p.dir = dir
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) == nil && st.Bsize > 0 && st.Bavail > 0 {
		p.remaining = uint64(st.Bavail) / 16 * uint64(st.Bsize)
	}
	return outergit.WithPageStorage(ctx, p.retain)
}
func (p *pageFiles) close() {
	for _, data := range p.mappings {
		_ = syscall.Munmap(data)
	}
	p.mappings = nil
}

// Keep encrypted payloads in unlinked storage until the caller checks
// their signatures in forward order. Each record occupies contiguous bytes.
func (p *pageFiles) retain(line []outergit.Entry) error {
	f, err := os.CreateTemp(p.dir, "page-")
	if err != nil {
		return outergit.ErrUnavailable
	}
	defer f.Close()
	if os.Remove(f.Name()) != nil {
		return outergit.ErrUnavailable
	}
	size := 0
	for _, e := range line {
		for i := range len(e.Payloads) {
			b := e.Payloads[part(i)]
			if uint64(len(b)) > p.remaining {
				return outergit.ErrLimit
			}
			if _, err = f.Write(b); err != nil {
				return outergit.ErrUnavailable
			}
			p.remaining -= uint64(len(b))
			size += len(b)
		}
	}
	if size == 0 || f.Sync() != nil {
		return outergit.ErrUnavailable
	}
	buf, err := syscall.Mmap(int(f.Fd()), 0, size, syscall.PROT_READ, syscall.MAP_PRIVATE)
	if err != nil {
		return outergit.ErrUnavailable
	}
	p.mappings = append(p.mappings, buf)
	for _, e := range line {
		length := 0
		for _, b := range e.Payloads {
			length += len(b)
		}
		record := buf[:length:length]
		for i := range len(e.Payloads) {
			n := len(e.Payloads[part(i)])
			e.Payloads[part(i)] = record[:n]
			record = record[n:]
		}
		buf = buf[length:]
	}
	return nil
}
