package cli

import (
	"slices"
	"strings"
	"testing"
)

func TestParseCompleteCommandSurface(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
		want CommandName
	}{
		{"init", []string{"init", "memory", "--schema", "person@v1", "--schema", "project@v1", "--dry-run"}, CommandInit},
		{"clone", []string{"clone", "https://example.test/memory.git", "memory"}, CommandClone},
		{"attach", []string{"attach", "/memory", "--project", "/project", "--memory-file", "MEMORY.md"}, CommandAttach},
		{"detach", []string{"detach", "/memory"}, CommandDetach},
		{"setup", []string{"setup", "--harness", "codex", "--memory-file", "MEMORY.md", "--check-history", "--dry-run"}, CommandSetup},
		{"config attachment add", []string{"config", "attachment", "add", "project-memory", "git@github.com:ontopix/memory.git"}, CommandConfigAttachmentAdd},
		{"config attachment remove", []string{"config", "attachment", "remove", "project-memory"}, CommandConfigAttachmentRemove},
		{"config harness", []string{"config", "harness", "codex"}, CommandConfigHarness},
		{"config show", []string{"config", "show"}, CommandConfigShow},
		{"status", []string{"status"}, CommandStatus},
		{"shared", []string{"shared", "origin", "main", "--refresh", "--export", "new"}, CommandShared},
		{"guarded", []string{"sync", "--expect-remote", strings.Repeat("a", 64) + ":" + strings.Repeat("b", 40)}, CommandSync},
		{"diff", []string{"diff", "--cached", "--stat"}, CommandDiff},
		{"diff since", []string{"diff", "--since", "HEAD", "--name-only"}, CommandDiff},
		{"log", []string{"log", "-n", "10", "--oneline"}, CommandLog},
		{"add paths", []string{"add", "one.md", "topics"}, CommandAdd},
		{"add all", []string{"add", "--all"}, CommandAdd},
		{"check snapshot", []string{"check", "snapshot"}, CommandCheck},
		{"check accepted", []string{"check", "--accepted"}, CommandCheck},
		{"check history", []string{"check", "--history"}, CommandCheck},
		{"check staged", []string{"check", "--staged"}, CommandCheck},
		{"check pair", []string{"check", "--base", "base", "--candidate", "candidate"}, CommandCheck},
		{"fmt", []string{"fmt", "topics", "--check", "--dry-run"}, CommandFmt},
		{"new", []string{"new", "note@v1", "topics/new.md", "--description", "A note.", "--title", "New", "--dry-run"}, CommandNew},
		{"move", []string{"mv", "old.md", "new.md", "--dry-run"}, CommandMove},
		{"schema inventory", []string{"schema", "inventory"}, CommandSchemaInventory},
		{"schema list", []string{"schema", "list", "--at", "topics"}, CommandSchemaList},
		{"schema show", []string{"schema", "show", "note@v1", "--at", "topics"}, CommandSchemaShow},
		{"schema copy", []string{"schema", "copy", "person@v1", "--to", "topics", "--dry-run"}, CommandSchemaCopy},
		{"commit", []string{"commit", "-m", "Update memory", "--dry-run"}, CommandCommit},
		{"commit dry-run", []string{"commit", "--dry-run"}, CommandCommit},
		{"revert", []string{"revert", "HEAD", "-m", "Undo"}, CommandRevert},
		{"hooks list", []string{"hooks", "list", "--state", "working"}, CommandHooksList},
		{"hooks staged", []string{"hooks", "list", "--state", "staged"}, CommandHooksList},
		{"hooks trust", []string{"hooks", "trust"}, CommandHooksTrust},
		{"hooks revoke", []string{"hooks", "revoke", "20-catalog.py"}, CommandHooksRevoke},
		{"doctor", []string{"doctor", "--check-history", "--recover"}, CommandDoctor},
		{"pull", []string{"pull", "origin", "main"}, CommandPull},
		{"pull continue", []string{"pull", "--continue"}, CommandPull},
		{"pull abort", []string{"pull", "--abort"}, CommandPull},
		{"push", []string{"push", "origin", "main"}, CommandPush},
		{"version", []string{"version", "--format", "json"}, CommandVersion},
		{"version alias", []string{"-V"}, CommandVersion},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			invocation, failure := Parse(DefaultModel(), test.args)
			if failure != nil {
				t.Fatalf("Parse() failure: %v", failure.Error)
			}
			if invocation.Command.Name != test.want {
				t.Fatalf("command = %q, want %q", invocation.Command.Name, test.want)
			}
		})
	}
}

func TestParseGlobalOptionsBeforeAndAfterCommand(t *testing.T) {
	t.Parallel()
	invocation, failure := Parse(DefaultModel(), []string{
		"--format", "json", "schema", "--store", "/memory", "list", "--at", "topics", "--quiet",
	})
	if failure != nil {
		t.Fatalf("Parse() failure: %v", failure.Error)
	}
	if invocation.Command.Name != CommandSchemaList {
		t.Fatalf("command = %q", invocation.Command.Name)
	}
	if invocation.Globals.Format != FormatJSON || invocation.Globals.Store != "/memory" || !invocation.Globals.Quiet {
		t.Fatalf("globals = %#v", invocation.Globals)
	}
	if at, ok := invocation.Options.One("at"); !ok || at != "topics" {
		t.Fatalf("--at = %q, %v", at, ok)
	}
}

func TestEncryptedRequiredOptions(t *testing.T) {
	model := DefaultModel()
	for _, golden := range protocolCommandGoldens {
		if golden.path[0] != "encrypted" {
			continue
		}
		t.Run(string(golden.name), func(t *testing.T) {
			inv, failed := Parse(model, golden.valid)
			if failed != nil || inv.Group != "encrypted" || string(inv.Command.Name) != strings.Join(golden.path, ".") || len(inv.Arguments) != 0 {
				t.Fatalf("Parse(%q) = %#v, %#v", golden.valid, inv, failed)
			}
			reject := func(args []string) {
				t.Helper()
				_, failure := Parse(model, args)
				if failure == nil || failure.Error.Kind != ErrorUsage || failure.Command == nil || *failure.Command != golden.name {
					t.Errorf("expected a usage error for %q, got %#v", args, failure)
				}
			}
			// Each golden uses only the mandatory option/value pairs.
			args := golden.valid
			for i := 2; i < len(args); i += 2 {
				key := strings.TrimPrefix(args[i], "--")
				if key != "store" {
					if got, ok := inv.Options.One(key); !ok || got != args[i+1] {
						t.Errorf("Options.One(%q) = %q, %t", key, got, ok)
					}
				}
				missing := slices.Concat(args[:i], args[i+2:])
				reject(missing)
				reject(slices.Concat(args, args[i:i+2]))
				reject(append(missing, args[i], ""))
			}
			for _, extra := range [][]string{{"positional"}, {"--", "--extra"}, {"--key", "secret"}, {"--home", "again"}, {"--role", "owner"}} {
				reject(slices.Concat(args, extra))
			}
		})
	}
}

func TestEncryptedPushForms(t *testing.T) {
	model := DefaultModel()
	createOptions := [][]string{{"-s", "source"}, {"--remote", "example"}, {"--ref", "refs/heads/main"}, {"--new-empty"}}
	all := (1 << len(createOptions)) - 1
	for mask := 0; mask <= all; mask++ {
		args := []string{"encrypted", "push", "--home", "dir"}
		for i, option := range createOptions {
			if mask&(1<<i) != 0 {
				args = append(args, option...)
			}
		}
		inv, failed := Parse(model, args)
		if mask != 0 && mask != all {
			if failed == nil || failed.Error.Kind != ErrorUsage {
				t.Errorf("expected a usage error for %q, got %#v", args, failed)
			}
			continue
		}
		if failed != nil || inv.Globals.StoreSet != (mask == all) || inv.Options.Has("new-empty") != (mask == all) {
			t.Fatalf("Parse(%q) = %#v, %#v", args, inv, failed)
		}
	}
}

func TestEncryptedOptionalArguments(t *testing.T) {
	model := DefaultModel()
	parse := func(action string, args ...string) OptionValues {
		t.Helper()
		inv, failed := Parse(model, append([]string{"encrypted", action}, args...))
		if failed != nil {
			t.Fatalf("Parse(%q): %v", args, failed.Error)
		}
		return inv.Options
	}
	for _, size := range []int{40, 64} {
		pin, revision := strings.Repeat("a", size), strings.Repeat("b", size)
		base := []string{"--home", "dir", "--remote", "example", "--ref", "refs/heads/main", "--pin", pin, "--to", "target"}
		options := parse("clone", append(base, "--name", "Test User", "--email", "user@example.test")...)
		if !options.Has("name") || !options.Has("email") {
			t.Fatalf("clone options = %#v", options)
		}
		for _, path := range []string{".", "one/two"} {
			keys := parse("keys", "--path", path, "-s", "source")
			if got, _ := keys.One("path"); got != path || len(keys) != 1 {
				t.Fatalf("keys options = %#v", keys)
			}
			options = parse("export", append(base, "--path", path, "--revision", revision)...)
			if got, _ := options.One("revision"); got != revision || !options.Has("path") {
				t.Fatalf("export options = %#v", options)
			}
		}
	}
}

func TestEncryptedRejectsInvalidOptions(t *testing.T) {
	model := DefaultModel()
	pin := strings.Repeat("a", 64)
	base := []string{"--home", "dir", "--remote", "example", "--ref", "refs/heads/main", "--to", "target", "--pin"}
	reject := func(action string, args ...string) {
		t.Helper()
		_, failed := Parse(model, append([]string{"encrypted", action}, args...))
		if failed == nil || failed.Error.Kind != ErrorUsage {
			t.Errorf("expected a usage error for encrypted %s %q, got %#v", action, args, failed)
		}
	}
	reject("prepare", "--home", "dir")
	reject("status", "--home", "--help")
	reject("keys", "-s", "source", "--home", "dir")
	reject("keys", "-s", "source", "--store", "other")
	reject("push", "--home", "dir", "-s", "", "--remote", "example", "--ref", "ref", "--new-empty")
	reject("push", "--home", "dir", "-s", "source", "--remote", "example", "--ref", "ref", "--new-empty", "--new-empty")
	reject("clone", append(base, pin, "--name", "Test")...)
	reject("clone", append(base, pin, "--email", "user@example.test")...)
	reject("clone", append(base, pin, "--path", ".")...)
	reject("export", append(base, pin, "--name", "Test", "--email", "user@example.test")...)
	for _, bad := range []string{"HEAD", pin[:39], pin[:41], pin[:63], pin + "0", strings.ToUpper(pin), pin[:63] + "g"} {
		reject("clone", append(base, bad)...)
		reject("export", append(base, bad)...)
		reject("export", append(base, pin, "--revision", bad)...)
	}
	for _, path := range []string{"", "/absolute", "..", "sub/../other", "a\\b"} {
		reject("keys", "-s", "source", "--path", path)
		reject("export", append(base, pin, "--path", path)...)
	}
}

func TestParseRejectsInvalidGrammar(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"missing command", nil, "command is required"},
		{"guard abbreviated", []string{"sync", "--expect-remote", "abcd"}, "requires the base"},
		{"guard cannot replay", []string{"sync", "--expect-remote", "abcd", "--keep-replay"}, "cannot be combined"},
		{"guard cannot retry", []string{"sync", "--expect-remote", "abcd", "--max-attempts", "2"}, "cannot be combined"},
		{"unknown command", []string{"wat"}, "unknown command"},
		{"missing subcommand", []string{"schema"}, "requires a subcommand"},
		{"unknown option", []string{"status", "--wat"}, "unknown option"},
		{"duplicate global", []string{"--quiet", "status", "--quiet"}, "cannot be repeated"},
		{"bad format", []string{"--format", "yaml", "status"}, "invalid FORMAT"},
		{"store forbidden", []string{"--store", "/memory", "version"}, "--store is not accepted"},
		{"check store path", []string{"--store", "/memory", "check", "snapshot"}, "explicit-path"},
		{"doctor store path", []string{"doctor", "target", "--store", "/memory"}, "cannot be combined"},
		{"diff staged revision", []string{"diff", "HEAD", "--staged"}, "cannot be combined"},
		{"diff since revision", []string{"diff", "HEAD", "--since", "HEAD"}, "cannot be combined"},
		{"diff presentation", []string{"diff", "--stat", "--name-only"}, "mutually exclusive"},
		{"bad count", []string{"log", "-n", "0"}, "COUNT must"},
		{"add empty", []string{"add"}, "requires one or more"},
		{"add all paths", []string{"add", "--all", "note.md"}, "cannot be combined"},
		{"check mixed", []string{"check", "--accepted", "--staged"}, "mutually exclusive"},
		{"check history mixed", []string{"check", "--accepted", "--history"}, "mutually exclusive"},
		{"check half pair", []string{"check", "--base", "base"}, "provided together"},
		{"new description", []string{"new", "note@v1", "new.md"}, "requires --description"},
		{"new body title", []string{"new", "note@v1", "new.md", "--description", "A note.", "--body", "body.md", "--title", "Title"}, "mutually exclusive"},
		{"commit message", []string{"commit"}, "requires -m"},
		{"commit newline", []string{"commit", "-m", "bad\n"}, "MESSAGE must"},
		{"hooks state", []string{"hooks", "list", "--state", "candidate"}, "invalid STATE"},
		{"pull controls", []string{"pull", "--continue", "--abort"}, "mutually exclusive"},
		{"pull control args", []string{"pull", "origin", "--continue"}, "cannot be combined"},
		{"version and command", []string{"--version", "version"}, "cannot be combined"},
		{"json help", []string{"status", "--format", "json", "--help"}, "JSON help"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			_, failure := Parse(DefaultModel(), test.args)
			if failure == nil {
				t.Fatal("Parse() unexpectedly succeeded")
			}
			if !strings.Contains(failure.Error.Message, test.want) {
				t.Fatalf("error = %q, want substring %q", failure.Error.Message, test.want)
			}
		})
	}
}

func TestParseUsageFailuresCarryOnlyRelevantHelpContext(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		args      []string
		wantRoot  bool
		wantOnly  bool
		wantGroup string
		want      CommandName
	}{
		{name: "empty invocation", wantRoot: true, wantOnly: true},
		{name: "missing group subcommand", args: []string{"schema"}, wantGroup: "schema"},
		{name: "missing command arguments", args: []string{"clone"}, want: CommandClone},
		{name: "unknown command", args: []string{"wat"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			_, failed := Parse(DefaultModel(), test.args)
			if failed == nil {
				t.Fatal("Parse() unexpectedly succeeded")
			}
			if test.wantRoot {
				if failed.Help == nil || failed.Help.Command != nil || failed.Help.Group != "" || failed.HelpOnly != test.wantOnly {
					t.Fatalf("failure = %#v, want root help context", failed)
				}
				return
			}
			if test.wantGroup != "" {
				if failed.Help == nil || failed.Help.Group != test.wantGroup || failed.Help.Command != nil || failed.HelpOnly {
					t.Fatalf("failure = %#v, want group help %q", failed, test.wantGroup)
				}
				return
			}
			if test.want != "" {
				if failed.Help == nil || failed.Help.Command == nil || failed.Help.Command.Name != test.want || failed.HelpOnly {
					t.Fatalf("failure = %#v, want command help %q", failed, test.want)
				}
				return
			}
			if failed.Help != nil || failed.HelpOnly {
				t.Fatalf("failure = %#v, unknown command must not dump root help", failed)
			}
		})
	}
}

func TestParseDelimiterMakesFollowingOptionsPositional(t *testing.T) {
	t.Parallel()
	invocation, failure := Parse(DefaultModel(), []string{"add", "--", "--all"})
	if failure != nil {
		t.Fatalf("Parse() failure: %v", failure.Error)
	}
	if invocation.Options.Has("all") || len(invocation.Arguments) != 1 || invocation.Arguments[0] != "--all" {
		t.Fatalf("invocation = %#v", invocation)
	}
}

func TestModelHasUniqueCanonicalCommandsAndAliases(t *testing.T) {
	t.Parallel()
	model := DefaultModel()
	commands := make(map[CommandName]bool)
	paths := make(map[string]bool)
	for _, command := range model.Commands {
		if commands[command.Name] {
			t.Fatalf("duplicate command name %q", command.Name)
		}
		commands[command.Name] = true
		path := strings.Join(command.Path, " ")
		if paths[path] {
			t.Fatalf("duplicate command path %q", path)
		}
		paths[path] = true
		aliases := make(map[string]bool)
		for _, option := range command.Options {
			for _, alias := range option.Aliases {
				if aliases[alias] {
					t.Fatalf("duplicate option alias %q in %s", alias, command.Name)
				}
				aliases[alias] = true
			}
		}
	}
	if len(commands) != 54 {
		t.Fatalf("command count = %d, want 54", len(commands))
	}
}

func TestHelpMetadataCoversEveryTopLevelAndCanonicalCommand(t *testing.T) {
	t.Parallel()
	model := DefaultModel()
	topLevels := make(map[string]bool)
	groups := make(map[string]bool)
	for _, command := range model.Commands {
		if command.Summary == "" {
			t.Fatalf("command %q has no help summary", command.Name)
		}
		topLevels[command.Path[0]] = true
		if len(command.Path) > 1 {
			groups[command.Path[0]] = true
		}
	}

	declaredGroups := make(map[string]bool)
	for _, group := range model.CommandGroups {
		if group.Name == "" || group.Summary == "" || declaredGroups[group.Name] || !groups[group.Name] {
			t.Fatalf("invalid command group metadata: %#v", group)
		}
		declaredGroups[group.Name] = true
	}
	for group := range groups {
		if !declaredGroups[group] {
			t.Fatalf("command group %q has no help metadata", group)
		}
	}

	covered := make(map[string]bool)
	for _, category := range model.HelpCategories {
		if category.Title == "" || len(category.Commands) == 0 {
			t.Fatalf("invalid help category: %#v", category)
		}
		for _, name := range category.Commands {
			if !topLevels[name] || covered[name] || topLevelSummary(model, name) == "" {
				t.Fatalf("invalid categorized command %q in %#v", name, category)
			}
			covered[name] = true
		}
	}
	for name := range topLevels {
		if !covered[name] {
			t.Fatalf("top-level command %q is absent from categorized help", name)
		}
	}
}

func TestEncryptedQueueSelection(t *testing.T) {
	model := DefaultModel()
	for _, tc := range []struct {
		action string
		extra  []string
		ok     bool
	}{
		{"status", []string{"--queue"}, true},
		{"backup", []string{"--out", "path", "--pending"}, true},
		{"backup", []string{"--out", "path", "--checkpoint"}, true},
		{"backup", []string{"--out", "path", "--checkpoint", "--pending"}, false},
		{"restore", []string{"--in", "path", "--checkpoint", "--expect-backup", strings.Repeat("a", 64)}, true},
		{"restore", []string{"--in", "path", "--checkpoint"}, false},
		{"restore", []string{"--in", "path", "--checkpoint", "--expect-backup", strings.Repeat("g", 64)}, false},
		{"restore", []string{"--in", "path", "--checkpoint", "--expect-backup", strings.Repeat("a", 64), "--to", "review"}, false},
		{"restore", []string{"--in", "path", "--checkpoint", "--pending", "--expect-backup", strings.Repeat("a", 64), "--to", "review"}, false},
		{"restore", []string{"--in", "path", "--expect-backup", strings.Repeat("a", 64)}, false},
		{"restore", []string{"--in", "path", "--pending", "--to", "review", "--expect-backup", strings.Repeat("a", 64)}, true},
		{"restore", []string{"--in", "path", "--to", "review", "--expect-backup", strings.Repeat("a", 64)}, false},
		{"restore", []string{"--in", "path", "--pending", "--to", "review"}, false},
		{"restore", []string{"--in", "path", "--pending", "--expect-backup", strings.Repeat("a", 64)}, false},
		{"restore", []string{"--in", "path", "--pending", "--to", "review", "--expect-backup", strings.Repeat("A", 64)}, false},
		{"restore", []string{"--in", "path", "--pending", "--to", "review", "--expect-backup", strings.Repeat("a", 40)}, false},
		{"backup", []string{"--out", "path", "--pending", "--to", "review"}, false},
		{"sync", []string{"--pending"}, false},
		{"sync", []string{"--drain"}, true},
		{"sync", []string{"--watch", "1s"}, true},
		{"sync", []string{"--watch", "5m"}, true},
		{"sync", []string{"--watch=5m"}, false},
		{"sync", []string{"--watch", "0s"}, false},
		{"sync", []string{"--watch", "501ms"}, false},
		{"sync", []string{"--watch", "1h"}, false},
		{"sync", []string{"--watch", "5m", "--drain"}, false},
		{"sync", []string{"--watch", "5m", "--watch", "1m"}, false},
		{"sync", []string{"--drain", "--drain"}, false},
		{"push", []string{"--drain"}, false},
		{"pull", []string{"--watch", "5s"}, false},
		{"status", []string{"--drain"}, false},
		{"sync", []string{"--queue"}, false},
		{"recover", []string{"--watch", "1m"}, false},
	} {
		args := append([]string{"encrypted", tc.action, "--home", "private"}, tc.extra...)
		_, failure := Parse(model, args)
		if (failure == nil) != tc.ok || failure != nil && failure.Error.Kind != ErrorUsage {
			t.Errorf("%q: expected valid=%v, got %v", args, tc.ok, failure)
		}
	}
}
