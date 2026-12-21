//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

// Command stage-github-root prepares a local candidate for an operator-led
// migration. It has no operation to upload it or change a remote reference.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/ontopix/engram/internal/encrypted/controller"
	"github.com/ontopix/engram/internal/encrypted/keyfile"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, input io.Reader, out, diagnostic io.Writer) int {
	var p controller.GitHubRootPlan
	var keyPath, passwordEnv string
	flags := flag.NewFlagSet("stage-github-root", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&p.Home, "state", "", "")
	flags.StringVar(&keyPath, "private-key", "", "")
	flags.StringVar(&passwordEnv, "private-key-password-env", "", "")
	flags.StringVar(&p.Store, "store", "", "")
	flags.StringVar(&p.Directory, "stage", "", "")
	flags.StringVar(&p.Remote, "remote", "", "")
	flags.StringVar(&p.Plaintext, "plaintext", "", "")
	flags.StringVar(&p.Accepted, "accepted", "", "")
	flags.StringVar(&p.Owner, "owner", "", "")
	if flags.Parse(args) != nil || flags.NArg() != 0 || p.Home == "" || keyPath == "" || p.Store == "" || p.Directory == "" ||
		p.Remote == "" || p.Plaintext == "" || p.Accepted == "" || p.Owner == "" {
		fmt.Fprintln(diagnostic, "usage: stage-github-root --private-key FILE [--private-key-password-env NAME] --state DIR --store DIR --stage DIR --remote GITHUB_URL --plaintext OLD_SHA --accepted NEW_SHA --owner PUBLIC_FILE_SHA256")
		return 2
	}
	data, err := keyfile.Read(keyPath)
	if err != nil {
		fmt.Fprintln(diagnostic, "cannot read the private key file")
		return 2
	}
	defer clear(data)
	var password []byte
	if keyfile.Sealed(data) {
		password, err = keyfile.Source{Env: passwordEnv, Stdin: input}.Password("Password for the private key: ", false)
		if err != nil {
			fmt.Fprintln(diagnostic, "the private key file is sealed: give --private-key-password-env NAME or run in a terminal")
			return 2
		}
		defer clear(password)
	}
	key, err := keyfile.Decode(data, password)
	if err != nil {
		fmt.Fprintln(diagnostic, "cannot open the private key file")
		return 2
	}
	defer key.Destroy()
	receipt, err := controller.StageGitHubRoot(ctx, p, &key)
	if err != nil {
		fmt.Fprintln(diagnostic, "staging stopped. Preserve the private state and directory. Inspect engram status before proceeding.")
		return 2
	}
	if json.NewEncoder(out).Encode(receipt) != nil {
		fmt.Fprintln(diagnostic, "receipt unavailable. Preserve the candidate and pending state.")
		return 2
	}
	return 0
}
