// Package optemp owns the per-invocation operation workspace: the one
// directory where a command keeps scratch files that may hold plaintext
// memory (outer Git databases, quarantined bundles, SSH control sockets).
//
// Layout, below a temporary root chosen once per invocation:
//
//	<root>/engram-<uid>/                  0700, checked on every use
//	<root>/engram-<uid>/op-<random>/      0700, one per invocation
//	    lock                              flock held for the life of the process
//	<root>/engram-<uid>/debug-<ts>-<rnd>/ a workspace kept by debug mode
//
// Nothing in a workspace is ever needed for recovery, so a workspace whose
// lock is not held is swept by the next invocation. Debug directories are
// never swept; doctor reports them and `doctor --clean-debug` removes them.
package optemp

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// Stage is the stage named by every temporary-storage failure.
const Stage = "temporary storage"

// DefaultMinBudget is the smallest workspace budget Open accepts when
// Options.MinBudget is zero.
const DefaultMinBudget uint64 = 16 << 20

// BudgetDivisor: a workspace may use 1/16 of the space available on its root,
// the rule the encrypted controller already applies to cold pages.
const BudgetDivisor = 16

// Options selects the temporary root and the debug behavior of one
// invocation. The caller resolves --tmp-dir, ENGRAM_TMPDIR and the
// configuration's tmp-dir into Root; optemp reads no flag, variable or file
// other than the platform defaults below.
type Options struct {
	// Root is the explicit temporary root. Empty selects the platform
	// default: macOS $TMPDIR, Linux $XDG_RUNTIME_DIR when it exists and has
	// room for the budget, otherwise /var/tmp.
	Root string
	// Debug keeps the workspace as debug-<UTC timestamp>-<random> on Close and
	// writes trace.log and staging.txt into it.
	Debug bool
	// MinBudget is the smallest acceptable budget; zero means
	// DefaultMinBudget.
	MinBudget uint64
}

func (o Options) minBudget() uint64 {
	if o.MinBudget == 0 {
		return DefaultMinBudget
	}
	return o.MinBudget
}

// Kind classifies a temporary-storage failure for the CLI error kinds.
type Kind string

const (
	// KindCapability: no usable root, too little space, or an unsupported
	// platform.
	KindCapability Kind = "capability"
	// KindIO: the filesystem failed while the workspace was being created,
	// kept or removed.
	KindIO Kind = "io"
	// KindCancelled: the context ended before the workspace was opened.
	KindCancelled Kind = "cancelled"
)

// Error is the typed failure of this package. Stage is always Stage.
type Error struct {
	Kind  Kind
	Stage string
	Op    string
	Err   error
}

func (e *Error) Error() string {
	if e.Err == nil {
		return e.Stage + ": " + e.Op
	}
	return e.Stage + ": " + e.Op + ": " + e.Err.Error()
}

func (e *Error) Unwrap() error { return e.Err }

func fail(kind Kind, op string, err error) error {
	return &Error{Kind: kind, Stage: Stage, Op: op, Err: err}
}

// KindOf returns the Kind of an optemp error, or "" for any other error.
func KindOf(err error) Kind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return ""
}

// ErrTooSmall is wrapped when the selected root has too little space.
var ErrTooSmall = errors.New("too little free space for the workspace budget")

// ErrUnsupported is wrapped on platforms without a workspace implementation.
var ErrUnsupported = errors.New("operation workspaces are not supported on this platform")

type reporterKey struct{}

// WithReporter returns a context whose workspaces call report with the path
// of every workspace that debug mode keeps. The CLI uses it to print the one
// stderr line that names the path; JSON results never carry it.
func WithReporter(ctx context.Context, report func(path string)) context.Context {
	return context.WithValue(ctx, reporterKey{}, report)
}

func reporterFrom(ctx context.Context) func(string) {
	if ctx == nil {
		return nil
	}
	report, _ := ctx.Value(reporterKey{}).(func(string))
	return report
}

// KeptMessage is the single stderr line announcing a kept workspace.
func KeptMessage(path string) string {
	return fmt.Sprintf("engram: debug files kept in %s; they may contain plaintext memory", path)
}

// IsStagingSibling reports whether a base name has the shape of a staging
// sibling: `.NAME.engram-XXXXXX`, `.engram-export-*` or `.engram-review-*`.
// RecordStaging and CleanDebug accept only such names, so a debug directory's
// staging.txt can never name an ordinary file for removal.
func IsStagingSibling(path string) bool {
	base := filepath.Base(path)
	if !strings.HasPrefix(base, ".") || strings.ContainsAny(base, "/\x00\n") {
		return false
	}
	if strings.HasPrefix(base, ".engram-export-") || strings.HasPrefix(base, ".engram-review-") {
		return len(base) > len(".engram-review-")
	}
	i := strings.LastIndex(base, ".engram-")
	return i > 1 && len(base) > i+len(".engram-")
}

// Redact replaces every value of a KEY=VALUE environment list, so traces
// record which variables a child received but never their values.
func Redact(environment []string) []string {
	out := make([]string, len(environment))
	for i, entry := range environment {
		name, _, found := strings.Cut(entry, "=")
		if !found {
			out[i] = "<redacted>"
			continue
		}
		out[i] = name + "=<redacted>"
	}
	return out
}

var sensitiveConfigKeys = []string{"extraheader", "token", "password", "secret", "authorization", "credential"}

// RedactArgs returns a copy of a command line in which URL user information
// and the values of sensitive `-c key=value` Git settings are redacted.
func RedactArgs(arguments []string) []string {
	out := make([]string, len(arguments))
	for i, argument := range arguments {
		out[i] = redactURL(argument)
		key, _, found := strings.Cut(argument, "=")
		if !found || i == 0 || arguments[i-1] != "-c" {
			continue
		}
		lower := strings.ToLower(key)
		for _, word := range sensitiveConfigKeys {
			if strings.Contains(lower, word) {
				out[i] = key + "=<redacted>"
				break
			}
		}
	}
	return out
}

func redactURL(argument string) string {
	scheme := strings.Index(argument, "://")
	if scheme < 0 {
		return argument
	}
	rest := argument[scheme+3:]
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	at := strings.LastIndex(rest[:end], "@")
	if at < 0 {
		return argument
	}
	return argument[:scheme+3] + "<redacted>@" + rest[at+1:]
}
