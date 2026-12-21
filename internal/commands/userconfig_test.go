package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ontopix/engram/internal/cli"
	"github.com/ontopix/engram/internal/doctor"
	"github.com/ontopix/engram/internal/userconfig"
)

func userConfigApp(t *testing.T) (*cli.App, string) {
	t.Helper()
	configDir := filepath.Join(t.TempDir(), "config")
	t.Setenv(userconfig.ConfigDirEnv, configDir)
	t.Setenv(userconfig.DataDirEnv, filepath.Join(t.TempDir(), "data"))
	t.Setenv(userconfig.StateDirEnv, filepath.Join(t.TempDir(), "state"))
	for _, variable := range []string{"ENGRAM_TMPDIR", "ENGRAM_PRIVATE_KEY", "ENGRAM_PRIVATE_KEY_PASSWORD_ENV"} {
		t.Setenv(variable, "")
	}
	app := cli.NewApp()
	RegisterConfig(app)
	RegisterManagedReads(app)
	trustPath := filepath.Join(configDir, userconfig.TrustFileName)
	RegisterUserConfigAt(app, trustPath)
	return app, trustPath
}

func runUserApp(t *testing.T, app *cli.App, arguments ...string) wireEnvelope {
	t.Helper()
	arguments = append(arguments, "--format", "json")
	var stdout, stderr bytes.Buffer
	app.Run(context.Background(), arguments, &stdout, &stderr)
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q", stderr.String())
	}
	var envelope wireEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("decode %q: %v", stdout.String(), err)
	}
	return envelope
}

func TestConfigEncryptionSetShowUnset(t *testing.T) {
	app, trustPath := userConfigApp(t)
	store := managedFixture(t)
	key := filepath.Join(t.TempDir(), "me.key")

	shown := decodeObject(t, runApp(t, app, store, "config", "encryption", "show").Result)
	if shown["encryption"] != nil {
		t.Fatalf("initial show = %#v", shown)
	}
	set := runApp(t, app, store, "config", "encryption", "set", "--private-key", key, "--password-env", "MY_KEY_PASSWORD")
	assertEnvelope(t, set, "config.encryption.set", cli.OutcomeOK, 0)
	result := decodeObject(t, set.Result)
	setting := result["encryption"].(map[string]any)
	if result["changed"] != true || setting["private_key"] != key || setting["password_env"] != "MY_KEY_PASSWORD" || setting["source"] != "clone" {
		t.Fatalf("set = %#v", result)
	}
	shown = decodeObject(t, runApp(t, app, store, "config", "encryption", "show").Result)
	if shown["encryption"].(map[string]any)["private_key"] != key {
		t.Fatalf("show = %#v", shown)
	}
	content, err := os.ReadFile(trustPath)
	if err != nil || !bytes.Contains(content, []byte(`"private_key"`)) {
		t.Fatalf("trust.json = %s, %v", content, err)
	}
	bad := runApp(t, app, store, "config", "encryption", "set", "--private-key", key, "--password-env", "ENGRAM_SECRET")
	assertEnvelope(t, bad, "config.encryption.set", cli.OutcomeError, 2)
	if bad.Error == nil || bad.Error.Kind != cli.ErrorUsage {
		t.Fatalf("reserved variable = %#v", bad.Error)
	}
	unset := decodeObject(t, runApp(t, app, store, "config", "encryption", "unset").Result)
	if unset["changed"] != true {
		t.Fatalf("unset = %#v", unset)
	}

	// Without a per-clone key the user's config.yaml default is shown.
	preferences := "version: 1\nencryption:\n  private-key: /keys/user.key\n  password-env: USER_PASSWORD\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(trustPath), "config.yaml"), []byte(preferences), 0o600); err != nil {
		t.Fatal(err)
	}
	shown = decodeObject(t, runApp(t, app, store, "config", "encryption", "show").Result)
	user := shown["encryption"].(map[string]any)
	if user["source"] != "user" || user["private_key"] != filepath.Clean("/keys/user.key") || user["password_env"] != "USER_PASSWORD" {
		t.Fatalf("user default = %#v", shown)
	}
}

func TestConfigRevokeRemovesTheCloneEntry(t *testing.T) {
	app, trustPath := userConfigApp(t)
	store := managedFixture(t)
	assertEnvelope(t, runApp(t, app, store, "config", "encryption", "set", "--private-key", "/keys/k"), "config.encryption.set", cli.OutcomeOK, 0)
	revoked := decodeObject(t, runApp(t, app, store, "config", "revoke").Result)
	if revoked["changed"] != true || revoked["removed"] == nil {
		t.Fatalf("revoke = %#v", revoked)
	}
	again := decodeObject(t, runApp(t, app, store, "config", "revoke").Result)
	if again["changed"] != false || again["removed"] != nil {
		t.Fatalf("second revoke = %#v", again)
	}
	content, _ := os.ReadFile(trustPath)
	if bytes.Contains(content, []byte(store)) {
		t.Fatalf("entry survived: %s", content)
	}
}

func TestConfigPruneRemovesDeletedClones(t *testing.T) {
	app, _ := userConfigApp(t)
	kept := managedFixture(t)
	deleted := managedFixture(t)
	for _, store := range []string{kept, deleted} {
		assertEnvelope(t, runApp(t, app, store, "config", "encryption", "set", "--private-key", "/keys/k"), "config.encryption.set", cli.OutcomeOK, 0)
	}
	if err := os.RemoveAll(deleted); err != nil {
		t.Fatal(err)
	}
	dry := runUserApp(t, app, "config", "prune", "--dry-run")
	assertEnvelope(t, dry, "config.prune", cli.OutcomeOK, 0)
	result := decodeObject(t, dry.Result)
	if result["changed"] != false || len(result["removed"].([]any)) != 1 || result["kept"] != float64(1) {
		t.Fatalf("dry run = %#v", result)
	}
	result = decodeObject(t, runUserApp(t, app, "config", "prune").Result)
	if result["changed"] != true || len(result["removed"].([]any)) != 1 {
		t.Fatalf("prune = %#v", result)
	}
	if shown := decodeObject(t, runApp(t, app, kept, "config", "encryption", "show").Result); shown["encryption"] == nil {
		t.Fatal("prune removed a matching clone")
	}
	if forbidden := runApp(t, app, kept, "config", "prune"); forbidden.Error == nil || forbidden.Error.Kind != cli.ErrorUsage {
		t.Fatalf("prune with --store = %#v", forbidden.Error)
	}
}

func TestConfigShowUser(t *testing.T) {
	app, trustPath := userConfigApp(t)
	configDir := filepath.Dir(trustPath)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	preferences := "version: 1\nharness: codex\ntmp-dir: /var/tmp\n"
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(preferences), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENGRAM_TMPDIR", "/scratch")
	envelope := runUserApp(t, app, "config", "show", "--user")
	assertEnvelope(t, envelope, "config.show", cli.OutcomeOK, 0)
	result := decodeObject(t, envelope.Result)
	if result["config_dir"] != configDir {
		t.Fatalf("config_dir = %#v", result["config_dir"])
	}
	sources := map[string]string{}
	values := map[string]string{}
	for _, item := range result["preferences"].(map[string]any)["settings"].([]any) {
		setting := item.(map[string]any)
		sources[setting["key"].(string)] = setting["source"].(string)
		values[setting["key"].(string)] = setting["value"].(string)
	}
	if sources["harness"] != "config.yaml" || values["harness"] != "codex" || sources["tmp-dir"] != "environment" || values["tmp-dir"] != "/scratch" || sources["encryption.private-key"] != "default" {
		t.Fatalf("settings = %#v %#v", sources, values)
	}

	for _, content := range []string{"version: 1\nhooks:\n  trust: all\n", "version: 1\nharnes: codex\n"} {
		if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		failed := runUserApp(t, app, "config", "show", "--user")
		assertEnvelope(t, failed, "config.show", cli.OutcomeError, 2)
		if failed.Error == nil || failed.Error.Kind != cli.ErrorUsage || !strings.Contains(failed.Error.Message, "is not a known key") {
			t.Fatalf("unknown key = %#v", failed.Error)
		}
	}
	if conflict := runUserApp(t, app, "config", "show", "--user", "--project", configDir); conflict.Error == nil || conflict.Error.Kind != cli.ErrorUsage {
		t.Fatalf("--user with --project = %#v", conflict.Error)
	}
}

func TestConfigMigrateDryRunAndDoctorRows(t *testing.T) {
	app, trustPath := userConfigApp(t)
	configDir := filepath.Dir(trustPath)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(configDir, userconfig.LegacySyncGrantsFileName)
	if err := os.WriteFile(legacy, []byte(`{"version":1,"grants":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dry := decodeObject(t, runUserApp(t, app, "config", "migrate", "--dry-run").Result)
	if dry["dry_run"] != true || dry["needed"] != true {
		t.Fatalf("dry run = %#v", dry)
	}
	if _, err := os.Lstat(legacy); err != nil {
		t.Fatalf("dry run moved the legacy file: %v", err)
	}
	migrated := decodeObject(t, runUserApp(t, app, "config", "migrate").Result)
	if migrated["needed"] != true || len(migrated["renamed"].([]any)) != 1 {
		t.Fatalf("migrate = %#v", migrated)
	}
	rows := userConfigChecks(trustPath)
	if len(rows) != 2 || rows[0].Name != "config.trust" || rows[1].Name != "config.migration" || rows[1].Status != doctor.Warning || rows[1].Class != doctor.Heuristic {
		t.Fatalf("doctor rows = %#v", rows)
	}
	if err := os.WriteFile(trustPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows = userConfigChecks(trustPath)
	if rows[0].Status != doctor.Error {
		t.Fatalf("malformed trust.json row = %#v", rows[0])
	}
}

func TestSetupUsesTheUserHarnessPreference(t *testing.T) {
	_, trustPath := userConfigApp(t)
	configDir := filepath.Dir(trustPath)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("version: 1\nharness: codex\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	project := t.TempDir()
	app := cli.NewApp()
	RegisterSetup(app)
	envelope := runSetupAppJSON(t, app, "setup", "--project", project, "--dry-run", "--format", "json")
	assertEnvelope(t, envelope, "setup", cli.OutcomeOK, 0)
	if result := decodeObject(t, envelope.Result); result["harness"] != "codex" {
		t.Fatalf("setup harness = %#v", result["harness"])
	}
}
