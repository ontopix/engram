// Package userconfig owns the operator's local Engram configuration: the
// base directories, the hand-editable preferences in config.yaml, and the
// command-written authorizations in trust.json.
//
// The two files follow one rule: what Engram reads from config.yaml never
// grants authority. Hook trust, synchronization grants and a clone's default
// private key exist only in trust.json, which only explicit commands write.
package userconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// Environment variables that select the base directories. They take
// precedence over the XDG variables and exist for tests and isolated hosts.
const (
	ConfigDirEnv = "ENGRAM_CONFIG_DIR"
	DataDirEnv   = "ENGRAM_DATA_DIR"
	StateDirEnv  = "ENGRAM_STATE_DIR"
)

// File names inside ConfigDir.
const (
	PreferencesFileName = "config.yaml"
	TrustFileName       = "trust.json"
)

// host is the process environment the directory rules read. Tests replace
// it; production uses the real process values.
type host struct {
	goos          string
	getenv        func(string) string
	home          func() (string, error)
	userConfigDir func() (string, error)
}

func processHost() host {
	return host{goos: runtime.GOOS, getenv: os.Getenv, home: os.UserHomeDir, userConfigDir: os.UserConfigDir}
}

// ConfigDir is $ENGRAM_CONFIG_DIR, else $XDG_CONFIG_HOME/engram, else
// ~/.config/engram. macOS uses ~/.config too, not ~/Library/Application
// Support. On Windows the last fallback is %AppData%\engram.
func ConfigDir() (string, error) { return processHost().configDir() }

// DataDir is $ENGRAM_DATA_DIR, else $XDG_DATA_HOME/engram, else
// ~/.local/share/engram. On Windows the last fallback is
// %LocalAppData%\engram.
func DataDir() (string, error) { return processHost().dataDir() }

// StateDir is $ENGRAM_STATE_DIR, else $XDG_STATE_HOME/engram, else
// ~/.local/state/engram. On Windows the last fallback is
// %LocalAppData%\engram\state.
func StateDir() (string, error) { return processHost().stateDir() }

// PreferencesPath is ConfigDir()/config.yaml.
func PreferencesPath() (string, error) {
	directory, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(directory, PreferencesFileName), nil
}

// TrustPath is ConfigDir()/trust.json.
func TrustPath() (string, error) {
	directory, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(directory, TrustFileName), nil
}

// formerConfigDir is the rc.13 configuration directory,
// os.UserConfigDir()/engram, read only by the migration. It is skipped when
// ENGRAM_CONFIG_DIR isolates the configuration, so an isolated environment
// never touches the operator's real files.
func formerConfigDir() (string, bool) {
	return processHost().formerConfigDir()
}

func (h host) configDir() (string, error) {
	return h.resolve(ConfigDirEnv, "XDG_CONFIG_HOME", func() (string, error) {
		if h.goos == "windows" {
			root, err := h.userConfigDir()
			if err != nil {
				return "", fmt.Errorf("resolve configuration directory: %w", err)
			}
			return filepath.Join(root, "engram"), nil
		}
		return h.underHome(".config", "engram")
	})
}

func (h host) dataDir() (string, error) {
	return h.resolve(DataDirEnv, "XDG_DATA_HOME", func() (string, error) {
		if h.goos == "windows" {
			return h.localAppData("engram")
		}
		return h.underHome(".local", "share", "engram")
	})
}

func (h host) stateDir() (string, error) {
	return h.resolve(StateDirEnv, "XDG_STATE_HOME", func() (string, error) {
		if h.goos == "windows" {
			return h.localAppData("engram", "state")
		}
		return h.underHome(".local", "state", "engram")
	})
}

func (h host) formerConfigDir() (string, bool) {
	if h.getenv(ConfigDirEnv) != "" || h.userConfigDir == nil {
		return "", false
	}
	root, err := h.userConfigDir()
	if err != nil || root == "" || !filepath.IsAbs(root) {
		return "", false
	}
	return filepath.Join(root, "engram"), true
}

func (h host) resolve(override, xdg string, fallback func() (string, error)) (string, error) {
	if value := h.getenv(override); value != "" {
		if !filepath.IsAbs(value) {
			return "", fmt.Errorf("%s must be an absolute path", override)
		}
		return filepath.Clean(value), nil
	}
	if value := h.getenv(xdg); value != "" {
		if !filepath.IsAbs(value) {
			return "", fmt.Errorf("%s must be an absolute path", xdg)
		}
		return filepath.Join(value, "engram"), nil
	}
	return fallback()
}

func (h host) underHome(elements ...string) (string, error) {
	home, err := h.home()
	if err != nil || home == "" {
		if err == nil {
			err = fmt.Errorf("home directory is empty")
		}
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("home directory %q is not absolute", home)
	}
	return filepath.Join(append([]string{home}, elements...)...), nil
}

func (h host) localAppData(elements ...string) (string, error) {
	value := h.getenv("LOCALAPPDATA")
	if value == "" {
		return "", fmt.Errorf("LOCALAPPDATA is not set")
	}
	if !filepath.IsAbs(value) {
		return "", fmt.Errorf("LOCALAPPDATA must be an absolute path")
	}
	return filepath.Join(append([]string{value}, elements...)...), nil
}
