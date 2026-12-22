package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"

	"github.com/ontopix/engram/internal/optemp"
	engramversion "github.com/ontopix/engram/internal/version"
)

type Result struct {
	Outcome Outcome
	Value   any
	Error   *ProtocolError
	// Text optionally replaces the generic human-readable rendering. It is
	// deliberately ignored by JSON mode, whose envelope is derived only from
	// Value and Error.
	Text TextRenderer
}

// TextRenderer writes one command-specific human presentation. Protocol
// results stay separate so presentation-only flags cannot change JSON.
type TextRenderer interface {
	RenderText(io.Writer) error
}

// TextRendererFunc adapts a function to TextRenderer.
type TextRendererFunc func(io.Writer) error

func (f TextRendererFunc) RenderText(output io.Writer) error { return f(output) }

type Handler interface {
	Run(context.Context, *Invocation) Result
}

type HandlerFunc func(context.Context, *Invocation) Result

func (f HandlerFunc) Run(ctx context.Context, invocation *Invocation) Result {
	return f(ctx, invocation)
}

type App struct {
	Model    *Model
	Handlers map[CommandName]Handler
	Version  engramversion.Provider
	// Stdin is the byte source for commands whose explicit grammar accepts
	// standard input (currently `new --body -`). Keeping it on the application
	// makes parser invocations pure while allowing embedders and tests to supply
	// a bounded reader instead of inheriting process-global state.
	Stdin io.Reader
	// Getenv reads ENGRAM_DEBUG and ENGRAM_TMPDIR. Nil reads no environment,
	// so library callers and tests are independent of the host; the
	// executable sets it to os.Getenv.
	Getenv func(string) string
}

func NewApp() *App {
	model := DefaultModel()
	app := &App{
		Model:    model,
		Handlers: make(map[CommandName]Handler, len(model.Commands)),
		Version:  engramversion.NewProvider(),
		Stdin:    io.LimitReader(emptyReader{}, 0),
	}
	for _, command := range model.Commands {
		name := command.Name
		app.Handlers[name] = HandlerFunc(func(context.Context, *Invocation) Result {
			return Result{
				Outcome: OutcomeError,
				Error: &ProtocolError{
					Kind:    ErrorCapability,
					Message: fmt.Sprintf("%s is not registered in this application", name),
				},
			}
		})
	}
	app.Handlers[CommandVersion] = HandlerFunc(func(ctx context.Context, _ *Invocation) Result {
		return Result{Outcome: OutcomeOK, Value: app.Version.Info(ctx)}
	})
	return app
}

// emptyReader is the allocation-free default input for library callers. The
// executable replaces it with os.Stdin; commands never read it unless their
// explicit option selects standard input.
type emptyReader struct{}

func (emptyReader) Read([]byte) (int, error) { return 0, io.EOF }

func (a *App) Run(ctx context.Context, arguments []string, stdout, stderr io.Writer) int {
	invocation, parseFailure := Parse(a.Model, arguments)
	if parseFailure != nil {
		return writeParseFailure(stdout, stderr, a.Model, parseFailure)
	}
	if envError := a.applyEnvironment(&invocation.Globals); envError != nil {
		return writeFailure(stdout, stderr, invocation.Globals, invocation.CommandName(), envError)
	}
	if invocation.Globals.Help {
		if writeError := WriteHelp(stdout, a.Model, invocation); writeError != nil {
			return writeFailure(stdout, stderr, invocation.Globals, invocation.CommandName(), &ProtocolError{Kind: ErrorIO, Message: writeError.Error()})
		}
		return OutcomeOK.ExitStatus()
	}

	handler, ok := a.Handlers[invocation.Command.Name]
	if !ok {
		return writeFailure(stdout, stderr, invocation.Globals, invocation.CommandName(), &ProtocolError{Kind: ErrorInternal, Message: "missing command handler"})
	}
	// A workspace kept by debug mode is named only on standard error, once,
	// after the handler returns; JSON results never carry its path.
	var keptMu sync.Mutex
	var kept []string
	ctx = optemp.WithReporter(ctx, func(path string) {
		keptMu.Lock()
		defer keptMu.Unlock()
		kept = append(kept, path)
	})
	result := handler.Run(ctx, invocation)
	if invocation.Globals.Debug {
		keptMu.Lock()
		for _, path := range kept {
			fmt.Fprintln(stderr, optemp.KeptMessage(path))
		}
		keptMu.Unlock()
	}
	if result.Outcome == "" {
		result.Outcome = OutcomeError
	}
	if result.Outcome == OutcomeError && result.Error == nil {
		result.Error = &ProtocolError{Kind: ErrorInternal, Message: "error result has no error payload"}
	}
	if invocation.Globals.Format == FormatJSON {
		envelope := NewEnvelope(invocation.CommandName(), result.Outcome, result.Value, result.Error)
		envelope.Debug = invocation.Globals.Debug
		if writeError := WriteEnvelope(stdout, envelope); writeError != nil {
			fmt.Fprintf(stderr, "engram: %s\n", writeError)
			return OutcomeError.ExitStatus()
		}
		return result.Outcome.ExitStatus()
	}
	if result.Outcome == OutcomeError {
		fmt.Fprintf(stderr, "engram: %s\n", result.Error.Message)
		return result.Outcome.ExitStatus()
	}
	if invocation.Command.Name == CommandVersion {
		info := result.Value.(engramversion.Info)
		fmt.Fprintf(stdout, "engram %s\n", info.CLIVersion)
		return result.Outcome.ExitStatus()
	}
	if invocation.Globals.Quiet && result.Outcome == OutcomeOK {
		return result.Outcome.ExitStatus()
	}
	if result.Text != nil {
		if err := result.Text.RenderText(stdout); err != nil {
			fmt.Fprintf(stderr, "engram: %s\n", err)
			return OutcomeError.ExitStatus()
		}
		return result.Outcome.ExitStatus()
	}
	if result.Value != nil {
		// Protocol v1 leaves the exact human prose non-normative. A stable,
		// indented rendering keeps every closed result field visible until a
		// command elects a more specialized human presentation, while JSON mode
		// above remains the machine contract.
		encoder := json.NewEncoder(stdout)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(result.Value); err != nil {
			fmt.Fprintf(stderr, "engram: %s\n", err)
			return OutcomeError.ExitStatus()
		}
	}
	return result.Outcome.ExitStatus()
}

func writeParseFailure(stdout, stderr io.Writer, model *Model, failed *ParseFailure) int {
	if failed.Globals.Format == FormatJSON {
		return writeFailure(stdout, stderr, failed.Globals, failed.Command, failed.Error)
	}
	if failed.Help == nil && len(failed.Suggestions) == 0 {
		return writeFailure(stdout, stderr, failed.Globals, failed.Command, failed.Error)
	}
	wroteSection := false
	if !failed.HelpOnly {
		fmt.Fprintf(stderr, "engram: %s\n", failed.Error.Message)
		wroteSection = true
	}
	if len(failed.Suggestions) > 0 {
		if wroteSection {
			fmt.Fprintln(stderr)
		}
		writeSuggestions(stderr, failed.Suggestions)
		wroteSection = true
	}
	if failed.Help != nil {
		if wroteSection {
			fmt.Fprintln(stderr)
		}
		_ = writeHelp(stderr, model, failed.Help, false)
	}
	return OutcomeError.ExitStatus()
}

func writeSuggestions(writer io.Writer, suggestions []string) {
	if len(suggestions) == 1 {
		fmt.Fprintf(writer, "Did you mean '%s'?\n", suggestions[0])
		return
	}
	fmt.Fprintln(writer, "Did you mean one of these?")
	for _, suggestion := range suggestions {
		fmt.Fprintf(writer, "  %s\n", suggestion)
	}
}

func writeFailure(stdout, stderr io.Writer, globals GlobalOptions, command *CommandName, protocolError *ProtocolError) int {
	if globals.Format == FormatJSON {
		envelope := NewEnvelope(command, OutcomeError, nil, protocolError)
		envelope.Debug = globals.Debug
		if writeError := WriteEnvelope(stdout, envelope); writeError != nil {
			fmt.Fprintf(stderr, "engram: %s\n", writeError)
		}
		return OutcomeError.ExitStatus()
	}
	fmt.Fprintf(stderr, "engram: %s\n", protocolError.Message)
	return OutcomeError.ExitStatus()
}

// applyEnvironment merges ENGRAM_DEBUG and ENGRAM_TMPDIR into globals. The
// command line wins: --tmp-dir overrides ENGRAM_TMPDIR, and --debug cannot be
// turned off by the environment. ENGRAM_DEBUG accepts 1 (on), 0 or empty
// (off); any other value is a usage error.
func (a *App) applyEnvironment(globals *GlobalOptions) *ProtocolError {
	if a.Getenv == nil {
		return nil
	}
	switch value := a.Getenv("ENGRAM_DEBUG"); value {
	case "", "0":
	case "1":
		globals.Debug = true
	default:
		return usageError("ENGRAM_DEBUG must be 1, 0 or empty")
	}
	if !globals.TmpDirSet {
		if value := a.Getenv("ENGRAM_TMPDIR"); value != "" {
			globals.TmpDir = value
			globals.TmpDirSet = true
		}
	}
	return nil
}
