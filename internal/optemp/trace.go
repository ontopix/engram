package optemp

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Trace writes debug-*/trace.log: stages reached, timings, commands run
// (arguments only, redacted), exit statuses and the error that ended the run.
// A nil *Trace, which every non-debug workspace returns, discards everything,
// so callers trace unconditionally.
type Trace struct {
	mu    sync.Mutex
	out   io.Writer
	start time.Time
	now   func() time.Time
}

func newTrace(out io.Writer, now func() time.Time) *Trace {
	t := &Trace{out: out, now: now, start: now()}
	t.line("start", "")
	return t
}

func (t *Trace) line(kind, text string) {
	if t == nil || t.out == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	elapsed := t.now().Sub(t.start).Round(time.Microsecond)
	// One record per line: newlines inside text cannot forge another record.
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r", `\r`), "\n", `\n`)
	if text == "" {
		_, _ = fmt.Fprintf(t.out, "%s +%s %s\n", t.now().UTC().Format(time.RFC3339Nano), elapsed, kind)
		return
	}
	_, _ = fmt.Fprintf(t.out, "%s +%s %s %s\n", t.now().UTC().Format(time.RFC3339Nano), elapsed, kind, text)
}

// Stage records that the run reached a named stage.
func (t *Trace) Stage(name string) { t.line("stage", name) }

// Note records free text. Callers never pass memory content or secrets.
func (t *Trace) Note(format string, arguments ...any) {
	if t == nil {
		return
	}
	t.line("note", fmt.Sprintf(format, arguments...))
}

// Command records one child process: its redacted arguments, the names (not
// values) of its environment, its exit status and its duration. A negative
// status means the process could not start or was killed.
func (t *Trace) Command(arguments []string, environment []string, status int, duration time.Duration) {
	if t == nil {
		return
	}
	quoted := make([]string, 0, len(arguments))
	for _, argument := range RedactArgs(arguments) {
		quoted = append(quoted, strconv.Quote(argument))
	}
	text := strings.Join(quoted, " ") + " exit=" + strconv.Itoa(status) + " duration=" + duration.Round(time.Microsecond).String()
	if len(environment) > 0 {
		text += " env=" + strings.Join(Redact(environment), ",")
	}
	t.line("command", text)
}

// Finish records the error that ended the run, or success.
func (t *Trace) Finish(cause error) {
	if cause == nil {
		t.line("finish", "ok")
		return
	}
	t.line("finish", "error: "+cause.Error())
}
