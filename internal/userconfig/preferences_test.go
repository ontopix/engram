package userconfig

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writePreferences(t *testing.T, content string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestPreferencesAbsentMeansDefaults(t *testing.T) {
	preferences, err := LoadPreferencesFile(filepath.Join(t.TempDir(), "config.yaml"), "/home/me")
	if err != nil || preferences.Present || preferences.Harness.Set() || preferences.Harness.Source != SourceDefault {
		t.Fatalf("absent = %#v, %v", preferences, err)
	}
}

func TestPreferencesReadEveryKeyWithItsSource(t *testing.T) {
	home := t.TempDir()
	name := writePreferences(t, `version: 1
harness: claude-code
tmp-dir: /var/tmp
encryption:
  private-key: ~/.config/engram/keys/me.key
  password-env: MY_KEY_PASSWORD
`)
	preferences, err := LoadPreferencesFile(name, home)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"harness":                 "claude-code",
		"tmp-dir":                 filepath.Clean("/var/tmp"),
		"encryption.private-key":  filepath.Join(home, ".config", "engram", "keys", "me.key"),
		"encryption.password-env": "MY_KEY_PASSWORD",
	}
	for _, setting := range []Setting{preferences.Harness, preferences.TmpDir, preferences.EncryptionPrivateKey, preferences.EncryptionPasswordEnv} {
		if setting.Value != want[setting.Key] || setting.Source != SourceConfig {
			t.Errorf("%s = %#v, want %q from config.yaml", setting.Key, setting, want[setting.Key])
		}
	}
	if !preferences.Present {
		t.Error("present = false")
	}
}

func TestPreferencesAreStrict(t *testing.T) {
	for name, test := range map[string]struct {
		content string
		key     string
	}{
		"unknown top-level key":    {"version: 1\ntmpdir: /tmp\n", "tmpdir"},
		"unknown nested key":       {"version: 1\nencryption:\n  key: /k\n", "encryption.key"},
		"hook trust is not a key":  {"version: 1\nhooks:\n  trust: true\n", "hooks"},
		"sync is not a key":        {"version: 1\nsync:\n  grant: origin\n", "sync"},
		"remote is not a key":      {"version: 1\nremote: https://example.test/x.git\n", "remote"},
		"tokens are not a key":     {"version: 1\nhttps-token-env: TOKEN\n", "https-token-env"},
		"debug is not a key":       {"version: 1\ndebug: true\n", "debug"},
		"missing version":          {"harness: codex\n", "version"},
		"wrong version":            {"version: 2\n", "version"},
		"string version":           {"version: \"1\"\n", "version"},
		"duplicate key":            {"version: 1\nharness: codex\nharness: claude-code\n", "harness"},
		"empty harness":            {"version: 1\nharness: \"\"\n", "harness"},
		"relative tmp-dir":         {"version: 1\ntmp-dir: tmp\n", "tmp-dir"},
		"relative private key":     {"version: 1\nencryption:\n  private-key: keys/me.key\n", "encryption.private-key"},
		"reserved password env":    {"version: 1\nencryption:\n  password-env: ENGRAM_KEY_PASSWORD\n", "encryption.password-env"},
		"git password env":         {"version: 1\nencryption:\n  password-env: GIT_ASKPASS\n", "encryption.password-env"},
		"lowercase password env":   {"version: 1\nencryption:\n  password-env: key_password\n", "encryption.password-env"},
		"LC_ALL password env":      {"version: 1\nencryption:\n  password-env: LC_ALL\n", "encryption.password-env"},
		"encryption not a mapping": {"version: 1\nencryption: /k\n", "encryption"},
	} {
		_, err := LoadPreferencesFile(writePreferences(t, test.content), "/home/me")
		var typed *PreferenceError
		if !errors.Is(err, ErrPreferences) || !errors.As(err, &typed) || typed.Key != test.key || !strings.Contains(err.Error(), test.key) {
			t.Errorf("%s: err = %v, want a preference error naming %q", name, err, test.key)
		}
	}
	for name, content := range map[string]string{
		"not a mapping":  "- version: 1\n",
		"invalid YAML":   "version: [1\n",
		"two documents":  "version: 1\n---\nversion: 1\n",
		"empty document": "",
	} {
		if _, err := LoadPreferencesFile(writePreferences(t, content), "/home/me"); !errors.Is(err, ErrPreferences) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestValidatePasswordEnv(t *testing.T) {
	for _, name := range []string{"KEY_PASSWORD", "_X", "A1"} {
		if err := ValidatePasswordEnv(name); err != nil {
			t.Errorf("%s rejected: %v", name, err)
		}
	}
	for _, name := range []string{"", "1KEY", "key", "ENGRAM_KEY", "GIT_X", "LC_ALL", strings.Repeat("A", 129)} {
		if err := ValidatePasswordEnv(name); err == nil {
			t.Errorf("%q accepted", name)
		}
	}
}
