package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/encrypted/controller"
)

func registerEncrypted(app *cli.App, registry string) {
	for _, c := range app.Model.Commands {
		if !strings.HasPrefix(string(c.Name), "encrypted.") {
			continue
		}
		app.Handlers[c.Name] = cli.HandlerFunc(func(ctx context.Context, inv *cli.Invocation) cli.Result {
			arg := func(name string) string { s, _ := inv.Options.One(name); return s }
			req := controller.Request{Action: string(inv.Command.Name), Store: inv.Globals.Store, Registry: registry,
				Home: arg("home"), Path: arg("path"), In: arg("in"), Out: arg("out"), Remote: arg("remote"), Ref: arg("ref"),
				Pin: arg("pin"), RootKey: arg("root-key"), To: arg("to"), Revision: arg("revision"), Name: arg("name"), Email: arg("email"), NewEmpty: inv.Options.Has("new-empty")}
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
				for _, e := range []error{controller.ErrCapability, controller.ErrLimit} {
					if errors.Is(err, e) {
						return commandError(cli.ErrorCapability, e.Error())
					}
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
				if r.Recovery {
					lines = append(lines, "recovery required")
				}
				_, err := fmt.Fprintln(w, strings.Join(lines, "\n"))
				return err
			})}
		})
	}
}
