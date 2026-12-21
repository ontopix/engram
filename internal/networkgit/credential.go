package networkgit

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Repository-network Git runs without global, system, or ambient credential
// configuration. An operator may opt in to exactly one HTTPS token by naming
// the environment variable that holds it. Git receives a host-scoped inline
// credential helper that names the variable, never its value, so the token
// stays out of argv, repository configuration, temporary files, and
// diagnostics. The variable reaches the helper through the inherited process
// environment, which already excludes every GIT_* and ENGRAM_* entry.
const (
	// TokenEnvVariable names the variable that holds the HTTPS token.
	// Unset or empty leaves every network operation unauthenticated.
	TokenEnvVariable = "ENGRAM_HTTPS_TOKEN_ENV"
	// UsernameEnvVariable optionally overrides DefaultUsername.
	UsernameEnvVariable = "ENGRAM_HTTPS_USERNAME"
	// DefaultUsername is the username GitHub accepts for token authentication.
	DefaultUsername = "x-access-token"

	redactedMarker = "[REDACTED]"
)

// Token variable names are uppercase POSIX-style names. Requiring uppercase
// also refuses a token pasted where its variable name belongs, because token
// formats carry lowercase characters; that refusal never echoes the input.
var tokenVariableName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)

// LookupFunc reads one environment variable.
type LookupFunc func(string) (string, bool)

// EnvironmentLookup reads from environment, or from the process environment
// when environment is nil, matching the nil-inherits convention of the network
// flows.
func EnvironmentLookup(environment []string) LookupFunc {
	if environment == nil {
		return os.LookupEnv
	}
	return func(name string) (string, bool) {
		value, found := "", false
		for _, item := range environment {
			key, candidate, ok := strings.Cut(item, "=")
			if ok && key == name {
				value, found = candidate, true
			}
		}
		return value, found
	}
}

// Credential is a resolved opt-in HTTPS credential for one repository host.
// A nil *Credential means no credential and is valid for every method.
type Credential struct {
	origin   string
	variable string
	username string
	secrets  []string
}

// ResolveCredential returns the opt-in credential for location. It returns
// nil without error when the opt-in is absent or location is not HTTPS. A
// configured opt-in whose variable is invalid, unset, or empty is an error
// naming the variable and never including its value.
func ResolveCredential(location string, lookup LookupFunc) (*Credential, error) {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	variable, _ := lookup(TokenEnvVariable)
	if variable == "" {
		return nil, nil
	}
	if !tokenVariableName.MatchString(variable) {
		return nil, fmt.Errorf("%s must name the environment variable that holds the token, using only uppercase letters, digits, and underscores", TokenEnvVariable)
	}
	if upper := strings.ToUpper(variable); strings.HasPrefix(upper, "GIT_") || strings.HasPrefix(upper, "ENGRAM_") || upper == "LC_ALL" {
		return nil, fmt.Errorf("%s names %s, which engram removes from Git's environment; use another variable name", TokenEnvVariable, variable)
	}
	if !strings.HasPrefix(location, "https://") {
		return nil, nil
	}
	parsed, err := url.Parse(location)
	if err != nil || parsed.Host == "" {
		return nil, errors.New("HTTPS credential requires a repository URL with a host")
	}
	if _, hasPassword := parsed.User.Password(); hasPassword {
		return nil, errors.New("HTTPS credential cannot be combined with a password in the repository URL")
	}
	token, present := lookup(variable)
	if !present || token == "" {
		return nil, fmt.Errorf("%s names %s, which is unset or empty", TokenEnvVariable, variable)
	}
	if strings.ContainsAny(token, "\x00\r\n") {
		return nil, fmt.Errorf("%s names %s, whose value contains a line break or NUL", TokenEnvVariable, variable)
	}
	username, _ := lookup(UsernameEnvVariable)
	if username == "" {
		username = DefaultUsername
	}
	if !validUsername(username) {
		return nil, fmt.Errorf("%s must be 1 to 256 characters without whitespace or control characters", UsernameEnvVariable)
	}
	return &Credential{
		origin:   "https://" + parsed.Host,
		variable: variable,
		username: username,
		secrets: []string{
			token,
			base64.StdEncoding.EncodeToString([]byte(username + ":" + token)),
		},
	}, nil
}

// ResolveCredentialIn resolves from environment under the nil-inherits rule.
func ResolveCredentialIn(location string, environment []string) (*Credential, error) {
	return ResolveCredential(location, EnvironmentLookup(environment))
}

func validUsername(value string) bool {
	if value == "" || !utf8.ValidString(value) || utf8.RuneCountInString(value) > 256 {
		return false
	}
	for _, character := range value {
		if unicode.IsControl(character) || unicode.IsSpace(character) {
			return false
		}
	}
	return true
}

// sshCommand is plain ssh that never prompts and detects a dead connection.
// BatchMode refuses passphrase, password, and host-key prompts, which would
// otherwise read the terminal directly and wait for input; GIT_TERMINAL_PROMPT
// does not reach ssh. The keepalive gives up after about a minute without a
// server response.
const sshCommand = "ssh -o BatchMode=yes -o ConnectTimeout=30 -o ServerAliveInterval=15 -o ServerAliveCountMax=4"

// HardeningConfig returns the -c options every repository-network Git process
// carries: no askpass program, no ambient credential helper, plain
// non-interactive ssh with a keepalive, an HTTP transfer that aborts after a
// minute below 1 KiB/s, and no ext:: transport.
func HardeningConfig() []string {
	return []string{
		"-c", "core.askPass=",
		"-c", "credential.helper=",
		"-c", "core.sshCommand=" + sshCommand,
		"-c", "http.lowSpeedLimit=1024",
		"-c", "http.lowSpeedTime=60",
		"-c", "protocol.ext.allow=never",
	}
}

// ConfigArgs returns the -c options that grant the credential to Git for the
// repository host only. They must precede the Git subcommand. The helper text
// names the token variable; the token value is never part of the result.
// Redirects are refused while a credential is active.
func (c *Credential) ConfigArgs() []string {
	if c == nil {
		return nil
	}
	scope := "credential." + c.origin
	return []string{
		"-c", "credential.helper=",
		"-c", scope + ".helper=" + helperScript(c.variable),
		"-c", scope + ".username=" + c.username,
		"-c", "http.followRedirects=false",
	}
}

// helperScript is Git's inline shell helper form. Git appends the action, so
// the function answers only "get" and ignores "store" and "erase".
func helperScript(variable string) string {
	return `!f() { test "$1" = get || return 0; printf 'password=%s\n' "$` + variable + `"; }; f`
}

// Variable reports the name of the variable that holds the token.
func (c *Credential) Variable() string {
	if c == nil {
		return ""
	}
	return c.variable
}

// Origin reports the only scheme and host the credential is offered to.
func (c *Credential) Origin() string {
	if c == nil {
		return ""
	}
	return c.origin
}

// BasicAuthorization is for direct Smart HTTP requests to the resolved
// origin only. Never log the returned header or put it in a process argument.
func (c *Credential) BasicAuthorization(origin string) (string, bool) {
	if c == nil || c.origin != origin || len(c.secrets) != 2 || strings.Contains(c.username, ":") {
		return "", false
	}
	return "Basic " + c.secrets[1], true
}

// Redact replaces every occurrence of the token, and of its basic
// authorization encoding, in Git output.
func (c *Credential) Redact(value []byte) []byte {
	if c == nil || len(value) == 0 {
		return value
	}
	for _, secret := range c.secrets {
		if secret != "" && bytes.Contains(value, []byte(secret)) {
			value = bytes.ReplaceAll(value, []byte(secret), []byte(redactedMarker))
		}
	}
	return value
}

// RedactString is Redact for strings.
func (c *Credential) RedactString(value string) string {
	if c == nil {
		return value
	}
	return string(c.Redact([]byte(value)))
}

// RedactError returns err unchanged when it does not mention the token and a
// redacted copy of its message otherwise.
func (c *Credential) RedactError(err error) error {
	if c == nil || err == nil {
		return err
	}
	message := err.Error()
	if redacted := c.RedactString(message); redacted != message {
		return errors.New(redacted)
	}
	return err
}
