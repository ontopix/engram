//go:build darwin && arm64 && !ios

package journalstore

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"os"
	"strconv"
	"syscall"

	"github.com/ontopix/engram/internal/encrypted/clonejournal"
)

const (
	maxImages = 512
	maxTotal  = 64 << 20
	adminMax  = 16 << 20
	dataMax   = 2 << 20
)

type seal = clonejournal.Seal

func valid(s seal) bool {
	return s.Generation > 0 && s.Digest != [32]byte{}
}

func nameOf(s seal) string {
	return fmt.Sprintf("%020d-%x", s.Generation, s.Digest)
}

func parseName(name string) (seal, error) {
	if len(name) != 20+1+64 {
		return seal{}, unavailable
	}
	g, err := strconv.ParseUint(name[:20], 10, 64)
	var s seal
	s.Generation = g
	_, decodeErr := hex.Decode(s.Digest[:], []byte(name[21:]))
	if err != nil || decodeErr != nil || !valid(s) || nameOf(s) != name {
		return seal{}, unavailable
	}
	return s, nil
}

// This local format marker distinguishes roles and detects accidental
// relocation across opens. Only the independent seal confers authority.
func (s storage) header() []byte {
	return fmt.Appendf(nil, "journalstore/1 %s %d %d %d %d\n",
		s.kind, s.id.device, s.id.inode, s.id.birth.Sec, s.id.birth.Nsec)
}

type stamp struct {
	identity
	size    int64
	changed syscall.Timespec
}

func (d *directory) private(info os.FileInfo, err error) (stamp, error) {
	if err != nil || info.Mode() != 0600 {
		return stamp{}, unavailable
	}
	stat := info.Sys().(*syscall.Stat_t)
	if stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 || stat.Dev != d.id.device {
		return stamp{}, unavailable
	}
	return stamp{identify(stat), info.Size(), stat.Ctimespec}, nil
}

// Hash every file, retaining only the requested image. Bound the read even
// if the file grows after lstat. Check the descriptor and its name again.
func (d *directory) read(name string, before stamp, digest [32]byte, keep bool, buf []byte) ([]byte, error) {
	f, err := d.root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, unavailable
	}
	defer f.Close()
	if got, err := d.private(f.Stat()); err != nil || got != before {
		return nil, unavailable
	}
	hash := sha256.New()
	var out io.Writer = hash
	var raw bytes.Buffer
	if keep {
		raw.Grow(int(before.size))
		out = io.MultiWriter(hash, &raw)
	}
	n, err := io.CopyBuffer(out, io.LimitReader(f, before.size+1), buf)
	if err != nil || n != before.size || !bytes.Equal(hash.Sum(nil), digest[:]) {
		return nil, unavailable
	}
	if got, err := d.private(f.Stat()); err != nil || got != before {
		return nil, unavailable
	}
	if got, err := d.private(d.root.Lstat(name)); err != nil || got != before {
		return nil, unavailable
	}
	return raw.Bytes(), nil
}

type inventory struct {
	files   map[string]stamp
	changed syscall.Timespec
	total   int64
	raw     []byte
}

// Directory ctime also covers a name added after enumeration began.
func (d *directory) changed() (syscall.Timespec, error) {
	var stat syscall.Stat_t
	if syscall.Fstat(int(d.dir.Fd()), &stat) != nil {
		return syscall.Timespec{}, unavailable
	}
	return stat.Ctimespec, nil
}

// Only an empty directory or a complete set of private images is usable.
// Data writers serialize the whole CAS, so every generation has exactly
// one image. Admin writers may independently prepare competing images.
func (d *directory) scan(want seal) (inventory, error) {
	if d.check() != nil {
		return inventory{}, unavailable
	}
	start, err := d.changed()
	if err != nil {
		return inventory{}, unavailable
	}
	list, err := d.root.Open(".")
	if err != nil {
		return inventory{}, unavailable
	}
	names, err := list.Readdirnames(maxImages + 2)
	if closeErr := list.Close(); closeErr != nil || err != nil && err != io.EOF || len(names) > maxImages+1 {
		return inventory{}, unavailable
	}
	inv := inventory{files: make(map[string]stamp, len(names)), changed: start}
	seen := make(map[uint64]bool)
	buf := make([]byte, 32<<10)
	for _, name := range names {
		file, err := d.private(d.root.Lstat(name))
		if err != nil || file.size <= 0 || file.size > d.limit || d.ctx.Err() != nil {
			return inventory{}, unavailable
		}
		inv.files[name] = file
		if name == marker {
			header := d.header()
			if file.size != int64(len(header)) {
				return inventory{}, unavailable
			}
			if _, err := d.read(name, file, sha256.Sum256(header), false, buf); err != nil {
				return inventory{}, unavailable
			}
			continue
		}
		s, err := parseName(name)
		if err != nil || file.size > maxTotal-inv.total {
			return inventory{}, unavailable
		}
		if d.kind == "data" && (seen[s.Generation] || s.Generation > uint64(len(names)-1)) {
			return inventory{}, unavailable
		}
		seen[s.Generation] = true
		inv.total += file.size
		raw, err := d.read(name, file, s.Digest, s == want, buf)
		if err != nil {
			return inventory{}, unavailable
		}
		if s == want {
			inv.raw = raw
		}
	}
	_, marked := inv.files[marker]
	if len(names) != 0 && (!marked || len(names) == 1) || len(inv.files) != len(names) || d.check() != nil {
		return inventory{}, unavailable
	}
	if end, err := d.changed(); err != nil || end != start {
		return inventory{}, unavailable
	}
	return inv, nil
}

// Check the complete preimage plus exactly the files we created, including
// file identities. A matching digest alone would miss a replaced file.
func (d *directory) verify(inv inventory, s seal, image []byte) error {
	got, err := d.scan(s)
	if err != nil || got.changed != inv.changed || !maps.Equal(got.files, inv.files) || !bytes.Equal(got.raw, image) {
		return unavailable
	}
	return nil
}

// Create directly at the immutable name. No rename, unlink or truncation,
// even on failure. A complete repeated Put must flush again in case an
// earlier writer died between writing the last byte and the full flush.
func (d *directory) persist(files map[string]stamp, name string, raw []byte) error {
	prior, exists := files[name]
	flags := os.O_CREATE | os.O_EXCL | os.O_WRONLY
	if exists {
		flags = os.O_RDONLY
	}
	if d.check() != nil {
		return unavailable
	}
	f, err := d.root.OpenFile(name, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return unavailable
	}
	info, err := d.private(f.Stat())
	if err != nil || exists && info != prior || !exists && info.size != 0 {
		f.Close()
		return unavailable
	}
	if !exists {
		_, err = f.Write(raw)
	}
	if err == nil {
		err = flush(f)
	}
	after, statErr := d.private(f.Stat())
	if closeErr := f.Close(); err != nil || statErr != nil || closeErr != nil ||
		after.identity != info.identity || after.size != int64(len(raw)) {
		return unavailable
	}
	files[name] = after
	return nil
}

func (d *directory) put(inv *inventory, s seal, raw []byte) error {
	name := nameOf(s)
	if _, exists := inv.files[name]; exists {
		if !bytes.Equal(inv.raw, raw) {
			return unavailable
		}
	} else if len(inv.files) >= maxImages+1 || int64(len(raw)) > maxTotal-inv.total {
		return unavailable
	}
	if len(inv.files) == 0 && d.persist(inv.files, marker, d.header()) != nil {
		return unavailable
	}
	if d.persist(inv.files, name, raw) != nil || flush(d.dir) != nil {
		return unavailable
	}
	var err error
	inv.changed, err = d.changed()
	return err
}
