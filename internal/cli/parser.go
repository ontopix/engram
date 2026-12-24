package cli

import (
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type OutputFormat string

const (
	FormatText OutputFormat = "text"
	FormatJSON OutputFormat = "json"
)

type GlobalOptions struct {
	Store        string
	StoreSet     bool
	Format       OutputFormat
	NoColor      bool
	Quiet        bool
	Help         bool
	VersionAlias bool
	// Debug keeps the operation workspace for diagnosis (--debug or
	// ENGRAM_DEBUG=1). TmpDir is the explicit temporary root (--tmp-dir or
	// ENGRAM_TMPDIR); empty selects the platform default. The environment is
	// applied by App.Run, never by Parse.
	Debug     bool
	TmpDir    string
	TmpDirSet bool
}

type OptionValues map[string][]string

func (v OptionValues) Has(name string) bool {
	_, ok := v[name]
	return ok
}

func (v OptionValues) One(name string) (string, bool) {
	values, ok := v[name]
	if !ok || len(values) == 0 {
		return "", false
	}
	return values[len(values)-1], true
}

func (v OptionValues) All(name string) []string {
	return append([]string(nil), v[name]...)
}

type Invocation struct {
	Command   *CommandSpec
	Group     string
	Globals   GlobalOptions
	Options   OptionValues
	Arguments []string
}

func (i *Invocation) CommandName() *CommandName {
	if i == nil || i.Command == nil {
		return nil
	}
	name := i.Command.Name
	return &name
}

type ParseFailure struct {
	Command     *CommandName
	Globals     GlobalOptions
	Error       *ProtocolError
	Help        *Invocation
	HelpOnly    bool
	Suggestions []string
}

func Parse(model *Model, arguments []string) (*Invocation, *ParseFailure) {
	if model == nil {
		model = DefaultModel()
	}
	invocation := &Invocation{
		Globals: GlobalOptions{Format: FormatText},
		Options: make(OptionValues),
	}
	seenGlobals := make(map[string]bool)
	optionsEnabled := true
	index := 0
	var commandPath []string
	explicitCommand := false

	for index < len(arguments) && invocation.Command == nil {
		token := arguments[index]
		if optionsEnabled && token == "--" {
			optionsEnabled = false
			index++
			continue
		}
		if optionsEnabled {
			if option, ok := model.globalOption(token); ok {
				next, parseError := consumeGlobal(invocation, seenGlobals, option, arguments, index)
				if parseError != nil {
					return nil, failureWithHelp(invocation, parseError)
				}
				index = next
				continue
			}
			if strings.HasPrefix(token, "-") && token != "-" {
				return nil, failureWithHelp(invocation, usageError("unknown global option %q", token))
			}
		}

		if len(commandPath) == 0 {
			if !model.isTopLevel(token) {
				failed := failure(invocation, usageError("unknown command %q", token))
				failed.Suggestions = commandSuggestions(model, "", token)
				return nil, failed
			}
			commandPath = append(commandPath, token)
			explicitCommand = true
			index++
			if model.isGroup(token) {
				invocation.Group = token
				continue
			}
			invocation.Command = model.command(commandPath)
			continue
		}

		commandPath = append(commandPath, token)
		index++
		invocation.Command = model.command(commandPath)
		if invocation.Command == nil && model.pathPrefix(commandPath) {
			invocation.Group = strings.Join(commandPath, " ")
			continue
		}
		if invocation.Command == nil {
			group := strings.Join(commandPath[:len(commandPath)-1], " ")
			failed := failureWithHelp(invocation, usageError("unknown %s subcommand %q", group, token))
			failed.Suggestions = commandSuggestions(model, group, token)
			return nil, failed
		}
	}

	if invocation.Command == nil {
		switch {
		case invocation.Globals.VersionAlias && invocation.Group == "":
			invocation.Command = model.command([]string{"version"})
		case invocation.Globals.Help:
			return invocation, validateHelp(invocation)
		case invocation.Group != "":
			return nil, failureWithHelp(invocation, usageError("%s requires a subcommand", invocation.Group))
		default:
			return nil, helpOnlyFailure(invocation, usageError("a command is required"))
		}
	}

	for index < len(arguments) {
		token := arguments[index]
		if optionsEnabled && token == "--" {
			optionsEnabled = false
			index++
			continue
		}
		if optionsEnabled {
			if option, ok := invocation.Command.option(token); ok {
				next, parseError := consumeCommandOption(invocation, option, arguments, index)
				if parseError != nil {
					return nil, failureWithHelp(invocation, parseError)
				}
				index = next
				continue
			}
			if option, ok := model.globalOption(token); ok {
				next, parseError := consumeGlobal(invocation, seenGlobals, option, arguments, index)
				if parseError != nil {
					return nil, failureWithHelp(invocation, parseError)
				}
				index = next
				continue
			}
			if strings.HasPrefix(token, "-") && token != "-" {
				return nil, failureWithHelp(invocation, usageError("unknown option %q for %s", token, invocation.Command.Name))
			}
		}
		invocation.Arguments = append(invocation.Arguments, token)
		index++
	}

	if invocation.Globals.VersionAlias && explicitCommand {
		return nil, failureWithHelp(invocation, usageError("--version cannot be combined with another command"))
	}
	if invocation.Globals.VersionAlias && invocation.Globals.Help {
		return nil, failureWithHelp(invocation, usageError("--version cannot be combined with --help"))
	}
	if invocation.Globals.Help {
		return invocation, validateHelp(invocation)
	}
	if parseError := validateInvocation(invocation); parseError != nil {
		return nil, failureWithHelp(invocation, parseError)
	}
	return invocation, nil
}

func consumeGlobal(invocation *Invocation, seen map[string]bool, option OptionSpec, arguments []string, index int) (int, *ProtocolError) {
	if seen[option.Name] {
		return index, usageError("global option %s cannot be repeated", option.Aliases[len(option.Aliases)-1])
	}
	seen[option.Name] = true
	valueText := ""
	if option.TakesValue() {
		if index+1 >= len(arguments) {
			return index, usageError("option %s requires %s", arguments[index], option.ValueName)
		}
		valueText = arguments[index+1]
		if !option.accepts(valueText) {
			return index, usageError("invalid %s value %q", option.ValueName, valueText)
		}
	}

	switch option.Name {
	case "store":
		invocation.Globals.Store = valueText
		invocation.Globals.StoreSet = true
	case "format":
		invocation.Globals.Format = OutputFormat(valueText)
	case "no-color":
		invocation.Globals.NoColor = true
	case "quiet":
		invocation.Globals.Quiet = true
	case "help":
		invocation.Globals.Help = true
	case "version":
		invocation.Globals.VersionAlias = true
	case "debug":
		invocation.Globals.Debug = true
	case "tmp-dir":
		if strings.TrimSpace(valueText) == "" || strings.HasPrefix(valueText, "-") || strings.ContainsRune(valueText, 0) {
			return index, usageError("option --tmp-dir requires DIR")
		}
		invocation.Globals.TmpDir = valueText
		invocation.Globals.TmpDirSet = true
	}
	if option.TakesValue() {
		return index + 2, nil
	}
	return index + 1, nil
}

func consumeCommandOption(invocation *Invocation, option OptionSpec, arguments []string, index int) (int, *ProtocolError) {
	if invocation.Options.Has(option.Name) && !option.Repeatable {
		return index, usageError("option %s cannot be repeated", arguments[index])
	}
	valueText := ""
	if option.TakesValue() {
		if index+1 >= len(arguments) {
			return index, usageError("option %s requires %s", arguments[index], option.ValueName)
		}
		valueText = arguments[index+1]
		if !option.accepts(valueText) {
			return index, usageError("invalid %s value %q", option.ValueName, valueText)
		}
	}
	invocation.Options[option.Name] = append(invocation.Options[option.Name], valueText)
	if option.TakesValue() {
		return index + 2, nil
	}
	return index + 1, nil
}

func validateHelp(invocation *Invocation) *ParseFailure {
	if invocation.Globals.Format == FormatJSON {
		return failure(invocation, usageError("JSON help is not part of protocol v1"))
	}
	if invocation.Globals.StoreSet && (invocation.Command == nil || invocation.Command.Store == StoreForbidden) {
		return failure(invocation, usageError("--store is not accepted by this command"))
	}
	return nil
}

func validateInvocation(invocation *Invocation) *ProtocolError {
	positional := invocation.Command.Positionals
	count := len(invocation.Arguments)
	if count < positional.Min {
		return usageError("%s requires %s", invocation.Command.Name, positionalDescription(positional))
	}
	if positional.Max >= 0 && count > positional.Max {
		return usageError("too many arguments for %s", invocation.Command.Name)
	}
	if invocation.Globals.StoreSet && invocation.Command.Store == StoreForbidden {
		return usageError("--store is not accepted by %s", invocation.Command.Name)
	}
	if invocation.Command.Store == StoreRequired && !invocation.Globals.StoreSet {
		return usageError("%s requires --store PATH", invocation.Command.Name)
	}
	for _, option := range invocation.Command.Options {
		if option.Required && !invocation.Options.Has(option.Name) {
			return usageError("%s requires --%s %s", invocation.Command.Name, option.Name, option.ValueName)
		}
	}
	if invocation.Command.Validate != nil {
		return invocation.Command.Validate(invocation)
	}
	return nil
}

// EncryptedOnly lists the options that exist only on the encrypted
// transport. The handler rejects them in plain mode.
var EncryptedOnly = []string{"pin", "root-key", "new-empty", "drain", "watch", "queue", "ref", "remote", "name", "email", "revision", "path"}

// validateKeyed checks the value shape of the encryption options and of
// the encrypted-only options of a command, then runs next.
func validateKeyed(next func(*Invocation) *ProtocolError) func(*Invocation) *ProtocolError {
	return func(invocation *Invocation) *ProtocolError {
		if err := validateEncryptionValues(invocation); err != nil {
			return err
		}
		if next != nil {
			return next(invocation)
		}
		return nil
	}
}

func validateEncryptionValues(invocation *Invocation) *ProtocolError {
	if v, ok := invocation.Options.One("watch"); ok {
		if invocation.Options.Has("drain") {
			return usageError("--drain and --watch are mutually exclusive")
		}
		window, err := ParseDurationOption("--watch", v, 5*time.Minute)
		if err != nil || window < time.Second {
			return usageError("--watch requires a duration between 1s and 5m")
		}
	}
	// A missing value must not silently consume a following option.
	validValue := func(text string) bool {
		return strings.TrimSpace(text) != "" && !strings.HasPrefix(text, "-")
	}
	for _, option := range invocation.Command.Options {
		text, supplied := invocation.Options.One(option.Name)
		if !supplied || !option.TakesValue() {
			continue
		}
		if !validValue(text) && !(text == "-" && option.Name == "private-key-password-file") {
			return usageError("option --%s requires %s", option.Name, option.ValueName)
		}
		switch option.Name {
		case "expect-backup":
			if len(text) != 64 || strings.Trim(text, "0123456789abcdef") != "" {
				return usageError("--expect-backup requires a lowercase SHA-256 digest")
			}
		case "pin", "revision":
			if (len(text) != 40 && len(text) != 64) || strings.Trim(text, "0123456789abcdef") != "" {
				return usageError("--%s requires a full lowercase hexadecimal outer commit ID", option.Name)
			}
		case "path":
			if !fs.ValidPath(text) || strings.ContainsAny(text, "\\\x00") {
				return usageError("--path requires a relative directory or .")
			}
		case "private-key-password-env", "password-env":
			if !validVariable(text) {
				return usageError("--%s requires an environment variable NAME matching [A-Z_][A-Z0-9_]{0,127}, not ENGRAM_*, GIT_* or LC_ALL", option.Name)
			}
		}
	}
	password := 0
	for _, name := range []string{"password-env", "password-file", "no-password"} {
		if invocation.Options.Has(name) {
			password++
		}
	}
	if password > 1 {
		return usageError("--password-env, --password-file and --no-password are mutually exclusive")
	}
	if invocation.Options.Has("private-key-password-env") && invocation.Options.Has("private-key-password-file") {
		return usageError("--private-key-password-env and --private-key-password-file are mutually exclusive")
	}
	if invocation.Options.Has("name") != invocation.Options.Has("email") {
		return usageError("--name and --email must be provided together")
	}
	return nil
}

func validVariable(name string) bool {
	if len(name) == 0 || len(name) > 128 || name == "LC_ALL" || strings.HasPrefix(name, "ENGRAM_") || strings.HasPrefix(name, "GIT_") {
		return false
	}
	for i, r := range name {
		if r == '_' || r >= 'A' && r <= 'Z' || i > 0 && r >= '0' && r <= '9' {
			continue
		}
		return false
	}
	return true
}

func positionalDescription(specification PositionalSpec) string {
	if len(specification.Names) == 0 {
		return "no positional arguments"
	}
	return strings.Join(specification.Names[:min(specification.Min, len(specification.Names))], " and ")
}

func validateDiff(invocation *Invocation) *ProtocolError {
	if invocation.Options.Has("staged") && len(invocation.Arguments) != 0 {
		return usageError("--staged cannot be combined with revisions")
	}
	if invocation.Options.Has("since") && (invocation.Options.Has("staged") || len(invocation.Arguments) != 0) {
		return usageError("--since cannot be combined with --staged or positional revisions")
	}
	if invocation.Options.Has("stat") && invocation.Options.Has("name-only") {
		return usageError("--stat and --name-only are mutually exclusive")
	}
	return nil
}

func validateLog(invocation *Invocation) *ProtocolError {
	valueText, ok := invocation.Options.One("count")
	if !ok {
		return nil
	}
	count, conversionError := strconv.ParseInt(valueText, 10, 32)
	if conversionError != nil || count < 1 || count > 2147483647 {
		return usageError("COUNT must be an integer from 1 through 2147483647")
	}
	return nil
}

func validateAdd(invocation *Invocation) *ProtocolError {
	all := invocation.Options.Has("all")
	if all && len(invocation.Arguments) != 0 {
		return usageError("--all cannot be combined with paths")
	}
	if !all && len(invocation.Arguments) == 0 {
		return usageError("add requires one or more paths or --all")
	}
	return nil
}

func validateCheck(invocation *Invocation) *ProtocolError {
	accepted := invocation.Options.Has("accepted")
	history := invocation.Options.Has("history")
	staged := invocation.Options.Has("staged")
	base := invocation.Options.Has("base")
	candidate := invocation.Options.Has("candidate")

	selected := 0
	if accepted {
		selected++
	}
	if history {
		selected++
	}
	if staged {
		selected++
	}
	if base || candidate {
		selected++
	}
	if selected > 1 {
		return usageError("check forms are mutually exclusive")
	}
	if base != candidate {
		return usageError("--base and --candidate must be provided together")
	}
	if selected != 0 && len(invocation.Arguments) != 0 {
		return usageError("explicit check modes cannot be combined with PATH")
	}
	if invocation.Globals.StoreSet && (len(invocation.Arguments) != 0 || base || candidate) {
		return usageError("--store is not accepted by explicit-path or snapshot-pair check")
	}
	return nil
}

func validateNew(invocation *Invocation) *ProtocolError {
	if !invocation.Options.Has("description") {
		return usageError("new requires --description TEXT")
	}
	if invocation.Options.Has("body") && invocation.Options.Has("title") {
		return usageError("--body and --title are mutually exclusive")
	}
	return nil
}

func validateCommit(invocation *Invocation) *ProtocolError {
	if invocation.Options.Has("private-key") && invocation.Options.Has("dry-run") {
		return usageError("--private-key cannot be combined with --dry-run")
	}
	message, hasMessage := invocation.Options.One("message")
	if !hasMessage && !invocation.Options.Has("dry-run") {
		return usageError("commit requires -m MESSAGE unless --dry-run is used")
	}
	if invocation.Options.Has("sync") && invocation.Options.Has("no-sync") {
		return usageError("--sync and --no-sync are mutually exclusive")
	}
	if invocation.Options.Has("dry-run") && (invocation.Options.Has("sync") || invocation.Options.Has("no-sync")) {
		return usageError("--dry-run never synchronizes and cannot be combined with --sync or --no-sync")
	}
	if hasMessage {
		return validateMessage(message)
	}
	return nil
}

func validateOptionalMessage(invocation *Invocation) *ProtocolError {
	message, ok := invocation.Options.One("message")
	if !ok {
		return nil
	}
	return validateMessage(message)
}

func validateMessage(message string) *ProtocolError {
	if message == "" || !utf8.ValidString(message) || strings.ContainsAny(message, "\x00\r") || strings.HasSuffix(message, "\n") {
		return usageError("MESSAGE must be non-empty UTF-8 with no NUL, CR, or final LF")
	}
	return nil
}

func validateDoctor(invocation *Invocation) *ProtocolError {
	if invocation.Options.Has("clean-debug") && (invocation.Globals.StoreSet || len(invocation.Arguments) != 0 ||
		invocation.Options.Has("recover") || invocation.Options.Has("check-history")) {
		return usageError("--clean-debug cannot be combined with PATH, --store, --recover or --check-history")
	}
	if invocation.Globals.StoreSet && len(invocation.Arguments) != 0 {
		return usageError("--store cannot be combined with positional doctor PATH")
	}
	return nil
}

func validatePull(invocation *Invocation) *ProtocolError {
	continueReplay := invocation.Options.Has("continue")
	abortReplay := invocation.Options.Has("abort")
	if continueReplay && abortReplay {
		return usageError("--continue and --abort are mutually exclusive")
	}
	if (continueReplay || abortReplay) && len(invocation.Arguments) != 0 {
		return usageError("replay control cannot be combined with REMOTE or BRANCH")
	}
	if value, ok := invocation.Options.One("if-stale"); ok {
		if continueReplay || abortReplay {
			return usageError("--if-stale cannot be combined with replay control")
		}
		if _, err := ParseDurationOption("--if-stale", value, MaxStaleness); err != nil {
			return err
		}
	}
	return nil
}

// MaxStaleness bounds pull --if-stale.
const MaxStaleness = 7 * 24 * time.Hour

// MaxLockTimeout bounds sync --lock-timeout.
const MaxLockTimeout = 10 * time.Minute

// MaxSyncAttempts bounds --max-attempts.
const MaxSyncAttempts = 10

// ParseDurationOption parses a non-negative Go duration such as 30s or 5m,
// at most maximum.
func ParseDurationOption(name, value string, maximum time.Duration) (time.Duration, *ProtocolError) {
	parsed, err := time.ParseDuration(value)
	if err != nil || parsed < 0 || parsed > maximum {
		return 0, usageError("%s takes a duration such as 30s or 5m, at most %s", name, maximum)
	}
	return parsed, nil
}

// ParseAttempts parses --max-attempts.
func ParseAttempts(value string) (int, *ProtocolError) {
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < 1 || parsed > MaxSyncAttempts || strconv.Itoa(parsed) != value {
		return 0, usageError("--max-attempts takes an integer from 1 to %d", MaxSyncAttempts)
	}
	return parsed, nil
}

func validateSyncAttempts(invocation *Invocation) *ProtocolError {
	if value, ok := invocation.Options.One("max-attempts"); ok {
		if _, err := ParseAttempts(value); err != nil {
			return err
		}
	}
	return nil
}

func validateSync(invocation *Invocation) *ProtocolError {
	if value, ok := invocation.Options.One("expect-remote"); ok {
		if invocation.Options.Has("keep-replay") || invocation.Options.Has("max-attempts") {
			return usageError("--expect-remote never replays or retries and cannot be combined with --keep-replay or --max-attempts")
		}
		if invocation.Options.Has("recover") {
			return usageError("--expect-remote never changes local state and cannot be combined with --recover")
		}
		id, tip, _ := strings.Cut(value, ":")
		if len(id) != 64 || (len(tip) != 40 && len(tip) != 64) || strings.Trim(id+tip, "0123456789abcdef") != "" {
			return usageError("--expect-remote requires the base returned by shared")
		}
	}
	if err := validateSyncAttempts(invocation); err != nil {
		return err
	}
	if value, ok := invocation.Options.One("lock-timeout"); ok {
		if _, err := ParseDurationOption("--lock-timeout", value, MaxLockTimeout); err != nil {
			return err
		}
	}
	return nil
}

func failure(invocation *Invocation, protocolError *ProtocolError) *ParseFailure {
	return &ParseFailure{Command: invocation.CommandName(), Globals: invocation.Globals, Error: protocolError}
}

func failureWithHelp(invocation *Invocation, protocolError *ProtocolError) *ParseFailure {
	failed := failure(invocation, protocolError)
	failed.Help = invocation
	return failed
}

func helpOnlyFailure(invocation *Invocation, protocolError *ProtocolError) *ParseFailure {
	failed := failureWithHelp(invocation, protocolError)
	failed.HelpOnly = true
	return failed
}

func (i Invocation) String() string {
	if i.Command == nil {
		return ""
	}
	return fmt.Sprintf("%s %s", i.Command.Name, strings.Join(i.Arguments, " "))
}

func validateConfigShow(invocation *Invocation) *ProtocolError {
	if invocation.Options.Has("user") && invocation.Options.Has("project") {
		return usageError("config show --user shows user preferences and cannot be combined with --project")
	}
	return nil
}
