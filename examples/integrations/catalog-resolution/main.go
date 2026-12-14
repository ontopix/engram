// Command catalog-resolution previews or explicitly stages one generated-only
// catalog conflict in an already retained Engram replay.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/ontopix/engram/internal/managedread"
	"github.com/ontopix/engram/internal/pullflow"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "catalog-resolution:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, output io.Writer) error {
	var approval string
	switch {
	case len(args) == 2 && args[0] == "preview":
	case len(args) == 3 && args[0] == "stage" && args[2] != "":
		approval = args[2]
	default:
		return errors.New("usage: catalog-resolution preview STORE | catalog-resolution stage STORE SHA256")
	}
	store, err := managedread.Open(ctx, args[1])
	if err != nil {
		return err
	}
	proposal, err := pullflow.New(nil).ResolveCatalogs(ctx, store, approval)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	return encoder.Encode(proposal)
}
