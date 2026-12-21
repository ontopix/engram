package userconfig

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

const maxPreferencesBytes = 64 << 10

// ErrPreferences identifies an invalid config.yaml. Commands report it as a
// usage error naming the file and the key.
var ErrPreferences = errors.New("invalid config.yaml")

// PreferenceError names the key of config.yaml that is wrong.
type PreferenceError struct {
	Path string
	Key  string
	Err  error
}

func (e *PreferenceError) Error() string {
	if e.Key == "" {
		return fmt.Sprintf("%s: %v", e.Path, e.Err)
	}
	return fmt.Sprintf("%s: key %q: %v", e.Path, e.Key, e.Err)
}

func (e *PreferenceError) Unwrap() []error { return []error{ErrPreferences, e.Err} }

// Source values of a Setting.
const (
	SourceDefault     = "default"
	SourceConfig      = "config.yaml"
	SourceEnvironment = "environment"
	// SourceClone and SourceUser are the sources DefaultEncryption reports:
	// the clone's entry in trust.json, or config.yaml.
	SourceClone = "clone"
	SourceUser  = "user"
)

// Setting is one preference with where it came from. Source is
// SourceConfig when config.yaml sets it and SourceDefault otherwise. Key is
// the config.yaml key.
type Setting struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Source string `json:"source"`
	// Variable names the environment variable when Source is
	// SourceEnvironment.
	Variable string `json:"variable,omitempty"`
}

// Set reports whether a value is present.
func (s Setting) Set() bool { return s.Value != "" }

// Preferences is config.yaml. None of its keys can grant authority: hook
// trust, synchronization, remotes, credentials and tokens are not keys.
type Preferences struct {
	// Path is the config.yaml path; Present reports whether it exists.
	Path                  string  `json:"path"`
	Present               bool    `json:"present"`
	Harness               Setting `json:"harness"`
	TmpDir                Setting `json:"tmp_dir"`
	EncryptionPrivateKey  Setting `json:"encryption_private_key"`
	EncryptionPasswordEnv Setting `json:"encryption_password_env"`
}

// LoadPreferences reads ConfigDir()/config.yaml. An absent file means
// built-in defaults. Unknown keys, a missing or wrong version and invalid
// values are errors wrapping ErrPreferences.
func LoadPreferences() (Preferences, error) {
	name, err := PreferencesPath()
	if err != nil {
		return Preferences{}, err
	}
	home, _ := os.UserHomeDir()
	return LoadPreferencesFile(name, home)
}

// LoadPreferencesFile reads the preferences at name, expanding a leading ~
// in path values with home.
func LoadPreferencesFile(name, home string) (Preferences, error) {
	preferences := Preferences{
		Path:                  name,
		Harness:               Setting{Key: "harness", Source: SourceDefault},
		TmpDir:                Setting{Key: "tmp-dir", Source: SourceDefault},
		EncryptionPrivateKey:  Setting{Key: "encryption.private-key", Source: SourceDefault},
		EncryptionPasswordEnv: Setting{Key: "encryption.password-env", Source: SourceDefault},
	}
	content, err := readSmallFile(name, maxPreferencesBytes)
	if errors.Is(err, os.ErrNotExist) {
		return preferences, nil
	}
	if err != nil {
		return Preferences{}, &PreferenceError{Path: name, Err: err}
	}
	preferences.Present = true
	fail := func(key, format string, arguments ...any) error {
		return &PreferenceError{Path: name, Key: key, Err: fmt.Errorf(format, arguments...)}
	}
	var root yaml.Node
	decoder := yaml.NewDecoder(bytes.NewReader(content))
	if err := decoder.Decode(&root); err != nil {
		return Preferences{}, &PreferenceError{Path: name, Err: fmt.Errorf("not valid YAML: %v", err)}
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err == nil {
		return Preferences{}, &PreferenceError{Path: name, Err: errors.New("must contain exactly one YAML document")}
	}
	if root.Kind != yaml.DocumentNode || len(root.Content) != 1 || root.Content[0].Kind != yaml.MappingNode {
		return Preferences{}, &PreferenceError{Path: name, Err: errors.New("must be a mapping")}
	}
	top, err := mappingEntries(root.Content[0], "", fail)
	if err != nil {
		return Preferences{}, err
	}
	versionNode, present := top["version"]
	if !present {
		return Preferences{}, fail("version", "is required and must be 1")
	}
	if versionNode.Kind != yaml.ScalarNode || versionNode.ShortTag() != "!!int" || versionNode.Value != "1" {
		return Preferences{}, fail("version", "must be 1")
	}
	for key, node := range top {
		switch key {
		case "version":
		case "harness":
			value, err := scalarString(node, key, fail)
			if err != nil {
				return Preferences{}, err
			}
			preferences.Harness = Setting{Key: key, Value: value, Source: SourceConfig}
		case "tmp-dir":
			value, err := absolutePath(node, key, home, fail)
			if err != nil {
				return Preferences{}, err
			}
			preferences.TmpDir = Setting{Key: key, Value: value, Source: SourceConfig}
		case "encryption":
			if node.Kind != yaml.MappingNode {
				return Preferences{}, fail(key, "must be a mapping")
			}
			nested, err := mappingEntries(node, key+".", fail)
			if err != nil {
				return Preferences{}, err
			}
			for nestedKey, nestedNode := range nested {
				full := key + "." + nestedKey
				switch nestedKey {
				case "private-key":
					value, err := absolutePath(nestedNode, full, home, fail)
					if err != nil {
						return Preferences{}, err
					}
					preferences.EncryptionPrivateKey = Setting{Key: full, Value: value, Source: SourceConfig}
				case "password-env":
					value, err := scalarString(nestedNode, full, fail)
					if err != nil {
						return Preferences{}, err
					}
					if err := ValidatePasswordEnv(value); err != nil {
						return Preferences{}, fail(full, "%v", err)
					}
					preferences.EncryptionPasswordEnv = Setting{Key: full, Value: value, Source: SourceConfig}
				default:
					return Preferences{}, fail(full, "is not a known key")
				}
			}
		default:
			return Preferences{}, fail(key, "is not a known key")
		}
	}
	return preferences, nil
}

func mappingEntries(node *yaml.Node, prefix string, fail func(string, string, ...any) error) (map[string]*yaml.Node, error) {
	entries := make(map[string]*yaml.Node, len(node.Content)/2)
	for index := 0; index+1 < len(node.Content); index += 2 {
		keyNode, valueNode := node.Content[index], node.Content[index+1]
		if keyNode.Kind != yaml.ScalarNode || keyNode.ShortTag() != "!!str" {
			return nil, fail(prefix+keyNode.Value, "keys must be strings")
		}
		key := keyNode.Value
		if _, duplicate := entries[key]; duplicate {
			return nil, fail(prefix+key, "appears more than once")
		}
		if valueNode.Kind == yaml.AliasNode || valueNode.Anchor != "" {
			return nil, fail(prefix+key, "must not use YAML anchors or aliases")
		}
		entries[key] = valueNode
	}
	return entries, nil
}

func scalarString(node *yaml.Node, key string, fail func(string, string, ...any) error) (string, error) {
	if node.Kind != yaml.ScalarNode || node.ShortTag() != "!!str" || node.Value == "" {
		return "", fail(key, "must be a non-empty string")
	}
	if strings.ContainsAny(node.Value, "\x00\r\n") {
		return "", fail(key, "must be a single line")
	}
	return node.Value, nil
}

func absolutePath(node *yaml.Node, key, home string, fail func(string, string, ...any) error) (string, error) {
	value, err := scalarString(node, key, fail)
	if err != nil {
		return "", err
	}
	expanded, err := ExpandHome(value, home)
	if err != nil {
		return "", fail(key, "%v", err)
	}
	if !filepath.IsAbs(expanded) {
		return "", fail(key, "must be an absolute path or start with ~/")
	}
	return filepath.Clean(expanded), nil
}

// ExpandHome replaces a leading "~" or "~/" with home. Other users' homes
// ("~name") are not expanded.
func ExpandHome(value, home string) (string, error) {
	if value != "~" && !strings.HasPrefix(value, "~/") && !strings.HasPrefix(value, "~"+string(filepath.Separator)) {
		return value, nil
	}
	if home == "" || !filepath.IsAbs(home) {
		return "", errors.New("cannot expand ~ without an absolute home directory")
	}
	if value == "~" {
		return home, nil
	}
	return filepath.Join(home, value[2:]), nil
}

var passwordEnvName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)

// ValidatePasswordEnv checks the name of the variable that holds a key
// password, with the rules of ENGRAM_HTTPS_TOKEN_ENV: uppercase letters,
// digits and underscores, not starting with a digit, at most 128
// characters, and not a variable Engram removes from Git's environment
// (ENGRAM_*, GIT_*, LC_ALL).
func ValidatePasswordEnv(name string) error {
	if !passwordEnvName.MatchString(name) {
		return fmt.Errorf("password variable %q must use only uppercase letters, digits and underscores, and must not start with a digit", name)
	}
	if strings.HasPrefix(name, "GIT_") || strings.HasPrefix(name, "ENGRAM_") || name == "LC_ALL" {
		return fmt.Errorf("password variable %q is reserved; use a name that does not start with ENGRAM_ or GIT_ and is not LC_ALL", name)
	}
	return nil
}
