package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/encrypted/controller"
	"github.com/ontopix/engram/internal/encrypted/keyfile"
)

type keyResult struct {
	State       string `json:"state"`
	Fingerprint string `json:"fingerprint"`
	PrivateKey  string `json:"private_key,omitempty"`
	PublicKey   string `json:"public_key,omitempty"`
	Public      string `json:"public,omitempty"`
	Sealed      *bool  `json:"sealed,omitempty"`
	Clone       string `json:"clone,omitempty"`
}

func keyOK(r keyResult) cli.Result {
	return cli.Result{Outcome: cli.OutcomeOK, Value: r, Text: cli.TextRendererFunc(func(w io.Writer) error {
		lines := []string{r.State, "fingerprint " + r.Fingerprint}
		if r.PrivateKey != "" {
			lines = append(lines, "private key "+r.PrivateKey)
		}
		if r.PublicKey != "" {
			lines = append(lines, "public key "+r.PublicKey)
		}
		if r.Sealed != nil {
			lines = append(lines, fmt.Sprintf("password %t", *r.Sealed))
		}
		if r.Clone != "" {
			lines = append(lines, "clone "+r.Clone)
		}
		if r.Public != "" {
			lines = append(lines, strings.TrimSuffix(r.Public, "\n"))
		}
		_, err := fmt.Fprintln(w, strings.Join(lines, "\n"))
		return err
	})}
}

// newPassword chooses the password a key file is written with. Without a
// terminal, writing a plaintext key requires an explicit --no-password.
func newPassword(inv *cli.Invocation, stdin io.Reader) ([]byte, *cli.ProtocolError) {
	if inv.Options.Has("no-password") {
		return nil, nil
	}
	env, _ := inv.Options.One("password-env")
	file, _ := inv.Options.One("password-file")
	src := keyfile.Source{Env: env, File: file, Stdin: stdin, NoInput: inv.Options.Has("no-input")}
	password, err := src.Password("New password for the private key: ", true)
	if env != "" {
		os.Unsetenv(env)
	}
	switch {
	case err == nil:
	case errors.Is(err, keyfile.ErrNoPassword):
		return nil, &cli.ProtocolError{Kind: cli.ErrorUsage, Message: "choose --password-env NAME, --password-file FILE or --no-password, or run in a terminal"}
	default:
		return nil, &cli.ProtocolError{Kind: cli.ErrorUsage, Message: err.Error()}
	}
	if len(password) < keyfile.MinPasswordLength {
		clear(password)
		return nil, &cli.ProtocolError{Kind: cli.ErrorUsage, Message: fmt.Sprintf("the password must have at least %d characters", keyfile.MinPasswordLength)}
	}
	return password, nil
}

func writeKeyFile(path string, m *keyfile.Material, password []byte, replace bool) *cli.ProtocolError {
	data, err := keyfile.Encode(*m, password)
	if err != nil {
		return &cli.ProtocolError{Kind: cli.ErrorUsage, Message: "cannot encode the private key file"}
	}
	defer clear(data)
	if err := keyfile.Write(path, data, replace); err != nil {
		switch {
		case errors.Is(err, os.ErrExist):
			return &cli.ProtocolError{Kind: cli.ErrorConflict, Message: "the private key file already exists"}
		case errors.Is(err, keyfile.ErrInsideRepository), errors.Is(err, keyfile.ErrUnsafeFile):
			return &cli.ProtocolError{Kind: cli.ErrorTrust, Message: err.Error()}
		}
		return &cli.ProtocolError{Kind: cli.ErrorConflict, Message: "cannot write the private key file"}
	}
	return nil
}

// writePublic creates a public key file; it never replaces one.
func writePublic(path string, data []byte) *cli.ProtocolError {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return &cli.ProtocolError{Kind: cli.ErrorConflict, Message: "cannot create the public key file"}
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return &cli.ProtocolError{Kind: cli.ErrorConflict, Message: "cannot write the public key file"}
	}
	return nil
}

func abs(path string) string {
	if p, err := filepath.Abs(path); err == nil {
		return p
	}
	return path
}

func failed(e *cli.ProtocolError) cli.Result { return cli.Result{Outcome: cli.OutcomeError, Error: e} }

func registerKeyCommands(app *cli.App) {
	app.Handlers[cli.CommandKeyNew] = cli.HandlerFunc(func(ctx context.Context, inv *cli.Invocation) cli.Result {
		out, ok := inv.Options.One("out")
		if !ok {
			return usageResult("key new requires --out FILE")
		}
		password, perr := newPassword(inv, app.Stdin)
		if perr != nil {
			return failed(perr)
		}
		defer clear(password)
		m, pub, err := controller.NewKey(ctx)
		if err != nil {
			return controllerError(err)
		}
		defer m.Destroy()
		if perr = writeKeyFile(out, m, password, false); perr != nil {
			return failed(perr)
		}
		sealed := password != nil
		r := keyResult{State: "created", Fingerprint: pub.Fingerprint(), PrivateKey: abs(out), Sealed: &sealed}
		if p, ok := inv.Options.One("pub"); ok {
			if perr = writePublic(p, pub.Bytes()); perr != nil {
				return failed(perr)
			}
			r.PublicKey = abs(p)
		} else {
			r.Public = string(pub.Bytes())
		}
		return keyOK(r)
	})
	app.Handlers[cli.CommandKeyPublic] = cli.HandlerFunc(func(ctx context.Context, inv *cli.Invocation) cli.Result {
		key := selectKey(inv, "")
		m, perr := key.load(app.Stdin)
		if perr != nil {
			return failed(perr)
		}
		defer m.Destroy()
		pub, err := controller.PublicKey(ctx, m)
		if err != nil {
			return controllerError(err)
		}
		r := keyResult{State: "public", Fingerprint: pub.Fingerprint()}
		if p, ok := inv.Options.One("out"); ok {
			if perr = writePublic(p, pub.Bytes()); perr != nil {
				return failed(perr)
			}
			r.PublicKey = abs(p)
		} else {
			r.Public = string(pub.Bytes())
		}
		return keyOK(r)
	})
	app.Handlers[cli.CommandKeyPassword] = cli.HandlerFunc(func(ctx context.Context, inv *cli.Invocation) cli.Result {
		key := selectKey(inv, "")
		if key.path == "" {
			return usageResult("key password requires --private-key FILE")
		}
		if p, _ := inv.Options.One("password-file"); p == "-" && key.passwordFile == "-" {
			return usageResult("only one password can come from standard input")
		}
		m, perr := key.load(app.Stdin)
		if perr != nil {
			return failed(perr)
		}
		defer m.Destroy()
		password, perr := newPassword(inv, app.Stdin)
		if perr != nil {
			return failed(perr)
		}
		defer clear(password)
		if perr = writeKeyFile(key.path, m, password, true); perr != nil {
			return failed(perr)
		}
		pub, err := controller.PublicKey(ctx, m)
		if err != nil {
			return controllerError(err)
		}
		sealed := password != nil
		return keyOK(keyResult{State: "updated", Fingerprint: pub.Fingerprint(), PrivateKey: abs(key.path), Sealed: &sealed})
	})
	app.Handlers[cli.CommandKeyList] = cli.HandlerFunc(func(ctx context.Context, inv *cli.Invocation) cli.Result {
		root, err := selectedStore(inv)
		if err != nil {
			return failure(err, cli.ErrorRepository, "select store")
		}
		path, _ := inv.Options.One("path")
		r, err := controller.Run(ctx, controller.Request{Action: "encrypted.keys", Store: root, Path: path}, nil)
		if err != nil {
			return controllerError(err)
		}
		return encryptedOK(r)
	})
	app.Handlers[cli.CommandKeyImport] = cli.HandlerFunc(func(ctx context.Context, inv *cli.Invocation) cli.Result {
		home, _ := inv.Options.One("home")
		out, _ := inv.Options.One("out")
		if home == "" || out == "" {
			return usageResult("key import requires --home DIR and --out FILE")
		}
		if f, _ := inv.Options.One("password-file"); f == "-" {
			return usageResult("standard input carries the unlock key of the home")
		}
		if app.Stdin == nil {
			return commandError(cli.ErrorTrust, "expected the 32-byte unlock key of the home on standard input")
		}
		master, err := io.ReadAll(io.LimitReader(app.Stdin, 33))
		defer clear(master)
		if err != nil || len(master) != 32 {
			return commandError(cli.ErrorTrust, "expected the 32-byte unlock key of the home on standard input")
		}
		password, perr := newPassword(inv, nil)
		if perr != nil {
			return failed(perr)
		}
		defer clear(password)
		home, err = filepath.Abs(home)
		if err != nil {
			return usageResult("invalid home")
		}
		base, err := EncryptedStateBase()
		if err != nil {
			return commandError(cli.ErrorCapability, "cannot locate the user state directory")
		}
		// The home is only read. If the key file cannot be written, the
		// state sealed for it is removed again.
		m, imported, err := controller.ImportHome(ctx, home, master, base)
		if err != nil {
			return controllerError(err)
		}
		defer m.Destroy()
		if perr = writeKeyFile(out, m, password, false); perr != nil {
			if imported.State != "" {
				_ = controller.RemoveState(imported.State)
			}
			return failed(perr)
		}
		sealed := password != nil
		return keyOK(keyResult{State: "imported", Fingerprint: imported.Key.Fingerprint(), PrivateKey: abs(out), Sealed: &sealed, Clone: imported.Root})
	})
}
