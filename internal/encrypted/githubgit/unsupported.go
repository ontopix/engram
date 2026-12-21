//go:build !(darwin && arm64) && !(linux && (amd64 || arm64))

package githubgit

import "github.com/ontopix/engram/internal/encrypted/outergit"

func sshService(string, string) (service, error) { return nil, outergit.ErrUnavailable }
func gitPath() string                            { return "" }
func tempRoot() string                           { return "" }
