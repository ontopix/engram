package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/doctor"
	"github.com/ontopix/engram/internal/userconfig"
)

// Environment variables that override a config.yaml preference. They are
// read here only to show the effective value and its source.
var preferenceEnvironment = map[string]string{
	"tmp-dir":                 "ENGRAM_TMPDIR",
	"encryption.private-key":  "ENGRAM_PRIVATE_KEY",
	"encryption.password-env": "ENGRAM_PRIVATE_KEY_PASSWORD_ENV",
}

// RegisterUserConfig installs the user-level configuration commands against
// the default trust.json.
func RegisterUserConfig(app *cli.App) {
	trustPath, err := userconfig.TrustPath()
	if err != nil {
		registerUserConfigFailure(app, err)
		return
	}
	RegisterUserConfigAt(app, trustPath)
}

// RegisterUserConfigAt is the deterministic embedding and test variant.
func RegisterUserConfigAt(app *cli.App, trustPath string) {
	trust, err := userconfig.OpenTrust(trustPath)
	if err != nil {
		registerUserConfigFailure(app, err)
		return
	}
	if app == nil {
		return
	}
	if app.Handlers == nil {
		app.Handlers = make(map[cli.CommandName]cli.Handler)
	}
	adapter := &userConfigAdapter{trust: trust}
	app.Handlers[cli.CommandConfigPrune] = cli.HandlerFunc(adapter.runPrune)
	app.Handlers[cli.CommandConfigRevoke] = cli.HandlerFunc(adapter.runRevoke)
	app.Handlers[cli.CommandConfigMigrate] = cli.HandlerFunc(adapter.runMigrate)
	app.Handlers[cli.CommandConfigEncryptionSet] = cli.HandlerFunc(adapter.runEncryptionSet)
	app.Handlers[cli.CommandConfigEncryptionShow] = cli.HandlerFunc(adapter.runEncryptionShow)
	app.Handlers[cli.CommandConfigEncryptionUnset] = cli.HandlerFunc(adapter.runEncryptionUnset)
	project := app.Handlers[cli.CommandConfigShow]
	app.Handlers[cli.CommandConfigShow] = cli.HandlerFunc(func(ctx context.Context, invocation *cli.Invocation) cli.Result {
		if invocation != nil && invocation.Options.Has("user") {
			return adapter.runShowUser(ctx, invocation)
		}
		if project == nil {
			return commandError(cli.ErrorCapability, "project configuration is unavailable")
		}
		return project.Run(ctx, invocation)
	})
}

func registerUserConfigFailure(app *cli.App, err error) {
	if app == nil {
		return
	}
	if app.Handlers == nil {
		app.Handlers = make(map[cli.CommandName]cli.Handler)
	}
	failed := cli.HandlerFunc(func(context.Context, *cli.Invocation) cli.Result {
		return commandError(cli.ErrorCapability, fmt.Sprintf("configure user configuration: %v", err))
	})
	for _, name := range []cli.CommandName{cli.CommandConfigPrune, cli.CommandConfigRevoke, cli.CommandConfigMigrate,
		cli.CommandConfigEncryptionSet, cli.CommandConfigEncryptionShow, cli.CommandConfigEncryptionUnset} {
		app.Handlers[name] = failed
	}
}

type userConfigAdapter struct {
	trust *userconfig.Trust
}

// trustFailure maps a trust.json or config.yaml failure.
func trustFailure(err error, action string) cli.Result {
	kind := cli.ErrorIO
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		kind = cli.ErrorCancelled
	case errors.Is(err, userconfig.ErrPreferences):
		kind = cli.ErrorUsage
	case errors.Is(err, userconfig.ErrTrustConcurrent):
		kind = cli.ErrorConcurrency
	case errors.Is(err, userconfig.ErrTrustMalformed), errors.Is(err, userconfig.ErrTrustUnsafe),
		errors.Is(err, userconfig.ErrTrustInsideStore):
		kind = cli.ErrorIntegration
	case errors.Is(err, userconfig.ErrNotCheckout), errors.Is(err, userconfig.ErrPhysicalIdentity):
		kind = cli.ErrorRepository
	}
	result := commandError(kind, fmt.Sprintf("%s: %v", action, err))
	if effect, present := userconfig.EffectOf(err); present {
		mutation := cli.NewMutationResult()
		mutation.Durable = effect.Durable
		mutation.RecoveryRequired = effect.RecoveryRequired
		result.Value = mutation
	}
	return result
}

// cloneRoot selects the current clone's worktree root.
func cloneRoot(ctx context.Context, invocation *cli.Invocation) (string, *cli.Result) {
	store, failed := openManaged(ctx, invocation)
	if failed != nil {
		return "", failed
	}
	return store.Repository().Root, nil
}

// trustEntryView is the protocol shape of one trust.json entry. It never
// includes a remote URL, which may carry credentials.
type trustEntryView struct {
	Store      string          `json:"store"`
	Checkout   string          `json:"checkout"`
	AddedAt    string          `json:"added_at"`
	HookSets   []string        `json:"hook_sets"`
	Sync       []trustSyncView `json:"sync"`
	Encryption *encryptionView `json:"encryption"`
	Reason     *string         `json:"reason,omitempty"`
}

type trustSyncView struct {
	Branch    string `json:"branch"`
	Remote    string `json:"remote"`
	RemoteRef string `json:"remote_ref"`
}

type encryptionView struct {
	PrivateKey  string  `json:"private_key"`
	PasswordEnv *string `json:"password_env"`
	SetAt       *string `json:"set_at"`
	Source      string  `json:"source"`
}

func entryView(entry userconfig.CloneEntry) trustEntryView {
	view := trustEntryView{Store: entry.Store.Path, Checkout: entry.Checkout, AddedAt: entry.AddedAt,
		HookSets: []string{}, Sync: []trustSyncView{}}
	for _, set := range entry.Hooks {
		view.HookSets = append(view.HookSets, set.SHA256)
	}
	for _, grant := range entry.Sync {
		view.Sync = append(view.Sync, trustSyncView{Branch: grant.Branch, Remote: grant.Remote, RemoteRef: grant.RemoteRef})
	}
	if entry.Encryption != nil {
		view.Encryption = clonedEncryptionView(*entry.Encryption)
	}
	return view
}

func clonedEncryptionView(setting userconfig.EncryptionDefault) *encryptionView {
	view := &encryptionView{PrivateKey: setting.PrivateKey, Source: userconfig.SourceClone}
	if setting.PasswordEnv != "" {
		passwordEnv := setting.PasswordEnv
		view.PasswordEnv = &passwordEnv
	}
	setAt := setting.SetAt
	view.SetAt = &setAt
	return view
}

type pruneResult struct {
	DryRun  bool             `json:"dry_run"`
	Changed bool             `json:"changed"`
	Removed []trustEntryView `json:"removed"`
	Kept    int              `json:"kept"`
}

func (a *userConfigAdapter) runPrune(ctx context.Context, invocation *cli.Invocation) cli.Result {
	if result := cancellation(ctx); result != nil {
		return *result
	}
	dryRun := invocation.Options.Has("dry-run")
	pruned, err := a.trust.Prune(ctx, dryRun)
	if err != nil {
		return trustFailure(err, "prune trust.json")
	}
	result := pruneResult{DryRun: dryRun, Changed: !dryRun && len(pruned.Removed) > 0, Removed: []trustEntryView{}, Kept: pruned.Kept}
	for _, status := range pruned.Removed {
		view := entryView(status.Entry)
		reason := status.Reason
		view.Reason = &reason
		result.Removed = append(result.Removed, view)
	}
	return cli.Result{Outcome: cli.OutcomeOK, Value: result, Text: cli.TextRendererFunc(func(output io.Writer) error {
		verb := "removed"
		if dryRun {
			verb = "would remove"
		}
		if len(result.Removed) == 0 {
			_, err := fmt.Fprintf(output, "no stale entries; %d kept\n", result.Kept)
			return err
		}
		for _, status := range pruned.Removed {
			if _, err := fmt.Fprintf(output, "%s %s: %s (%s)\n", verb, status.Entry.Store.Path, status.Reason, status.Entry.Describe()); err != nil {
				return err
			}
		}
		_, err := fmt.Fprintf(output, "%d kept\n", result.Kept)
		return err
	})}
}

type revokeCloneResult struct {
	Changed bool            `json:"changed"`
	Removed *trustEntryView `json:"removed"`
}

func (a *userConfigAdapter) runRevoke(ctx context.Context, invocation *cli.Invocation) cli.Result {
	root, failed := cloneRoot(ctx, invocation)
	if failed != nil {
		return *failed
	}
	removed, err := a.trust.RevokeClone(ctx, root)
	if err != nil {
		return trustFailure(err, "revoke clone authorizations")
	}
	result := revokeCloneResult{Changed: removed != nil}
	if removed != nil {
		view := entryView(*removed)
		result.Removed = &view
	}
	return cli.Result{Outcome: cli.OutcomeOK, Value: result}
}

func (a *userConfigAdapter) runMigrate(ctx context.Context, invocation *cli.Invocation) cli.Result {
	if result := cancellation(ctx); result != nil {
		return *result
	}
	dryRun := invocation.Options.Has("dry-run")
	migration, err := a.trust.Migrate(ctx, dryRun)
	if err != nil {
		return trustFailure(err, "migrate trust registries")
	}
	return cli.Result{Outcome: cli.OutcomeOK, Value: migration, Text: cli.TextRendererFunc(func(output io.Writer) error {
		lines := []string{}
		switch {
		case !migration.Needed && len(migration.Ignored) == 0:
			lines = append(lines, "nothing to migrate")
		case !migration.Needed:
			for _, name := range migration.Ignored {
				lines = append(lines, "ignored "+name+" (trust.json already exists; the file is never read)")
			}
		default:
			verb := "kept"
			if dryRun {
				verb = "would keep"
			}
			for _, item := range migration.Kept {
				lines = append(lines, fmt.Sprintf("%s %s %s for %s", verb, item.Kind, item.Detail, item.Store))
			}
			for _, item := range migration.Dropped {
				lines = append(lines, fmt.Sprintf("dropped %s %s for %s: %s", item.Kind, item.Detail, item.Store, item.Reason))
			}
			for _, name := range migration.Renamed {
				lines = append(lines, "renamed to "+name)
			}
		}
		_, err := io.WriteString(output, strings.Join(lines, "\n")+"\n")
		return err
	})}
}

type encryptionCommandResult struct {
	Changed    bool            `json:"changed"`
	Encryption *encryptionView `json:"encryption"`
}

func (a *userConfigAdapter) runEncryptionSet(ctx context.Context, invocation *cli.Invocation) cli.Result {
	root, failed := cloneRoot(ctx, invocation)
	if failed != nil {
		return *failed
	}
	privateKey, _ := invocation.Options.One("private-key")
	passwordEnv, _ := invocation.Options.One("password-env")
	if privateKey == "" {
		return commandError(cli.ErrorUsage, "--private-key must not be empty")
	}
	if passwordEnv != "" {
		if err := userconfig.ValidatePasswordEnv(passwordEnv); err != nil {
			return commandError(cli.ErrorUsage, err.Error())
		}
	}
	changed, err := a.trust.SetEncryption(ctx, root, privateKey, passwordEnv)
	if err != nil {
		return trustFailure(err, "set default private key")
	}
	setting, err := a.trust.Encryption(root)
	if err != nil {
		return trustFailure(err, "read default private key")
	}
	result := encryptionCommandResult{Changed: changed}
	if setting != nil {
		result.Encryption = clonedEncryptionView(*setting)
	}
	return cli.Result{Outcome: cli.OutcomeOK, Value: result}
}

func (a *userConfigAdapter) runEncryptionUnset(ctx context.Context, invocation *cli.Invocation) cli.Result {
	root, failed := cloneRoot(ctx, invocation)
	if failed != nil {
		return *failed
	}
	changed, err := a.trust.UnsetEncryption(ctx, root)
	if err != nil {
		return trustFailure(err, "unset default private key")
	}
	return cli.Result{Outcome: cli.OutcomeOK, Value: encryptionCommandResult{Changed: changed}}
}

type encryptionShowResult struct {
	// Encryption is the default key below flags and environment: the
	// clone's own (source "clone"), else config.yaml (source "user"), else
	// null.
	Encryption *encryptionView `json:"encryption"`
}

func (a *userConfigAdapter) runEncryptionShow(ctx context.Context, invocation *cli.Invocation) cli.Result {
	root, failed := cloneRoot(ctx, invocation)
	if failed != nil {
		return *failed
	}
	preferences, err := userconfig.LoadPreferences()
	if err != nil {
		return trustFailure(err, "read config.yaml")
	}
	setting, err := a.trust.Encryption(root)
	if err != nil {
		return trustFailure(err, "read default private key")
	}
	result := encryptionShowResult{}
	if setting != nil {
		result.Encryption = clonedEncryptionView(*setting)
		if result.Encryption.PasswordEnv == nil && preferences.EncryptionPasswordEnv.Set() {
			passwordEnv := preferences.EncryptionPasswordEnv.Value
			result.Encryption.PasswordEnv = &passwordEnv
		}
	} else if preferences.EncryptionPrivateKey.Set() {
		result.Encryption = &encryptionView{PrivateKey: preferences.EncryptionPrivateKey.Value, Source: userconfig.SourceUser}
		if preferences.EncryptionPasswordEnv.Set() {
			passwordEnv := preferences.EncryptionPasswordEnv.Value
			result.Encryption.PasswordEnv = &passwordEnv
		}
	}
	return cli.Result{Outcome: cli.OutcomeOK, Value: result, Text: cli.TextRendererFunc(func(output io.Writer) error {
		if result.Encryption == nil {
			_, err := io.WriteString(output, "no default private key\n")
			return err
		}
		line := fmt.Sprintf("private key %s (from %s)", result.Encryption.PrivateKey, result.Encryption.Source)
		if result.Encryption.PasswordEnv != nil {
			line += ", password from $" + *result.Encryption.PasswordEnv
		}
		_, err := io.WriteString(output, line+"\n")
		return err
	})}
}

type userConfigShowResult struct {
	ConfigDir   string               `json:"config_dir"`
	DataDir     string               `json:"data_dir"`
	StateDir    string               `json:"state_dir"`
	Preferences userPreferencesView  `json:"preferences"`
	Trust       userTrustSummaryView `json:"trust"`
}

type userPreferencesView struct {
	Path     string               `json:"path"`
	Present  bool                 `json:"present"`
	Settings []userconfig.Setting `json:"settings"`
}

type userTrustSummaryView struct {
	Path    string `json:"path"`
	Present bool   `json:"present"`
	Clones  int    `json:"clones"`
	Stale   int    `json:"stale"`
}

func (a *userConfigAdapter) runShowUser(ctx context.Context, invocation *cli.Invocation) cli.Result {
	if result := cancellation(ctx); result != nil {
		return *result
	}
	configDir, err := userconfig.ConfigDir()
	if err != nil {
		return commandError(cli.ErrorUsage, fmt.Sprintf("resolve configuration directory: %v", err))
	}
	dataDir, err := userconfig.DataDir()
	if err != nil {
		return commandError(cli.ErrorUsage, fmt.Sprintf("resolve data directory: %v", err))
	}
	stateDir, err := userconfig.StateDir()
	if err != nil {
		return commandError(cli.ErrorUsage, fmt.Sprintf("resolve state directory: %v", err))
	}
	preferences, err := userconfig.LoadPreferences()
	if err != nil {
		return trustFailure(err, "read config.yaml")
	}
	settings := []userconfig.Setting{}
	for _, setting := range []userconfig.Setting{preferences.Harness, preferences.TmpDir, preferences.EncryptionPrivateKey, preferences.EncryptionPasswordEnv} {
		if variable, ok := preferenceEnvironment[setting.Key]; ok {
			if value := os.Getenv(variable); value != "" {
				setting = userconfig.Setting{Key: setting.Key, Value: value, Source: userconfig.SourceEnvironment, Variable: variable}
			}
		}
		settings = append(settings, setting)
	}
	statuses, err := a.trust.Inspect()
	if err != nil {
		return trustFailure(err, "read trust.json")
	}
	_, statErr := os.Lstat(a.trust.Path())
	summary := userTrustSummaryView{Path: a.trust.Path(), Present: statErr == nil, Clones: len(statuses)}
	for _, status := range statuses {
		if status.Stale {
			summary.Stale++
		}
	}
	result := userConfigShowResult{ConfigDir: configDir, DataDir: dataDir, StateDir: stateDir,
		Preferences: userPreferencesView{Path: preferences.Path, Present: preferences.Present, Settings: settings}, Trust: summary}
	return cli.Result{Outcome: cli.OutcomeOK, Value: result, Text: cli.TextRendererFunc(func(output io.Writer) error {
		var builder strings.Builder
		fmt.Fprintf(&builder, "config dir: %s\ndata dir:   %s\nstate dir:  %s\n", configDir, dataDir, stateDir)
		present := "absent, built-in defaults"
		if preferences.Present {
			present = "present"
		}
		fmt.Fprintf(&builder, "preferences: %s (%s)\n", preferences.Path, present)
		for _, setting := range settings {
			value, source := setting.Value, setting.Source
			if value == "" {
				value = "(unset)"
			}
			if setting.Variable != "" {
				source += " " + setting.Variable
			}
			fmt.Fprintf(&builder, "  %-24s %s  [%s]\n", setting.Key, value, source)
		}
		fmt.Fprintf(&builder, "trust: %s (%d clone(s), %d stale)\n", summary.Path, summary.Clones, summary.Stale)
		_, err := io.WriteString(output, builder.String())
		return err
	})}
}

// establishCheckout gives a new clone its checkout identifier, so every
// later authorization binds to it. Failure is not an error of init or
// clone: the first grant creates the identifier anyway.
func establishCheckout(root string) {
	if root == "" {
		return
	}
	_, _ = userconfig.EnsureCheckoutID(root)
}

// wrapDoctorForUserConfig appends the user-level trust.json checks to every
// doctor result: stale entries and migration leftovers. They are heuristic
// rows, so they never make a healthy store fail doctor.
func wrapDoctorForUserConfig(app *cli.App, trustPath string) {
	if app == nil || app.Handlers == nil {
		return
	}
	inner := app.Handlers[cli.CommandDoctor]
	if inner == nil {
		return
	}
	app.Handlers[cli.CommandDoctor] = cli.HandlerFunc(func(ctx context.Context, invocation *cli.Invocation) cli.Result {
		result := inner.Run(ctx, invocation)
		report, ok := result.Value.(doctor.Result)
		if !ok {
			return result
		}
		report.Checks = append(report.Checks, userConfigChecks(trustPath)...)
		result.Value = report
		return result
	})
}

func userConfigChecks(trustPath string) []doctor.Check {
	row := func(name string, status doctor.Status, path, detail string) doctor.Check {
		check := doctor.Check{Name: name, Class: doctor.Heuristic, Status: status}
		if path != "" {
			check.Path = &path
		}
		if detail != "" {
			check.Detail = &detail
		}
		return check
	}
	checks := []doctor.Check{}
	trust, err := userconfig.OpenTrust(trustPath)
	if err != nil {
		return append(checks, row("config.trust", doctor.Error, trustPath, "trust.json is unavailable: "+err.Error()))
	}
	statuses, err := trust.Inspect()
	switch {
	case err != nil:
		checks = append(checks, row("config.trust", doctor.Error, trust.Path(),
			"every hook trust, synchronization grant and default key is refused until trust.json is repaired: "+err.Error()))
	default:
		stale := []string{}
		for _, status := range statuses {
			if status.Stale {
				stale = append(stale, fmt.Sprintf("%s (%s)", status.Entry.Store.Path, status.Reason))
			}
		}
		if len(stale) == 0 {
			checks = append(checks, row("config.trust", doctor.OK, trust.Path(), ""))
		} else {
			checks = append(checks, row("config.trust", doctor.Warning, trust.Path(),
				fmt.Sprintf("%d stale entr(ies) apply to no clone; run 'engram config prune': %s", len(stale), strings.Join(stale, "; "))))
		}
	}
	files, dropped, err := trust.Leftovers()
	switch {
	case err != nil:
		checks = append(checks, row("config.migration", doctor.Warning, "", "cannot inspect migration leftovers: "+err.Error()))
	case len(files) == 0:
		checks = append(checks, row("config.migration", doctor.OK, "", ""))
	default:
		detail := "rc.13 registries are no longer read; delete them once you have checked the migration: " + strings.Join(files, ", ")
		if len(dropped) > 0 {
			items := make([]string, 0, len(dropped))
			for _, item := range dropped {
				items = append(items, fmt.Sprintf("%s %s for %s (%s)", item.Kind, item.Detail, item.Store, item.Reason))
			}
			detail += "; the migration dropped: " + strings.Join(items, "; ")
		}
		checks = append(checks, row("config.migration", doctor.Warning, "", detail))
	}
	return checks
}
