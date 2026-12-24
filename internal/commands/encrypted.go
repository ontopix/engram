package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/doctor"
	"github.com/ontopix/engram/internal/encrypted/controller"
	"github.com/ontopix/engram/internal/encrypted/keyfile"
	"github.com/ontopix/engram/internal/encrypted/plainblock"
	"github.com/ontopix/engram/internal/gitraw"
	"github.com/ontopix/engram/internal/managedwrite"
	"github.com/ontopix/engram/internal/optemp"
	"github.com/ontopix/engram/internal/syncstate"
	"github.com/ontopix/engram/internal/userconfig"
)

// DefaultEncryptionKey resolves the configured private key of a clone, if
// any: the path of the key file, the name of its password variable and
// where the setting came from. Explicit options and ENGRAM_PRIVATE_KEY win.
var DefaultEncryptionKey = userconfig.DefaultEncryption

// EncryptedStateBase returns the user state directory under which each
// encrypted clone keeps its private local state.
var EncryptedStateBase = userconfig.StateDir

// encryptedResult is the protocol value of an operation that ran over the
// encrypted transport.
type encryptedResult struct {
	Transport  string            `json:"transport"`
	Encryption controller.Result `json:"encryption"`
}

const noKeyMessage = "this checkout uses encrypted transport: give --private-key FILE, set ENGRAM_PRIVATE_KEY, or run engram config encryption set"

func encryptedRequested(inv *cli.Invocation) bool {
	if inv.Options.Has("encrypted") || inv.Options.Has("private-key") {
		return true
	}
	for _, name := range cli.EncryptedOnly {
		if inv.Options.Has(name) {
			return true
		}
	}
	return false
}

func encryptedOnlyOption(inv *cli.Invocation) string {
	for _, name := range cli.EncryptedOnly {
		if inv.Options.Has(name) {
			return name
		}
	}
	if inv.Options.Has("encrypted") {
		return "encrypted"
	}
	return ""
}

// keySelection is where the private key of one invocation comes from.
type keySelection struct {
	path, passwordEnv, passwordFile string
	noInput                         bool
	configErr                       error
}

func selectKey(inv *cli.Invocation, root string) keySelection {
	arg := func(name string) string { s, _ := inv.Options.One(name); return s }
	k := keySelection{path: arg("private-key"), passwordEnv: arg("private-key-password-env"), passwordFile: arg("private-key-password-file"), noInput: inv.Options.Has("no-input")}
	if k.path == "" {
		k.path = os.Getenv("ENGRAM_PRIVATE_KEY")
	}
	var configured string
	if k.path == "" && root != "" {
		k.path, configured, _, k.configErr = DefaultEncryptionKey(root)
	}
	if k.passwordEnv == "" && k.passwordFile == "" {
		k.passwordEnv = os.Getenv("ENGRAM_PRIVATE_KEY_PASSWORD_ENV")
		if k.passwordEnv == "" {
			k.passwordEnv = configured
		}
	}
	return k
}

// load reads and opens the key file. A password variable is removed from
// the environment once read, so no child process inherits it.
func (k keySelection) load(stdin io.Reader) (*keyfile.Material, *cli.ProtocolError) {
	if k.configErr != nil {
		if errors.Is(k.configErr, userconfig.ErrPreferences) {
			return nil, &cli.ProtocolError{Kind: cli.ErrorUsage, Message: k.configErr.Error()}
		}
		return nil, &cli.ProtocolError{Kind: cli.ErrorTrust, Message: "cannot read the default private key of this clone from trust.json"}
	}
	if k.path == "" {
		return nil, &cli.ProtocolError{Kind: cli.ErrorTrust, Message: noKeyMessage}
	}
	data, err := keyfile.Read(k.path)
	if err != nil {
		switch {
		case errors.Is(err, keyfile.ErrInsideRepository), errors.Is(err, keyfile.ErrUnsafeFile):
			return nil, &cli.ProtocolError{Kind: cli.ErrorTrust, Message: err.Error()}
		}
		return nil, &cli.ProtocolError{Kind: cli.ErrorTrust, Message: "cannot read the private key file"}
	}
	defer clear(data)
	var password []byte
	if keyfile.Sealed(data) {
		src := keyfile.Source{Env: k.passwordEnv, File: k.passwordFile, Stdin: stdin, NoInput: k.noInput}
		password, err = src.Password("Password for "+filepath.Base(k.path)+": ", false)
		if k.passwordEnv != "" {
			os.Unsetenv(k.passwordEnv)
		}
		if err != nil {
			return nil, &cli.ProtocolError{Kind: cli.ErrorTrust, Message: keyfile.ErrNoPassword.Error()}
		}
		defer clear(password)
	}
	m, err := keyfile.Decode(data, password)
	if err != nil {
		if errors.Is(err, keyfile.ErrPassword) {
			return nil, &cli.ProtocolError{Kind: cli.ErrorTrust, Message: "wrong password for the private key file"}
		}
		return nil, &cli.ProtocolError{Kind: cli.ErrorTrust, Message: "the private key file is not a valid engram private key"}
	}
	return &m, nil
}

func controllerError(err error) cli.Result {
	var blocked *controller.Blocked
	if errors.As(err, &blocked) {
		return commandError(cli.ErrorConflict, blocked.Message)
	}
	for _, e := range []error{controller.ErrConflict, controller.ErrPending} {
		if errors.Is(err, e) {
			return commandError(cli.ErrorConflict, e.Error())
		}
	}
	if errors.Is(err, controller.ErrLimit) {
		return commandError(cli.ErrorCapability, controller.ErrLimit.Error())
	}
	if errors.Is(err, controller.ErrCapability) {
		return commandError(cli.ErrorCapability, controller.CapabilityMessage(err))
	}
	if errors.Is(err, controller.ErrAccess) {
		return commandError(cli.ErrorTrust, controller.ErrAccess.Error())
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return commandError(cli.ErrorCapability, "encrypted operation interrupted")
	}
	return commandError(cli.ErrorTrust, controller.ErrTrust.Error())
}

func encryptedLines(r controller.Result) []string {
	lines := []string{r.State}
	if r.Fingerprint != "" {
		lines = append(lines, "fingerprint "+r.Fingerprint)
	}
	if r.Pin != "" {
		lines = append(lines, "pin "+r.Pin)
	}
	if r.Keys != nil {
		lines = append(lines, (*r.Keys)...)
	}
	if q := r.Queue; q != nil {
		lines = append(lines, "queue "+q.State)
		if q.Commits != nil {
			lines = append(lines, fmt.Sprintf("commits %d", *q.Commits))
		}
		if q.Reason != "" {
			lines = append(lines, "reason "+q.Reason)
		}
		if q.Remedy != "" {
			lines = append(lines, "remedy "+q.Remedy)
		}
	}
	if r.Batches != nil {
		lines = append(lines, fmt.Sprintf("batches %d", *r.Batches))
	}
	if r.BackupSHA256 != "" {
		lines = append(lines, "backup_sha256 "+r.BackupSHA256)
	}
	if r.PendingCommits != 0 {
		lines = append(lines, fmt.Sprintf("pending_commits %d", r.PendingCommits))
	}
	if r.Recovery {
		lines = append(lines, "recovery required")
	}
	return lines
}

func encryptedOK(r controller.Result) cli.Result {
	return cli.Result{Outcome: cli.OutcomeOK, Value: encryptedResult{Transport: "encrypted", Encryption: r},
		Text: cli.TextRendererFunc(func(w io.Writer) error {
			_, err := fmt.Fprintln(w, strings.Join(encryptedLines(r), "\n"))
			return err
		})}
}

// stateFor returns the private state directory of the clone at root.
func stateFor(root string) (string, *cli.Result) {
	base, err := EncryptedStateBase()
	if err != nil {
		r := commandError(cli.ErrorCapability, "cannot locate the user state directory")
		return "", &r
	}
	dir, err := controller.StateDirectory(base, root)
	if err != nil {
		r := commandError(cli.ErrorCapability, "cannot create the private state directory of this clone")
		return "", &r
	}
	return dir, nil
}

// runController is controller.Run; tests replace it to observe the transport
// step without the external cryptographic providers.
var runController = controller.Run

// runWith runs one controller action with an opened key. Callers open the
// key before they create any local state, so a missing or locked key leaves
// nothing behind.
func runWith(ctx context.Context, inv *cli.Invocation, req controller.Request, m *keyfile.Material) cli.Result {
	ws, err := optemp.Open(ctx, optemp.Options{Root: inv.Globals.TmpDir, Debug: inv.Globals.Debug})
	if err != nil {
		if optemp.KindOf(err) == optemp.KindCancelled {
			return commandError(cli.ErrorCapability, "encrypted operation interrupted")
		}
		return commandError(cli.ErrorCapability, "cannot create the private temporary workspace ("+optemp.Stage+")")
	}
	ctx, stop := optemp.WithSignals(ctx, ws)
	ws.Trace().Stage(req.Action)
	req.Scratch = ws.Path()
	r, err := runController(ctx, req, m)
	ws.Close(err)
	stop()
	if err != nil {
		return controllerError(err)
	}
	return encryptedOK(r)
}

func usageResult(format string, args ...any) cli.Result {
	return commandError(cli.ErrorUsage, fmt.Sprintf(format, args...))
}

// encryptedRouter selects the transport of a command from its checkout.
// The checkout decides: a marked clone always uses the encrypted transport
// and never falls back to plaintext. Options only supply the identity or
// assert the expectation.
type encryptedRouter struct {
	app   *cli.App
	name  cli.CommandName
	plain cli.Handler
}

func registerEncrypted(app *cli.App, registry string) {
	for _, name := range []cli.CommandName{cli.CommandPull, cli.CommandPush, cli.CommandSync, cli.CommandClone, cli.CommandStatus, cli.CommandDoctor} {
		app.Handlers[name] = encryptedRouter{app: app, name: name, plain: app.Handlers[name]}
	}
	app.Handlers[cli.CommandExport] = cli.HandlerFunc(func(ctx context.Context, inv *cli.Invocation) cli.Result {
		return encryptedAcquire(ctx, app, inv, "encrypted.export", registry)
	})
	app.Handlers[cli.CommandBackup] = cli.HandlerFunc(func(ctx context.Context, inv *cli.Invocation) cli.Result {
		return encryptedBackup(ctx, app, inv)
	})
	app.Handlers[cli.CommandRestore] = cli.HandlerFunc(func(ctx context.Context, inv *cli.Invocation) cli.Result {
		return encryptedRestore(ctx, app, inv)
	})
	registerKeyCommands(app)
	routerRegistry = registry
}

// routerRegistry is the hook-trust registry the encrypted controller uses
// when it installs a checkout.
var routerRegistry string

// The wrapped handlers are installed after the operation lease, so the
// plaintext path keeps its own lease; the encrypted controller holds the
// lock of the clone's state directory instead.
func (r encryptedRouter) Run(ctx context.Context, inv *cli.Invocation) cli.Result {
	if inv == nil {
		return commandError(cli.ErrorInternal, "missing command invocation")
	}
	explicit := encryptedRequested(inv)
	if r.name == cli.CommandClone {
		if !explicit {
			return r.plain.Run(ctx, inv)
		}
		return encryptedAcquire(ctx, r.app, inv, "encrypted.clone", routerRegistry)
	}
	if r.name == cli.CommandDoctor && !inv.Options.Has("recover") {
		if explicit {
			return usageResult("doctor takes encryption options only with --recover")
		}
		return r.plain.Run(ctx, inv)
	}
	root, err := selectedStore(inv)
	if r.name == cli.CommandDoctor && len(inv.Arguments) != 0 {
		// The positional path selects the target, wherever doctor runs. It
		// may name an interrupted init or clone that is not a checkout yet.
		root, err = exactCheckout(ctx, inv.Arguments[0])
	}
	if err != nil {
		if explicit {
			return failure(err, cli.ErrorRepository, "select store")
		}
		return r.runPlain(ctx, inv)
	}
	marked, err := plainblock.IsMarked(ctx, root)
	if err != nil {
		marked = false
	}
	enrol := r.name == cli.CommandPush && inv.Options.Has("new-empty")
	if !marked && !enrol {
		if !explicit {
			return r.runPlain(ctx, inv)
		}
		return usageResult("this checkout is not bound to an encrypted destination; enrol it with engram push --encrypted --new-empty --remote URL --ref REF --private-key FILE")
	}
	if enrol && !inv.Options.Has("encrypted") {
		return usageResult("push --new-empty requires --encrypted")
	}
	if r.name == cli.CommandDoctor {
		return r.recover(ctx, inv, root, nil)
	}
	if len(inv.Arguments) != 0 {
		return usageResult("an encrypted clone takes its remote and ref from its destination record; REMOTE and BRANCH are not accepted")
	}
	for _, name := range []string{"if-stale", "max-attempts", "keep-replay", "expect-remote", "lock-timeout"} {
		if inv.Options.Has(name) {
			return usageResult("--%s is not available on the encrypted transport", name)
		}
	}
	key := selectKey(inv, root)
	if r.name == cli.CommandStatus {
		return r.status(ctx, inv, root, key)
	}
	if r.name != cli.CommandSync && (inv.Options.Has("drain") || inv.Options.Has("watch")) {
		return usageResult("--drain and --watch apply to sync")
	}
	arg := func(name string) string { s, _ := inv.Options.One(name); return s }
	req := controller.Request{Registry: routerRegistry}
	switch r.name {
	case cli.CommandPull:
		req.Action, req.Continue, req.Abort = "encrypted.pull", inv.Options.Has("continue"), inv.Options.Has("abort")
	case cli.CommandPush:
		req.Action = "encrypted.push"
		if enrol {
			if !inv.Options.Has("remote") || !inv.Options.Has("ref") {
				return usageResult("push --new-empty requires --remote URL and --ref REF")
			}
			req.Store, req.Remote, req.Ref, req.NewEmpty = root, arg("remote"), arg("ref"), true
		} else if inv.Options.Has("remote") || inv.Options.Has("ref") {
			return usageResult("--remote and --ref are given only with --new-empty")
		}
	case cli.CommandSync:
		req.Action, req.Drain = "encrypted.sync", inv.Options.Has("drain")
		if value, ok := inv.Options.One("watch"); ok {
			d, err := time.ParseDuration(value)
			if err != nil || d <= 0 {
				return usageResult("invalid observation window")
			}
			req.Watch = d
		}
	}
	m, perr := key.load(r.app.Stdin)
	if perr != nil {
		return cli.Result{Outcome: cli.OutcomeError, Error: perr}
	}
	defer m.Destroy()
	home, fail := stateFor(root)
	if fail != nil {
		return *fail
	}
	req.Home = home
	if r.name == cli.CommandSync && inv.Options.Has("recover") {
		// The key is open already: its password may come from standard
		// input, which can be read only once.
		return recoverFirst(func() cli.Result { return r.doctor().recover(ctx, inv, root, m) },
			func() cli.Result { return runWith(ctx, inv, req, m) })
	}
	return runWith(ctx, inv, req, m)
}

func (r encryptedRouter) doctor() encryptedRouter {
	doctor, _ := r.app.Handlers[cli.CommandDoctor].(encryptedRouter)
	return doctor
}

// runPlain runs the plaintext handler, after the local recovery that
// sync --recover asks for.
func (r encryptedRouter) runPlain(ctx context.Context, inv *cli.Invocation) cli.Result {
	if r.name != cli.CommandSync || !inv.Options.Has("recover") {
		return r.plain.Run(ctx, inv)
	}
	target := *inv
	target.Arguments = nil // REMOTE and BRANCH, never doctor's PATH
	return recoverFirst(func() cli.Result { return r.doctor().plain.Run(ctx, &target) },
		func() cli.Result { return r.plain.Run(ctx, withoutOption(inv, "recover")) })
}

// recoverFirst is sync --recover: one explicit request for doctor --recover
// and then the synchronization. The synchronization never starts while a
// recovery is still pending.
func recoverFirst(repair, synchronize func() cli.Result) cli.Result {
	repaired := repair()
	if repaired.Outcome == cli.OutcomeError {
		return repaired
	}
	report := struct {
		Recovery doctor.Recovery `json:"recovery"`
	}{}
	raw, err := json.Marshal(repaired.Value)
	if err != nil || json.Unmarshal(raw, &report) != nil {
		return commandError(cli.ErrorInternal, "recovery returned no result")
	}
	recovery := report.Recovery
	if recovery.Needed && !recovery.Performed {
		return commandError(cli.ErrorConflict, "sync did not start: local recovery is still pending; run engram doctor --recover to see what blocks it")
	}
	result := synchronize()
	if result.Outcome == cli.OutcomeError {
		if recovery.Performed {
			return afterLocalRecovery(result, "local recovery completed; ")
		}
		return result
	}
	merged := objectOf(result.Value)
	merged["recovery"] = recovery
	text, value := result.Text, result.Value
	result.Value = merged
	result.Text = cli.TextRendererFunc(func(w io.Writer) error {
		if recovery.Performed {
			if _, err := fmt.Fprintln(w, "Recovered an interrupted local operation."); err != nil {
				return err
			}
		}
		if text != nil {
			return text.RenderText(w)
		}
		encoder := json.NewEncoder(w)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("", "  ")
		return encoder.Encode(value)
	})
	return result
}

// afterLocalRecovery keeps a durable local repair visible in the error of
// the step that followed it.
func afterLocalRecovery(failed cli.Result, prefix string) cli.Result {
	if failed.Error == nil {
		return failed
	}
	detail := *failed.Error
	detail.Message = prefix + detail.Message
	effects, ok := failed.Value.(cli.MutationResult)
	if !ok {
		effects = cli.NewMutationResult()
	}
	effects.Durable = true
	failed.Error, failed.Value = &detail, effects
	return failed
}

func objectOf(value any) map[string]any {
	merged := map[string]any{}
	if raw, err := json.Marshal(value); err == nil {
		_ = json.Unmarshal(raw, &merged)
	}
	return merged
}

// withTransport copies the closed result of a plaintext handler so that the
// transport fields can be added to it.
func withTransport(value any) map[string]any {
	merged := objectOf(value)
	merged["transport"] = "encrypted"
	return merged
}

func exactCheckout(ctx context.Context, path string) (string, error) {
	repository, err := gitraw.Discover(ctx, path)
	if err != nil {
		return "", err
	}
	if !sameDirectory(path, repository.Root) {
		return "", errors.New("the path is not the root of a checkout")
	}
	return repository.Root, nil
}

func withoutOption(inv *cli.Invocation, name string) *cli.Invocation {
	local := *inv
	local.Options = maps.Clone(inv.Options)
	delete(local.Options, name)
	return &local
}

// recover repairs a marked clone in two independent steps. The first is the
// ordinary local recovery, which needs no key and uses no transport at all.
// The second reconciles the encrypted transport, and runs only when a key is
// available and nothing local is left to recover. A caller that already
// opened the key passes it as m and keeps its ownership.
func (r encryptedRouter) recover(ctx context.Context, inv *cli.Invocation, root string, m *keyfile.Material) cli.Result {
	key := selectKey(inv, root)
	noKey := m == nil && key.path == "" && key.configErr == nil
	inspect := func() (cli.Result, doctor.Result) {
		result := r.plain.Run(ctx, withoutOption(inv, "recover"))
		report, _ := result.Value.(doctor.Result)
		report.Recovery.Requested = true
		return result, report
	}
	local, report := inspect()
	// Taking the operation lock creates metadata inside the checkout. An
	// interrupted encrypted installation compares the checkout exactly, so
	// lock only a clone that some command already locked, or one that needs
	// local recovery.
	if local.Outcome != cli.OutcomeError && (report.Recovery.Needed || operationLockExists(root)) {
		local = r.plain.Run(ctx, inv)
		report, _ = local.Value.(doctor.Result)
	}
	if local.Outcome == cli.OutcomeError {
		return local
	}
	finish := func(encryption *controller.Result, note string) cli.Result {
		value := withTransport(report)
		lines := []string{"transport encrypted"}
		if encryption != nil {
			value["encryption"] = *encryption
			lines = append(lines, encryptedLines(*encryption)...)
		} else {
			lines = append(lines, note)
		}
		return cli.Result{Outcome: local.Outcome, Value: value, Text: cli.TextRendererFunc(func(w io.Writer) error {
			encoder := json.NewEncoder(w)
			encoder.SetEscapeHTML(false)
			encoder.SetIndent("", "  ")
			if err := encoder.Encode(report); err != nil {
				return err
			}
			_, err := fmt.Fprintln(w, strings.Join(lines, "\n"))
			return err
		})}
	}
	if report.Recovery.Needed && !report.Recovery.Performed {
		return finish(nil, "transport not checked: local recovery is still pending")
	}
	if noKey && !encryptedRequested(inv) {
		return finish(nil, "transport not checked: no private key")
	}
	// Local repairs already happened. A transport failure must not hide them.
	fail := func(failed cli.Result) cli.Result {
		if report.Recovery.Performed {
			return afterLocalRecovery(failed, "local recovery completed; encrypted transport: ")
		}
		return failed
	}
	if m == nil {
		opened, perr := key.load(r.app.Stdin)
		if perr != nil {
			return fail(cli.Result{Outcome: cli.OutcomeError, Error: perr})
		}
		defer opened.Destroy()
		m = opened
	}
	home, failed := stateFor(root)
	if failed != nil {
		return fail(*failed)
	}
	result := runWith(ctx, inv, controller.Request{Action: "encrypted.recover", Home: home, Registry: routerRegistry}, m)
	if result.Outcome == cli.OutcomeError {
		return fail(result)
	}
	encryption := result.Value.(encryptedResult).Encryption
	if encryption.State != "idle" {
		// Completing an installation changes what the local checks see.
		recovery := report.Recovery
		if local, report = inspect(); local.Outcome == cli.OutcomeError {
			return local
		}
		report.Recovery = recovery
	}
	return finish(&encryption, "")
}

func operationLockExists(root string) bool {
	_, err := os.Lstat(syncstate.OperationLockPath(filepath.Join(root, ".git")))
	return err == nil
}

// status adds the encrypted transport state to the ordinary result when a
// key is available. Without one it still reports that the clone is
// encrypted, so status never fails for lack of a key.
func (r encryptedRouter) status(ctx context.Context, inv *cli.Invocation, root string, key keySelection) cli.Result {
	local := *inv
	plain := r.plain.Run(ctx, &local)
	if plain.Outcome == cli.OutcomeError {
		return plain
	}
	merged := withTransport(plain.Value)
	lines := []string{"transport encrypted"}
	if key.path != "" {
		m, perr := key.load(r.app.Stdin)
		if perr != nil {
			return cli.Result{Outcome: cli.OutcomeError, Error: perr}
		}
		defer m.Destroy()
		home, fail := stateFor(root)
		if fail != nil {
			return *fail
		}
		res := runWith(ctx, inv, controller.Request{Action: "encrypted.status", Home: home, Queue: inv.Options.Has("queue")}, m)
		if res.Outcome == cli.OutcomeError {
			return res
		}
		enc := res.Value.(encryptedResult).Encryption
		merged["encryption"] = enc
		lines = append(lines, encryptedLines(enc)...)
	} else if inv.Options.Has("queue") || inv.Options.Has("encrypted") {
		return commandError(cli.ErrorTrust, noKeyMessage)
	}
	text := plain.Text
	return cli.Result{Outcome: plain.Outcome, Value: merged, Text: cli.TextRendererFunc(func(w io.Writer) error {
		if text != nil {
			if err := text.RenderText(w); err != nil {
				return err
			}
		}
		_, err := fmt.Fprintln(w, strings.Join(lines, "\n"))
		return err
	})}
}

// encryptedAcquire runs clone or export. A clone keeps its state directory;
// an export, which leaves no clone behind, removes it.
func encryptedAcquire(ctx context.Context, app *cli.App, inv *cli.Invocation, action, registry string) cli.Result {
	if !inv.Options.Has("encrypted") {
		return usageResult("%s over the encrypted transport requires --encrypted", strings.TrimPrefix(action, "encrypted."))
	}
	if len(inv.Arguments) != 2 {
		return usageResult("an encrypted %s requires URL and PATH", strings.TrimPrefix(action, "encrypted."))
	}
	if !inv.Options.Has("ref") || !inv.Options.Has("pin") {
		return usageResult("an encrypted %s requires --ref REF and --pin PIN", strings.TrimPrefix(action, "encrypted."))
	}
	arg := func(name string) string { s, _ := inv.Options.One(name); return s }
	to, err := filepath.Abs(inv.Arguments[1])
	if err != nil {
		return usageResult("invalid destination")
	}
	m, perr := selectKey(inv, "").load(app.Stdin)
	if perr != nil {
		return cli.Result{Outcome: cli.OutcomeError, Error: perr}
	}
	defer m.Destroy()
	home, fail := stateFor(to)
	if fail != nil {
		return *fail
	}
	if b, _ := os.ReadDir(home); len(b) != 0 {
		return commandError(cli.ErrorConflict, "the destination already has encrypted state; remove the previous clone first")
	}
	req := controller.Request{Action: action, Home: home, Remote: inv.Arguments[0], Ref: arg("ref"), Pin: arg("pin"), RootKey: arg("root-key"),
		To: to, Name: arg("name"), Email: arg("email"), Path: arg("path"), Revision: arg("revision")}
	if action == "encrypted.clone" {
		req.Registry = registry
	}
	result := runWith(ctx, inv, req, m)
	if action == "encrypted.export" || result.Outcome == cli.OutcomeError && !recoveryRequired(home) {
		_ = controller.RemoveState(home)
	}
	return result
}

// recoveryRequired reports whether a failed clone left a recovery record:
// then its state directory is kept for engram doctor --recover.
func recoveryRequired(home string) bool {
	info, err := os.Stat(filepath.Join(home, "scoped-v1.state"))
	return err == nil && info.Size() > 0
}

func encryptedBackup(ctx context.Context, app *cli.App, inv *cli.Invocation) cli.Result {
	if !inv.Options.Has("pending") || !inv.Options.Has("out") {
		return usageResult("backup requires --pending and --out FILE")
	}
	root, err := selectedStore(inv)
	if err != nil {
		return failure(err, cli.ErrorRepository, "select store")
	}
	m, perr := selectKey(inv, root).load(app.Stdin)
	if perr != nil {
		return cli.Result{Outcome: cli.OutcomeError, Error: perr}
	}
	defer m.Destroy()
	home, fail := stateFor(root)
	if fail != nil {
		return *fail
	}
	out, _ := inv.Options.One("out")
	return runWith(ctx, inv, controller.Request{Action: "encrypted.backup", Home: home, Out: out, Pending: true}, m)
}

func encryptedRestore(ctx context.Context, app *cli.App, inv *cli.Invocation) cli.Result {
	arg := func(name string) string { s, _ := inv.Options.One(name); return s }
	if !inv.Options.Has("pending") || arg("in") == "" || arg("to") == "" || arg("expect-backup") == "" {
		return usageResult("restore requires --pending, --in FILE, --expect-backup SHA256 and --to PATH")
	}
	to, err := filepath.Abs(arg("to"))
	if err != nil {
		return usageResult("invalid destination")
	}
	// The archive is checked against the active clone that holds its
	// verified base: restore runs on the selected store, never on --to.
	root, err := selectedStore(inv)
	if err != nil {
		return failure(err, cli.ErrorRepository, "select store")
	}
	m, perr := selectKey(inv, root).load(app.Stdin)
	if perr != nil {
		return cli.Result{Outcome: cli.OutcomeError, Error: perr}
	}
	defer m.Destroy()
	home, fail := stateFor(root)
	if fail != nil {
		return *fail
	}
	req := controller.Request{Action: "encrypted.restore", Home: home, In: arg("in"), To: to, ExpectBackup: arg("expect-backup"), Pending: true}
	return runWith(ctx, inv, req, m)
}

// Resolve the explicit host authority before entering the clone lease.
// Neither the key nor a private signing key reaches preparation hooks.
// Managedwrite must still match the sealed final candidate. On a marked
// clone, commit --sync then runs the encrypted synchronization.
func registerKeyApproval(app *cli.App) {
	for _, name := range []cli.CommandName{cli.CommandInit, cli.CommandCommit} {
		inner := app.Handlers[name]
		if inner == nil {
			continue
		}
		app.Handlers[name] = cli.HandlerFunc(func(ctx context.Context, inv *cli.Invocation) cli.Result {
			var root string
			var err error
			if name == cli.CommandInit {
				root = "."
				if len(inv.Arguments) > 0 {
					root = inv.Arguments[0]
				}
				if root, err = filepath.Abs(root); err != nil {
					return usageResult("invalid store path")
				}
			} else if root, err = selectedStore(inv); err != nil {
				if inv.Options.Has("private-key") {
					return commandError(cli.ErrorRepository, "unable to identify the managed store")
				}
				return inner.Run(ctx, inv)
			}
			marked := false
			if name == cli.CommandCommit {
				marked, _ = plainblock.IsMarked(ctx, root)
			}
			syncAfter := marked && inv.Options.Has("sync")
			if !inv.Options.Has("private-key") && !syncAfter {
				return inner.Run(ctx, inv)
			}
			if inv.Options.Has("dry-run") {
				return usageResult("--private-key requires explicit local acceptance")
			}
			key := selectKey(inv, root)
			m, perr := key.load(app.Stdin)
			if perr != nil {
				return cli.Result{Outcome: cli.OutcomeError, Error: perr}
			}
			defer m.Destroy()
			home, fail := stateFor(root)
			if fail != nil {
				return *fail
			}
			run := inner
			if inv.Options.Has("private-key") {
				approval, err := controller.ApproveKeys(ctx, home, root, m, name == cli.CommandInit)
				if err != nil {
					return commandError(cli.ErrorTrust, "cannot authorize public key changes against the accepted root")
				}
				ctx = managedwrite.WithKeyAuthority(ctx, approval)
			}
			if !syncAfter {
				return run.Run(ctx, inv)
			}
			local := *inv
			local.Options = make(cli.OptionValues, len(inv.Options))
			for k, v := range inv.Options {
				if k != "sync" {
					local.Options[k] = v
				}
			}
			local.Options["no-sync"] = []string{"true"}
			result := run.Run(ctx, &local)
			commit, ok := result.Value.(commitCommandResult)
			if !ok || !commit.Created || result.Outcome != cli.OutcomeOK {
				return result
			}
			synced := runWith(ctx, inv, controller.Request{Action: "encrypted.sync", Home: home, Registry: routerRegistry}, m)
			sync := &commitSyncResult{Trigger: "flag", Outcome: cli.OutcomeOK}
			if synced.Outcome == cli.OutcomeError {
				sync.Outcome, sync.Error = cli.OutcomeError, synced.Error
				result.Outcome = cli.OutcomeIssues
			} else if st := synced.Value.(encryptedResult).Encryption.State; st != "published" && st != "up-to-date" {
				sync.Outcome = cli.OutcomeIssues
			}
			commit.Sync = sync
			result.Value = commit
			return result
		})
	}
}
