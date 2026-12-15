package commands

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ontopix/engram/internal/attachment"
	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/encrypted/plainblock"
	"github.com/ontopix/engram/internal/projectsetup"
	"github.com/ontopix/engram/internal/transport"
)

func (b encryptedBlock) acquisition(ctx context.Context, inv *cli.Invocation) cli.Result {
	if b.name == cli.CommandClone {
		if len(inv.Arguments) == 0 || transport.ValidateLocation(inv.Arguments[0]) != nil {
			return b.inner.Run(ctx, inv)
		}
		location := inv.Arguments[0]
		var destination string
		if len(inv.Arguments) == 2 {
			destination, _ = filepath.Abs(inv.Arguments[1])
		} else {
			destination, _ = transport.DefaultDestination(location)
		}
		if !plainAcquisition(ctx, location, destination) {
			return plaintextDenied(ctx)
		}
		return b.inner.Run(ctx, inv)
	}

	// Preflight the entire manifest before even the first acquisition.
	// Setup itself resolves and reads it again. As with other project files,
	// the caller must keep it stable during setup.
	option, _ := inv.Options.One("project")
	project, err := attachment.ResolveProject(ctx, option)
	if err != nil {
		return failure(err, cli.ErrorIO, "select setup project")
	}
	config, _, err := projectsetup.LoadConfig(project)
	if err != nil {
		return failure(err, cli.ErrorIntegration, "setup project")
	}
	if config != nil {
		for _, item := range config.Attachments {
			dest := filepath.Join(project, projectsetup.MemoryDirName, item.Name)
			if !plainAcquisition(ctx, item.URL, dest) {
				return plaintextDenied(ctx)
			}
		}
	}
	return b.inner.Run(ctx, inv)
}

func plainAcquisition(ctx context.Context, location, destination string) bool {
	if destination != "" && !unmarkedPath(ctx, destination) {
		return false
	}
	if !strings.HasPrefix(location, "file://") {
		return true
	}
	u, err := url.Parse(location)
	if err != nil || strings.ContainsAny(location, "?#") || strings.ContainsRune(u.Path, 0) || strings.HasPrefix(u.Path, "/~") {
		return false
	}
	name := filepath.FromSlash(u.Path)
	if runtime.GOOS == "windows" {
		name = strings.TrimPrefix(name, "\\")
	}
	// Git can also resolve a local source with an implicit .git suffix.
	return unmarkedPath(ctx, name) && unmarkedPath(ctx, strings.TrimRight(name, string(filepath.Separator))+".git")
}

func unmarkedPath(ctx context.Context, name string) bool {
	info, err := os.Stat(name)
	if os.IsNotExist(err) {
		return true
	} else if err != nil {
		return false
	}
	// A non-repository directory should retain acquisition's normal
	// conflict or missing-source diagnostic. Never search its parents.
	if info.IsDir() {
		_, control := os.Lstat(filepath.Join(name, ".git"))
		_, head := os.Lstat(filepath.Join(name, "HEAD"))
		if os.IsNotExist(control) && os.IsNotExist(head) {
			return true
		}
	}
	marked, err := plainblock.IsMarked(ctx, name)
	return !marked && err == nil
}
