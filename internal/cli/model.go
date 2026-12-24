package cli

import "strings"

// CommandName is the stable dot-separated command name used by protocol v1.
type CommandName string

const (
	CommandInit                   CommandName = "init"
	CommandClone                  CommandName = "clone"
	CommandAttach                 CommandName = "attach"
	CommandDetach                 CommandName = "detach"
	CommandSetup                  CommandName = "setup"
	CommandConfigAttachmentAdd    CommandName = "config.attachment.add"
	CommandConfigAttachmentRemove CommandName = "config.attachment.remove"
	CommandConfigHarness          CommandName = "config.harness"
	CommandConfigShow             CommandName = "config.show"
	CommandConfigSyncGrant        CommandName = "config.sync.grant"
	CommandConfigSyncRevoke       CommandName = "config.sync.revoke"
	CommandConfigSyncShow         CommandName = "config.sync.show"
	CommandConfigPrune            CommandName = "config.prune"
	CommandConfigRevoke           CommandName = "config.revoke"
	CommandConfigMigrate          CommandName = "config.migrate"
	CommandConfigEncryptionSet    CommandName = "config.encryption.set"
	CommandConfigEncryptionShow   CommandName = "config.encryption.show"
	CommandConfigEncryptionUnset  CommandName = "config.encryption.unset"
	CommandStatus                 CommandName = "status"
	CommandDiff                   CommandName = "diff"
	CommandLog                    CommandName = "log"
	CommandAdd                    CommandName = "add"
	CommandCheck                  CommandName = "check"
	CommandRoutines               CommandName = "routines"
	CommandFmt                    CommandName = "fmt"
	CommandNew                    CommandName = "new"
	CommandMove                   CommandName = "mv"
	CommandSchemaInventory        CommandName = "schema.inventory"
	CommandSchemaList             CommandName = "schema.list"
	CommandSchemaShow             CommandName = "schema.show"
	CommandSchemaCopy             CommandName = "schema.copy"
	CommandCommit                 CommandName = "commit"
	CommandRevert                 CommandName = "revert"
	CommandHooksList              CommandName = "hooks.list"
	CommandHooksTrust             CommandName = "hooks.trust"
	CommandHooksRevoke            CommandName = "hooks.revoke"
	CommandDoctor                 CommandName = "doctor"
	CommandPull                   CommandName = "pull"
	CommandPush                   CommandName = "push"
	CommandSync                   CommandName = "sync"
	CommandShared                 CommandName = "shared"
	CommandExport                 CommandName = "export"
	CommandBackup                 CommandName = "backup"
	CommandRestore                CommandName = "restore"
	CommandKeyNew                 CommandName = "key.new"
	CommandKeyPublic              CommandName = "key.public"
	CommandKeyPassword            CommandName = "key.password"
	CommandKeyList                CommandName = "key.list"
	CommandKeyImport              CommandName = "key.import"
	CommandVersion                CommandName = "version"
)

type StorePolicy uint8

const (
	StoreAllowed StorePolicy = iota
	StoreForbidden
	StoreConditional
	StoreRequired
)

type OptionSpec struct {
	Name       string
	Aliases    []string
	ValueName  string
	Required   bool
	Repeatable bool
	Allowed    []string
}

func (o OptionSpec) TakesValue() bool { return o.ValueName != "" }

func (o OptionSpec) accepts(value string) bool {
	if len(o.Allowed) == 0 {
		return true
	}
	for _, allowed := range o.Allowed {
		if value == allowed {
			return true
		}
	}
	return false
}

type PositionalSpec struct {
	Names []string
	Min   int
	Max   int // -1 means unbounded.
}

type CommandSpec struct {
	Name    CommandName
	Path    []string
	Usage   string
	Summary string
	// Help is optional prose printed after Usage by an explicit --help. A
	// usage error prints Usage alone.
	Help        string
	Positionals PositionalSpec
	Options     []OptionSpec
	Store       StorePolicy
	Validate    func(*Invocation) *ProtocolError
}

type CommandGroupSpec struct {
	Name    string
	Summary string
}

type HelpCategorySpec struct {
	Title    string
	Commands []string
}

type Model struct {
	Globals        []OptionSpec
	Commands       []CommandSpec
	CommandGroups  []CommandGroupSpec
	HelpCategories []HelpCategorySpec
}

func flag(name string, aliases ...string) OptionSpec {
	return OptionSpec{Name: name, Aliases: aliases}
}

func value(name, valueName string, aliases ...string) OptionSpec {
	return OptionSpec{Name: name, Aliases: aliases, ValueName: valueName}
}

func repeatedValue(name, valueName string, aliases ...string) OptionSpec {
	return OptionSpec{Name: name, Aliases: aliases, ValueName: valueName, Repeatable: true}
}

func enumValue(name, valueName string, allowed []string, aliases ...string) OptionSpec {
	return OptionSpec{Name: name, Aliases: aliases, ValueName: valueName, Allowed: allowed}
}

func requiredValue(name, valueName string) OptionSpec {
	return OptionSpec{Name: name, Aliases: []string{"--" + name}, ValueName: valueName, Required: true}
}

func positionals(minimum, maximum int, names ...string) PositionalSpec {
	return PositionalSpec{Names: names, Min: minimum, Max: maximum}
}

// EncryptionOptions are accepted by every command that can run over the
// encrypted transport. The checkout decides the mode: these options only
// supply the identity or assert the expectation.
func encryptionOptions(assertion bool) []OptionSpec {
	options := []OptionSpec{
		value("private-key", "FILE", "--private-key"),
		value("private-key-password-env", "NAME", "--private-key-password-env"),
		value("private-key-password-file", "FILE", "--private-key-password-file"),
		flag("no-input", "--no-input"),
	}
	if assertion {
		options = append([]OptionSpec{flag("encrypted", "--encrypted")}, options...)
	}
	return options
}

const commitHelp = "Options:\n" +
	"  -m MESSAGE   Commit message\n" +
	"  --dry-run    Prepare and validate without writing anything\n" +
	"  --fmt        Regenerate the catalog and routine listing regions of the staged\n" +
	"               candidate, as engram fmt would, and stage them into the commit.\n" +
	"               Uses staged bytes only: unstaged and untracked files are never\n" +
	"               listed. Fails, changing nothing, when a README it would rewrite\n" +
	"               has unstaged edits. Without --fmt a stale catalog is E405.\n" +
	"  --sync       Synchronize after the commit\n" +
	"  --no-sync    Do not synchronize, even with a synchronization grant"

const encryptionUsage = "[--private-key FILE] [--private-key-password-env NAME|--private-key-password-file FILE] [--no-input]"

func with(options []OptionSpec, more ...OptionSpec) []OptionSpec {
	return append(append([]OptionSpec(nil), options...), more...)
}

// DefaultModel is the single source of truth for the v1 command grammar.
func DefaultModel() *Model {
	dryRun := flag("dry-run", "--dry-run")
	message := value("message", "MESSAGE", "-m")
	state := enumValue("state", "STATE", []string{"accepted", "working", "staged"}, "--state")
	maxAttempts := value("max-attempts", "N", "--max-attempts")
	directory := value("path", "DIRECTORY", "--path")
	encrypted := encryptionOptions(true)
	keyOnly := encryptionOptions(false)
	passwordChoice := []OptionSpec{value("password-env", "NAME", "--password-env"), value("password-file", "FILE", "--password-file"), flag("no-password", "--no-password"), flag("no-input", "--no-input")}
	clonePin := []OptionSpec{value("ref", "REF", "--ref"), value("pin", "PIN", "--pin"), value("root-key", "FILE", "--root-key")}

	return &Model{
		CommandGroups: []CommandGroupSpec{
			{Name: "config", Summary: "Inspect and edit project setup, preferences and authorizations"},
			{Name: "schema", Summary: "Inspect and copy schemas"},
			{Name: "hooks", Summary: "Inspect and manage preparation-hook trust"},
			{Name: "key", Summary: "Create and manage private key files for encrypted transport"},
		},
		HelpCategories: []HelpCategorySpec{
			{Title: "Create, obtain, and connect stores", Commands: []string{"init", "clone", "attach", "detach", "setup", "config"}},
			{Title: "Inspect state", Commands: []string{"status", "shared", "diff", "log", "check", "routines"}},
			{Title: "Work on the current draft", Commands: []string{"add", "fmt", "new", "mv", "schema"}},
			{Title: "Accept and undo changes", Commands: []string{"commit", "revert"}},
			{Title: "Manage hooks and trust", Commands: []string{"hooks"}},
			{Title: "Synchronize repositories", Commands: []string{"pull", "push", "sync", "export", "backup", "restore", "key"}},
			{Title: "Diagnose and inspect runtime", Commands: []string{"doctor", "version"}},
		},
		Globals: []OptionSpec{
			value("store", "PATH", "-s", "--store"),
			enumValue("format", "FORMAT", []string{"text", "json"}, "--format"),
			flag("no-color", "--no-color"),
			flag("quiet", "-q", "--quiet"),
			flag("debug", "--debug"),
			value("tmp-dir", "DIR", "--tmp-dir"),
			flag("help", "-h", "--help"),
			flag("version", "-V", "--version"),
		},
		Commands: []CommandSpec{
			{Name: CommandInit, Path: []string{"init"}, Usage: "engram init [PATH] [--schema TYPE_REF]... [--private-key FILE] [--dry-run]", Summary: "Create or initialize a managed store", Positionals: positionals(0, 1, "PATH"), Options: with(keyOnly, repeatedValue("schema", "TYPE_REF", "--schema"), dryRun), Store: StoreForbidden, Validate: validateKeyed(nil)},
			{Name: CommandClone, Path: []string{"clone"}, Usage: "engram clone URL [PATH]\nengram clone --encrypted URL PATH --ref REF --pin PIN [--root-key FILE] [--name NAME --email EMAIL] " + encryptionUsage, Summary: "Clone a managed store into a new directory", Positionals: positionals(1, 2, "URL", "PATH"), Options: with(encrypted, with(clonePin, value("name", "NAME", "--name"), value("email", "EMAIL", "--email"))...), Store: StoreForbidden, Validate: validateKeyed(nil)},
			{Name: CommandAttach, Path: []string{"attach"}, Usage: "engram attach STORE [--project PATH] [--memory-file FILE]", Summary: "Attach a store through a project memory manifest", Positionals: positionals(1, 1, "STORE"), Options: []OptionSpec{value("project", "PATH", "--project"), value("memory-file", "FILE", "--memory-file")}, Store: StoreForbidden},
			{Name: CommandDetach, Path: []string{"detach"}, Usage: "engram detach STORE [--project PATH] [--memory-file FILE]", Summary: "Detach a store from a project memory manifest", Positionals: positionals(1, 1, "STORE"), Options: []OptionSpec{value("project", "PATH", "--project"), value("memory-file", "FILE", "--memory-file")}, Store: StoreForbidden},
			{Name: CommandSetup, Path: []string{"setup"}, Usage: "engram setup [--harness HARNESS] [--project PATH] [--memory-file FILE] [--check-history] [--dry-run]", Summary: "Converge project memories and agent-harness integration", Positionals: positionals(0, 0), Options: []OptionSpec{enumValue("harness", "HARNESS", []string{"claude-code", "codex"}, "--harness"), value("project", "PATH", "--project"), value("memory-file", "FILE", "--memory-file"), flag("check-history", "--check-history"), dryRun}, Store: StoreForbidden},
			{Name: CommandConfigAttachmentAdd, Path: []string{"config", "attachment", "add"}, Usage: "engram config attachment add NAME URL [--project PATH]", Summary: "Declare a project memory repository", Positionals: positionals(2, 2, "NAME", "URL"), Options: []OptionSpec{value("project", "PATH", "--project")}, Store: StoreForbidden},
			{Name: CommandConfigAttachmentRemove, Path: []string{"config", "attachment", "remove"}, Usage: "engram config attachment remove NAME [--project PATH]", Summary: "Remove a declared memory repository", Positionals: positionals(1, 1, "NAME"), Options: []OptionSpec{value("project", "PATH", "--project")}, Store: StoreForbidden},
			{Name: CommandConfigHarness, Path: []string{"config", "harness"}, Usage: "engram config harness HARNESS [--project PATH]", Summary: "Set the default project harness", Positionals: positionals(1, 1, "HARNESS"), Options: []OptionSpec{value("project", "PATH", "--project")}, Store: StoreForbidden},
			{Name: CommandConfigShow, Path: []string{"config", "show"}, Usage: "engram config show [--project PATH]\nengram config show --user", Summary: "Show declarative project setup or user preferences", Positionals: positionals(0, 0), Options: []OptionSpec{value("project", "PATH", "--project"), flag("user", "--user")}, Store: StoreForbidden, Validate: validateConfigShow},
			{Name: CommandConfigSyncGrant, Path: []string{"config", "sync", "grant"}, Usage: "engram config sync grant [REMOTE [BRANCH]] [--max-attempts N]", Summary: "Authorize synchronization after every commit of this clone", Positionals: positionals(0, 2, "REMOTE", "BRANCH"), Options: []OptionSpec{maxAttempts}, Store: StoreAllowed, Validate: validateSyncAttempts},
			{Name: CommandConfigSyncRevoke, Path: []string{"config", "sync", "revoke"}, Usage: "engram config sync revoke", Summary: "Remove this clone's synchronization grant", Positionals: positionals(0, 0), Store: StoreAllowed},
			{Name: CommandConfigSyncShow, Path: []string{"config", "sync", "show"}, Usage: "engram config sync show", Summary: "Show this clone's synchronization grant", Positionals: positionals(0, 0), Store: StoreAllowed},
			{Name: CommandConfigPrune, Path: []string{"config", "prune"}, Usage: "engram config prune [--dry-run]", Summary: "Remove trust entries of clones that no longer exist or match", Positionals: positionals(0, 0), Options: []OptionSpec{dryRun}, Store: StoreForbidden},
			{Name: CommandConfigRevoke, Path: []string{"config", "revoke"}, Usage: "engram config revoke", Summary: "Remove every authorization of this clone", Positionals: positionals(0, 0), Store: StoreAllowed},
			{Name: CommandConfigMigrate, Path: []string{"config", "migrate"}, Usage: "engram config migrate [--dry-run]", Summary: "Convert rc.13 hook trust and grant registries into trust.json", Positionals: positionals(0, 0), Options: []OptionSpec{dryRun}, Store: StoreForbidden},
			{Name: CommandConfigEncryptionSet, Path: []string{"config", "encryption", "set"}, Usage: "engram config encryption set --private-key FILE [--password-env NAME]", Summary: "Set this clone's default private key", Positionals: positionals(0, 0), Options: []OptionSpec{requiredValue("private-key", "FILE"), value("password-env", "NAME", "--password-env")}, Store: StoreAllowed},
			{Name: CommandConfigEncryptionShow, Path: []string{"config", "encryption", "show"}, Usage: "engram config encryption show", Summary: "Show this clone's default private key", Positionals: positionals(0, 0), Store: StoreAllowed},
			{Name: CommandConfigEncryptionUnset, Path: []string{"config", "encryption", "unset"}, Usage: "engram config encryption unset", Summary: "Remove this clone's default private key", Positionals: positionals(0, 0), Store: StoreAllowed},
			{Name: CommandStatus, Path: []string{"status"}, Usage: "engram status [--encrypted] [--queue] " + encryptionUsage, Summary: "Show working draft and initial candidate status", Positionals: positionals(0, 0), Options: with(encrypted, flag("queue", "--queue")), Store: StoreAllowed, Validate: validateKeyed(nil)},
			{Name: CommandShared, Path: []string{"shared"}, Usage: "engram shared [REMOTE [BRANCH]] [--refresh] [--export PATH]", Summary: "Verify the last observed shared revision", Positionals: positionals(0, 2, "REMOTE", "BRANCH"), Options: []OptionSpec{flag("refresh", "--refresh"), value("export", "PATH", "--export")}, Store: StoreAllowed},
			{Name: CommandDiff, Path: []string{"diff"}, Usage: "engram diff [REV-A [REV-B]] [--staged|--cached] [--stat|--name-only]\nengram diff --since REV [--stat|--name-only]", Summary: "Show changes between store states", Positionals: positionals(0, 2, "REV-A", "REV-B"), Options: []OptionSpec{flag("staged", "--staged", "--cached"), value("since", "REV", "--since"), flag("stat", "--stat"), flag("name-only", "--name-only")}, Store: StoreAllowed, Validate: validateDiff},
			{Name: CommandLog, Path: []string{"log"}, Usage: "engram log [-n COUNT] [--oneline]", Summary: "Show accepted store history", Positionals: positionals(0, 0), Options: []OptionSpec{value("count", "COUNT", "-n"), flag("oneline", "--oneline")}, Store: StoreAllowed, Validate: validateLog},
			{Name: CommandAdd, Path: []string{"add"}, Usage: "engram add PATH...\nengram add --all", Summary: "Add working draft changes to the initial candidate", Positionals: positionals(0, -1, "PATH"), Options: []OptionSpec{flag("all", "--all")}, Store: StoreAllowed, Validate: validateAdd},
			{Name: CommandCheck, Path: []string{"check"}, Usage: "engram check [PATH]\nengram check --accepted\nengram check --history\nengram check --staged\nengram check --base BASE --candidate CANDIDATE", Summary: "Validate a snapshot, candidate, or transition", Positionals: positionals(0, 1, "PATH"), Options: []OptionSpec{flag("accepted", "--accepted"), flag("history", "--history"), flag("staged", "--staged"), value("base", "BASE", "--base"), value("candidate", "CANDIDATE", "--candidate")}, Store: StoreConditional, Validate: validateCheck},
			{Name: CommandRoutines, Path: []string{"routines"}, Usage: "engram routines", Summary: "List the routines a store declares", Positionals: positionals(0, 0), Store: StoreAllowed},
			{Name: CommandFmt, Path: []string{"fmt"}, Usage: "engram fmt [PATH...] [--check] [--dry-run]", Summary: "Regenerate catalog and routine listing regions", Positionals: positionals(0, -1, "PATH"), Options: []OptionSpec{flag("check", "--check"), dryRun}, Store: StoreAllowed},
			{Name: CommandNew, Path: []string{"new"}, Usage: "engram new TYPE_REF PATH --description TEXT [--fields FILE] [--body FILE|-] [--title TEXT] [--dry-run]", Summary: "Create one typed record and update its catalog", Positionals: positionals(2, 2, "TYPE_REF", "PATH"), Options: []OptionSpec{value("description", "TEXT", "--description"), value("fields", "FILE", "--fields"), value("body", "FILE|-", "--body"), value("title", "TEXT", "--title"), dryRun}, Store: StoreAllowed, Validate: validateNew},
			{Name: CommandMove, Path: []string{"mv"}, Usage: "engram mv FROM TO [--dry-run]", Summary: "Move one record and preserve link meaning", Positionals: positionals(2, 2, "FROM", "TO"), Options: []OptionSpec{dryRun}, Store: StoreAllowed},
			{Name: CommandSchemaInventory, Path: []string{"schema", "inventory"}, Usage: "engram schema inventory", Summary: "List schemas bundled with the CLI", Positionals: positionals(0, 0), Store: StoreForbidden},
			{Name: CommandSchemaList, Path: []string{"schema", "list"}, Usage: "engram schema list [--at PATH]", Summary: "List schemas visible at a content path", Positionals: positionals(0, 0), Options: []OptionSpec{value("at", "PATH", "--at")}, Store: StoreAllowed},
			{Name: CommandSchemaShow, Path: []string{"schema", "show"}, Usage: "engram schema show TYPE_REF [--at PATH]", Summary: "Show one resolved local schema", Positionals: positionals(1, 1, "TYPE_REF"), Options: []OptionSpec{value("at", "PATH", "--at")}, Store: StoreAllowed},
			{Name: CommandSchemaCopy, Path: []string{"schema", "copy"}, Usage: "engram schema copy TYPE_REF [--to SCOPE] [--dry-run]", Summary: "Copy one bundled schema into a store", Positionals: positionals(1, 1, "TYPE_REF"), Options: []OptionSpec{value("to", "SCOPE", "--to"), dryRun}, Store: StoreAllowed},
			{Name: CommandCommit, Path: []string{"commit"}, Usage: "engram commit -m MESSAGE [--fmt] [--sync|--no-sync] " + encryptionUsage + "\nengram commit --dry-run [--fmt] [-m MESSAGE]", Summary: "Prepare, validate, and accept the initial candidate", Help: commitHelp, Positionals: positionals(0, 0), Options: with(keyOnly, message, dryRun, flag("fmt", "--fmt"), flag("sync", "--sync"), flag("no-sync", "--no-sync")), Store: StoreAllowed, Validate: validateKeyed(validateCommit)},
			{Name: CommandRevert, Path: []string{"revert"}, Usage: "engram revert COMMIT [-m MESSAGE] [--dry-run]", Summary: "Revert an accepted commit through a new transaction", Positionals: positionals(1, 1, "COMMIT"), Options: []OptionSpec{message, dryRun}, Store: StoreAllowed, Validate: validateOptionalMessage},
			{Name: CommandHooksList, Path: []string{"hooks", "list"}, Usage: "engram hooks list [--state accepted|working|staged]", Summary: "List hooks and their local trust state", Positionals: positionals(0, 0), Options: []OptionSpec{state}, Store: StoreAllowed},
			{Name: CommandHooksTrust, Path: []string{"hooks", "trust"}, Usage: "engram hooks trust [--state accepted|working|staged]", Summary: "Trust one complete selected hook set", Positionals: positionals(0, 0), Options: []OptionSpec{state}, Store: StoreAllowed},
			{Name: CommandHooksRevoke, Path: []string{"hooks", "revoke"}, Usage: "engram hooks revoke [HOOK...]", Summary: "Revoke hook trust grants", Positionals: positionals(0, -1, "HOOK"), Store: StoreAllowed},
			{Name: CommandDoctor, Path: []string{"doctor"}, Usage: "engram doctor [PATH] [--check-history] [--recover] [--format text|json]\nengram doctor --recover --encrypted " + encryptionUsage + "\nengram doctor --clean-debug", Summary: "Diagnose integration and recovery state", Positionals: positionals(0, 1, "PATH"), Options: with(encrypted, flag("check-history", "--check-history"), flag("recover", "--recover"), flag("clean-debug", "--clean-debug")), Store: StoreConditional, Validate: validateKeyed(validateDoctor)},
			{Name: CommandPull, Path: []string{"pull"}, Usage: "engram pull [REMOTE [BRANCH]] [--if-stale DURATION] [--encrypted] " + encryptionUsage + "\nengram pull --continue\nengram pull --abort", Summary: "Synchronize accepted history from a remote", Positionals: positionals(0, 2, "REMOTE", "BRANCH"), Options: with(encrypted, flag("continue", "--continue"), flag("abort", "--abort"), value("if-stale", "DURATION", "--if-stale")), Store: StoreAllowed, Validate: validateKeyed(validatePull)},
			{Name: CommandPush, Path: []string{"push"}, Usage: "engram push [REMOTE [BRANCH]] [--encrypted] " + encryptionUsage + "\nengram push --encrypted --new-empty --remote URL --ref REF " + encryptionUsage, Summary: "Publish accepted history to a remote", Positionals: positionals(0, 2, "REMOTE", "BRANCH"), Options: with(encrypted, value("remote", "URL", "--remote"), value("ref", "REF", "--ref"), flag("new-empty", "--new-empty")), Store: StoreAllowed, Validate: validateKeyed(nil)},
			{Name: CommandSync, Path: []string{"sync"}, Usage: "engram sync [REMOTE [BRANCH]] [--max-attempts N] [--keep-replay] [--expect-remote BASE] [--lock-timeout DURATION] [--recover]\nengram sync [--encrypted] [--drain|--watch DURATION] [--recover] " + encryptionUsage, Summary: "Integrate remote history and publish local history", Positionals: positionals(0, 2, "REMOTE", "BRANCH"), Options: with(encrypted, maxAttempts, flag("keep-replay", "--keep-replay"), value("expect-remote", "BASE", "--expect-remote"), value("lock-timeout", "DURATION", "--lock-timeout"), flag("drain", "--drain"), value("watch", "DURATION", "--watch"), flag("recover", "--recover")), Store: StoreAllowed, Validate: validateKeyed(validateSync)},
			{Name: CommandExport, Path: []string{"export"}, Usage: "engram export --encrypted URL PATH --ref REF --pin PIN [--root-key FILE] [--path DIRECTORY] [--revision OID] " + encryptionUsage, Summary: "Export a directory at a published encrypted revision", Positionals: positionals(2, 2, "URL", "PATH"), Options: with(encrypted, with(clonePin, directory, value("revision", "OID", "--revision"))...), Store: StoreForbidden, Validate: validateKeyed(nil)},
			{Name: CommandBackup, Path: []string{"backup"}, Usage: "engram backup --pending --out FILE " + encryptionUsage, Summary: "Save encrypted commits that are not yet published", Positionals: positionals(0, 0), Options: with(keyOnly, flag("pending", "--pending"), value("out", "FILE", "--out")), Store: StoreAllowed, Validate: validateKeyed(nil)},
			{Name: CommandRestore, Path: []string{"restore"}, Usage: "engram restore --pending --in FILE --expect-backup SHA256 --to PATH " + encryptionUsage, Summary: "Recover saved unpublished commits into a new checkout for review", Positionals: positionals(0, 0), Options: with(keyOnly, flag("pending", "--pending"), value("in", "FILE", "--in"), value("expect-backup", "SHA256", "--expect-backup"), value("to", "PATH", "--to")), Store: StoreAllowed, Validate: validateKeyed(nil)},
			{Name: CommandKeyNew, Path: []string{"key", "new"}, Usage: "engram key new --out FILE [--pub FILE] [--password-env NAME|--password-file FILE|--no-password] [--no-input]", Summary: "Create a private key file and its public key", Positionals: positionals(0, 0), Options: with(passwordChoice, value("out", "FILE", "--out"), value("pub", "FILE", "--pub")), Store: StoreForbidden, Validate: validateKeyed(nil)},
			{Name: CommandKeyPublic, Path: []string{"key", "public"}, Usage: "engram key public --private-key FILE [--out FILE] [--private-key-password-env NAME|--private-key-password-file FILE] [--no-input]", Summary: "Write or print the public key of a private key file", Positionals: positionals(0, 0), Options: with(keyOnly, value("out", "FILE", "--out")), Store: StoreForbidden, Validate: validateKeyed(nil)},
			{Name: CommandKeyPassword, Path: []string{"key", "password"}, Usage: "engram key password --private-key FILE [--private-key-password-env NAME|--private-key-password-file FILE] [--password-env NAME|--password-file FILE|--no-password] [--no-input]", Summary: "Add, change or remove the password of a private key file", Positionals: positionals(0, 0), Options: with(keyOnly, passwordChoice[:3]...), Store: StoreForbidden, Validate: validateKeyed(nil)},
			{Name: CommandKeyList, Path: []string{"key", "list"}, Usage: "engram key list [--path DIRECTORY]", Summary: "List effective public key fingerprints for a directory", Positionals: positionals(0, 0), Options: []OptionSpec{directory}, Store: StoreAllowed, Validate: validateKeyed(nil)},
			{Name: CommandKeyImport, Path: []string{"key", "import"}, Usage: "engram key import --home DIR --out FILE [--password-env NAME|--password-file FILE|--no-password] [--no-input]", Summary: "Convert a 1.0.0-rc.13 encrypted home into a private key file (unlock key on stdin)", Positionals: positionals(0, 0), Options: with(passwordChoice, value("home", "DIR", "--home"), value("out", "FILE", "--out")), Store: StoreForbidden, Validate: validateKeyed(nil)},
			{Name: CommandVersion, Path: []string{"version"}, Usage: "engram version [--format text|json]", Summary: "Show CLI and specification compatibility", Positionals: positionals(0, 0), Store: StoreForbidden},
		},
	}
}

func (m *Model) globalOption(alias string) (OptionSpec, bool) {
	return findOption(m.Globals, alias)
}

func (c *CommandSpec) option(alias string) (OptionSpec, bool) {
	return findOption(c.Options, alias)
}

func findOption(options []OptionSpec, alias string) (OptionSpec, bool) {
	for _, option := range options {
		for _, candidate := range option.Aliases {
			if alias == candidate {
				return option, true
			}
		}
	}
	return OptionSpec{}, false
}

func (m *Model) command(path []string) *CommandSpec {
	for i := range m.Commands {
		candidate := &m.Commands[i]
		if len(candidate.Path) != len(path) {
			continue
		}
		if strings.Join(candidate.Path, "\x00") == strings.Join(path, "\x00") {
			return candidate
		}
	}
	return nil
}

func (m *Model) isGroup(name string) bool {
	for _, group := range m.CommandGroups {
		if group.Name == name {
			return true
		}
	}
	for _, command := range m.Commands {
		if len(command.Path) > 1 && command.Path[0] == name {
			return true
		}
	}
	return false
}

func (m *Model) isTopLevel(name string) bool {
	for _, command := range m.Commands {
		if command.Path[0] == name {
			return true
		}
	}
	return false
}

func (m *Model) pathPrefix(path []string) bool {
	for _, command := range m.Commands {
		if len(command.Path) <= len(path) {
			continue
		}
		matched := true
		for index := range path {
			if command.Path[index] != path[index] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}
