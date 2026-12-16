//go:build (darwin && arm64 && !ios) || (linux && !android && (amd64 || arm64))

// Command stage-github-root prepares a local candidate for an operator-led
// migration. It has no operation to upload it or change a remote reference.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/ontopix/engram/internal/encrypted/controller"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, input io.Reader, out, diagnostic io.Writer) int {
	var p controller.GitHubRootPlan
	flags := flag.NewFlagSet("stage-github-root", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&p.Home, "home", "", "")
	flags.StringVar(&p.Store, "store", "", "")
	flags.StringVar(&p.Directory, "stage", "", "")
	flags.StringVar(&p.Remote, "remote", "", "")
	flags.StringVar(&p.Plaintext, "plaintext", "", "")
	flags.StringVar(&p.Accepted, "accepted", "", "")
	flags.StringVar(&p.Owner, "owner", "", "")
	if len(args) != 14 || flags.Parse(args) != nil || flags.NFlag() != 7 || flags.NArg() != 0 {
		fmt.Fprintln(diagnostic, "usage: stage-github-root --home DIR --store DIR --stage DIR --remote GITHUB_URL --plaintext OLD_SHA --accepted NEW_SHA --owner PUBLIC_FILE_SHA256")
		return 2
	}
	var key [33]byte
	defer clear(key[:])
	if n, err := io.ReadFull(input, key[:]); n != 32 || !errors.Is(err, io.ErrUnexpectedEOF) {
		fmt.Fprintln(diagnostic, "expected exactly 32 unlock bytes on stdin")
		return 2
	}
	receipt, err := controller.StageGitHubRoot(ctx, p, key[:32])
	if err != nil {
		fmt.Fprintln(diagnostic, "staging stopped. Preserve the private home and directory. Inspect encrypted status before proceeding.")
		return 2
	}
	if json.NewEncoder(out).Encode(receipt) != nil {
		fmt.Fprintln(diagnostic, "receipt unavailable. Preserve the candidate and pending home.")
		return 2
	}
	return 0
}
