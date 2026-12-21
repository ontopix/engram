//go:build !darwin && !linux

package optemp

import "context"

// Workspace is unavailable on this platform: Open always fails with a
// capability error, so encrypted commands that need scratch space refuse to
// run instead of choosing an unchecked directory.
type Workspace struct{}

func Open(context.Context, Options) (*Workspace, error) {
	return nil, fail(KindCapability, "open workspace", ErrUnsupported)
}

func (w *Workspace) Path() string                { return "" }
func (w *Workspace) Budget() uint64              { return 0 }
func (w *Workspace) Debug() bool                 { return false }
func (w *Workspace) Trace() *Trace               { return nil }
func (w *Workspace) RecordStaging(string) error  { return nil }
func (w *Workspace) Close(error) (string, error) { return "", nil }
func Sweep(Options) (int, error)                 { return 0, nil }
func ProtectedStaging(Options) map[string]bool   { return map[string]bool{} }
func CleanDebug(Options) (int, error)            { return 0, nil }
func DebugReport(Options) (int, int64, error)    { return 0, 0, nil }
