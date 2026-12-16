package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/encrypted/controller"
	"github.com/ontopix/engram/internal/managedwrite"
)

func registerEncrypted(app *cli.App, registry string) {
	for _, c := range app.Model.Commands {
		if !strings.HasPrefix(string(c.Name), "encrypted.") {
			continue
		}
		app.Handlers[c.Name] = cli.HandlerFunc(func(ctx context.Context, inv *cli.Invocation) cli.Result {
			arg := func(name string) string { s, _ := inv.Options.One(name); return s }
			req := controller.Request{Action: string(inv.Command.Name), Store: inv.Globals.Store, Registry: registry, Continue: inv.Options.Has("continue"), Abort: inv.Options.Has("abort"),
				Home: arg("home"), Path: arg("path"), In: arg("in"), Out: arg("out"), Remote: arg("remote"), Ref: arg("ref"),
				Pin: arg("pin"), RootKey: arg("root-key"), To: arg("to"), Revision: arg("revision"), Name: arg("name"), Email: arg("email"), NewEmpty: inv.Options.Has("new-empty")}
			req.Queue, req.Drain = inv.Options.Has("queue"), inv.Options.Has("drain")
			req.Pending, req.ExpectBackup = inv.Options.Has("pending"), arg("expect-backup")
			req.Checkpoint = inv.Options.Has("checkpoint")
			if value, ok := inv.Options.One("watch"); ok {
				duration, err := time.ParseDuration(value)
				if err != nil || duration <= 0 {
					return commandError(cli.ErrorUsage, "invalid observation window")
				}
				req.Watch = duration
			}
			var master []byte
			if inv.Command.Name != cli.CommandEncryptedKeys {
				if app.Stdin == nil {
					return commandError(cli.ErrorTrust, "expected a 32-byte unlock key on standard input")
				}
				var err error
				master, err = io.ReadAll(io.LimitReader(app.Stdin, 33))
				defer clear(master)
				if err != nil || len(master) != 32 {
					return commandError(cli.ErrorTrust, "expected a 32-byte unlock key on standard input")
				}
			}
			r, err := controller.Run(ctx, req, master)
			if err != nil {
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
				return commandError(cli.ErrorTrust, controller.ErrTrust.Error())
			}
			return cli.Result{Outcome: cli.OutcomeOK, Value: r, Text: cli.TextRendererFunc(func(w io.Writer) error {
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
				_, err := fmt.Fprintln(w, strings.Join(lines, "\n"))
				return err
			})}
		})
	}
}

// Resolve the explicit host authority before entering the clone lease.
// Neither the unlock key nor a private signing key reaches preparation
// hooks. Managedwrite must still match the sealed final candidate.
func registerKeyApproval(app *cli.App) {
	for _, name := range []cli.CommandName{cli.CommandInit, cli.CommandCommit} {
		inner := app.Handlers[name]
		if inner == nil {
			continue
		}
		app.Handlers[name] = cli.HandlerFunc(func(ctx context.Context, inv *cli.Invocation) cli.Result {
			home, ok := inv.Options.One("key-home")
			if !ok {
				return inner.Run(ctx, inv)
			}
			if inv.Options.Has("dry-run") || inv.Options.Has("sync") || home == "" {
				return commandError(cli.ErrorUsage, "--key-home requires explicit local acceptance")
			}
			if app.Stdin == nil {
				return commandError(cli.ErrorTrust, "key changes require an unlocked identity")
			}
			master, err := io.ReadAll(io.LimitReader(app.Stdin, 33))
			defer clear(master)
			if err != nil || len(master) != 32 {
				return commandError(cli.ErrorTrust, "expected a 32-byte unlock key on standard input")
			}
			var root string
			if name == cli.CommandInit {
				root = "."
				if len(inv.Arguments) > 0 {
					root = inv.Arguments[0]
				}
			} else {
				root, err = selectedStore(inv)
				if err != nil {
					return commandError(cli.ErrorRepository, "unable to identify the managed store")
				}
			}
			approval, err := controller.ApproveKeys(ctx, home, root, master, name == cli.CommandInit)
			clear(master)
			if err != nil {
				return commandError(cli.ErrorTrust, "cannot authorize public key changes against the accepted root")
			}
			return inner.Run(managedwrite.WithKeyAuthority(ctx, approval), inv)
		})
	}
}
