//go:build linux && !android && (amd64 || arm64) && ed25519lab

package wire

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"testing"
)

func TestSodiumLabStaticELF(t *testing.T) {
	path, pin := labInputs(t)
	image := must(pinnedLabImage(path, pin))
	// ELF64 little-endian e_type, e_machine and first program header.
	phoff := binary.LittleEndian.Uint64(image[32:])
	for name, edit := range map[string]func([]byte){
		"shared":      func(b []byte) { binary.LittleEndian.PutUint16(b[16:], uint16(elf.ET_DYN)) },
		"machine":     func(b []byte) { binary.LittleEndian.PutUint16(b[18:], uint16(elf.EM_NONE)) },
		"interpreter": func(b []byte) { binary.LittleEndian.PutUint32(b[phoff:], uint32(elf.PT_INTERP)) },
		"dynamic":     func(b []byte) { binary.LittleEndian.PutUint32(b[phoff:], uint32(elf.PT_DYNAMIC)) },
	} {
		b := bytes.Clone(image)
		edit(b)
		if nativeLabImage(b) {
			t.Fatal("accepted invalid ELF", name)
		}
	}
}
