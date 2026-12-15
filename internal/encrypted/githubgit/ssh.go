//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package githubgit

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/ontopix/engram/internal/encrypted/outergit"
)

func gitPath() string {
	if runtime.GOOS == "darwin" {
		return "/Library/Developer/CommandLineTools/usr/bin/git"
	}
	return "/usr/bin/git"
}

func tempRoot() string {
	if runtime.GOOS == "darwin" {
		return "/private/tmp"
	}
	return "/tmp"
}

func sshService(path, control string) (service, error) {
	master, persist := "no", "no"
	if control == "" {
		control = "none"
	} else {
		master, persist = "auto", "12s"
	}
	socket := os.Getenv("SSH_AUTH_SOCK")
	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket {
		return nil, outergit.ErrUnavailable
	}
	pin, err := os.Lstat(socket)
	if err != nil || pin.Mode().Type() != os.ModeSocket || pin.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, outergit.ErrUnavailable
	}
	return func(ctx context.Context, verb string) (*exec.Cmd, error) {
		now, err := os.Lstat(socket)
		if err != nil || !os.SameFile(pin, now) || now.Mode().Type() != os.ModeSocket {
			return nil, outergit.ErrChanged
		}
		// The path is from validBinding's ASCII subset. No local shell,
		// remote selection, login configuration or private key file.
		cmd := exec.CommandContext(ctx, "/usr/bin/ssh",
			"-F", "/dev/null", "-T", "-a", "-x",
			"-oBatchMode=yes", "-oPreferredAuthentications=publickey",
			"-oIdentityFile=none", "-oIdentityAgent=SSH_AUTH_SOCK",
			"-oStrictHostKeyChecking=yes", "-oUpdateHostKeys=no", "-oVerifyHostKeyDNS=no",
			"-oUserKnownHostsFile=~/.ssh/known_hosts", "-oGlobalKnownHostsFile=/dev/null",
			"-oClearAllForwardings=yes", "-oControlMaster="+master, "-oControlPath="+control,
			"-oControlPersist="+persist,
			"-oProxyCommand=none", "-oPermitLocalCommand=no", "-oLogLevel=ERROR",
			"-oConnectionAttempts=1", "-oConnectTimeout=15", "git@github.com",
			"git-"+verb+" '"+path+"'")
		cmd.Dir = "/"
		cmd.Env = []string{"LC_ALL=C", "SSH_AUTH_SOCK=" + socket}
		return cmd, nil
	}, nil
}
