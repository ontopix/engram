package userconfig

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func testHost(goos string, environment map[string]string, home string) host {
	return host{
		goos:   goos,
		getenv: func(name string) string { return environment[name] },
		home: func() (string, error) {
			if home == "" {
				return "", errors.New("no home")
			}
			return home, nil
		},
		userConfigDir: func() (string, error) {
			if goos == "darwin" {
				return filepath.Join(home, "Library", "Application Support"), nil
			}
			if value := environment["APPDATA"]; value != "" {
				return value, nil
			}
			return filepath.Join(home, ".config"), nil
		},
	}
}

func TestBaseDirectoriesByPlatform(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	for _, goos := range []string{"darwin", "linux", "freebsd"} {
		h := testHost(goos, map[string]string{}, home)
		for name, test := range map[string]struct {
			resolve func() (string, error)
			want    string
		}{
			"config": {h.configDir, filepath.Join(home, ".config", "engram")},
			"data":   {h.dataDir, filepath.Join(home, ".local", "share", "engram")},
			"state":  {h.stateDir, filepath.Join(home, ".local", "state", "engram")},
		} {
			if got, err := test.resolve(); err != nil || got != test.want {
				t.Errorf("%s %s dir = %q, %v; want %q", goos, name, got, err, test.want)
			}
		}
	}
	windows := testHost("windows", map[string]string{"APPDATA": filepath.Join(base, "roaming"), "LOCALAPPDATA": filepath.Join(base, "local")}, home)
	if got, err := windows.configDir(); err != nil || got != filepath.Join(base, "roaming", "engram") {
		t.Errorf("windows config dir = %q, %v", got, err)
	}
	if got, err := windows.dataDir(); err != nil || got != filepath.Join(base, "local", "engram") {
		t.Errorf("windows data dir = %q, %v", got, err)
	}
	if got, err := windows.stateDir(); err != nil || got != filepath.Join(base, "local", "engram", "state") {
		t.Errorf("windows state dir = %q, %v", got, err)
	}
}

func TestBaseDirectoriesHonourXDGAndOverrides(t *testing.T) {
	base := t.TempDir()
	environment := map[string]string{
		"XDG_CONFIG_HOME": filepath.Join(base, "xdg-config"),
		"XDG_DATA_HOME":   filepath.Join(base, "xdg-data"),
		"XDG_STATE_HOME":  filepath.Join(base, "xdg-state"),
	}
	for _, goos := range []string{"darwin", "linux", "windows"} {
		h := testHost(goos, environment, filepath.Join(base, "home"))
		if got, _ := h.configDir(); got != filepath.Join(base, "xdg-config", "engram") {
			t.Errorf("%s XDG config dir = %q", goos, got)
		}
		if got, _ := h.dataDir(); got != filepath.Join(base, "xdg-data", "engram") {
			t.Errorf("%s XDG data dir = %q", goos, got)
		}
		if got, _ := h.stateDir(); got != filepath.Join(base, "xdg-state", "engram") {
			t.Errorf("%s XDG state dir = %q", goos, got)
		}
	}
	environment[ConfigDirEnv] = filepath.Join(base, "isolated-config")
	environment[DataDirEnv] = filepath.Join(base, "isolated-data")
	environment[StateDirEnv] = filepath.Join(base, "isolated-state")
	h := testHost("darwin", environment, filepath.Join(base, "home"))
	if got, _ := h.configDir(); got != environment[ConfigDirEnv] {
		t.Errorf("override config dir = %q", got)
	}
	if got, _ := h.dataDir(); got != environment[DataDirEnv] {
		t.Errorf("override data dir = %q", got)
	}
	if got, _ := h.stateDir(); got != environment[StateDirEnv] {
		t.Errorf("override state dir = %q", got)
	}
	if _, ok := h.formerConfigDir(); ok {
		t.Error("an isolated configuration must not migrate from the former directory")
	}
}

func TestRelativeDirectoryVariablesAreErrors(t *testing.T) {
	for _, variable := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", ConfigDirEnv, DataDirEnv, StateDirEnv} {
		h := testHost("linux", map[string]string{variable: "relative/dir"}, t.TempDir())
		var err error
		switch {
		case strings.Contains(variable, "CONFIG"):
			_, err = h.configDir()
		case strings.Contains(variable, "DATA"):
			_, err = h.dataDir()
		default:
			_, err = h.stateDir()
		}
		if err == nil || !strings.Contains(err.Error(), variable) {
			t.Errorf("%s=relative/dir: err = %v", variable, err)
		}
	}
}

func TestFormerConfigDirIsApplicationSupportOnMacOS(t *testing.T) {
	home := t.TempDir()
	former, ok := testHost("darwin", map[string]string{}, home).formerConfigDir()
	if !ok || former != filepath.Join(home, "Library", "Application Support", "engram") {
		t.Fatalf("former = %q, %t", former, ok)
	}
}
