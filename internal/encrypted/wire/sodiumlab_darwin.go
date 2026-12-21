//go:build darwin && arm64 && !ios

package wire

import (
	"bytes"
	"debug/macho"
)

// Link libsodium statically. Only the system runtime may be imported.
func nativeLabImage(image []byte) bool {
	bin, err := macho.NewFile(bytes.NewReader(image))
	if err != nil || bin.Type != macho.TypeExec || bin.Cpu != macho.CpuArm64 {
		return false
	}
	libs, err := bin.ImportedLibraries()
	return err == nil && len(libs) == 1 && libs[0] == "/usr/lib/libSystem.B.dylib"
}
