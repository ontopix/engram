//go:build linux && !android && (amd64 || arm64)

package wire

import (
	"bytes"
	"debug/elf"
	"runtime"
)

// Require a fully static executable, including libsodium and libc.
func nativeLabImage(image []byte) bool {
	machine := elf.EM_X86_64
	if runtime.GOARCH == "arm64" {
		machine = elf.EM_AARCH64
	}
	bin, err := elf.NewFile(bytes.NewReader(image))
	if err != nil || bin.Type != elf.ET_EXEC || bin.Class != elf.ELFCLASS64 ||
		bin.Data != elf.ELFDATA2LSB || bin.Machine != machine {
		return false
	}
	executable := false
	for _, prog := range bin.Progs {
		switch prog.Type {
		case elf.PT_INTERP, elf.PT_DYNAMIC:
			return false
		case elf.PT_LOAD:
			if prog.Flags&elf.PF_X != 0 {
				executable = true
			}
		}
	}
	return executable
}
