package networkgit

import (
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// fakeToken is a fictitious value. No test uses a real credential.
const fakeToken = "fake_test_token_0123456789abcdef"

func lookupFrom(values map[string]string) LookupFunc {
	return func(name string) (string, bool) {
		value, ok := values[name]
		return value, ok
	}
}

func TestResolveCredentialWithoutOptInIsAbsent(t *testing.T) {
	for _, location := range []string{
		"https://github.com/owner/memory.git",
		"ssh://git@github.com/owner/memory.git",
		"git@github.com:owner/memory.git",
		"file:///srv/memory.git",
	} {
		for _, values := range []map[string]string{
			{},
			{"FAKE_MEMORY_TOKEN": fakeToken},
			{TokenEnvVariable: ""},
			{UsernameEnvVariable: "someone"},
		} {
			credential, err := ResolveCredential(location, lookupFrom(values))
			if err != nil || credential != nil {
				t.Fatalf("%s %v: credential=%v err=%v", location, values, credential, err)
			}
			if args := credential.ConfigArgs(); args != nil {
				t.Fatalf("absent credential produced arguments %q", args)
			}
			if got := credential.RedactString("unchanged"); got != "unchanged" {
				t.Fatalf("absent credential redacted %q", got)
			}
		}
	}
}

func TestResolveCredentialAppliesOnlyToHTTPS(t *testing.T) {
	values := map[string]string{TokenEnvVariable: "FAKE_MEMORY_TOKEN", "FAKE_MEMORY_TOKEN": fakeToken}
	for _, location := range []string{
		"ssh://git@github.com/owner/memory.git",
		"git@github.com:owner/memory.git",
		"file:///srv/memory.git",
	} {
		credential, err := ResolveCredential(location, lookupFrom(values))
		if err != nil || credential != nil {
			t.Fatalf("%s: credential=%v err=%v", location, credential, err)
		}
	}
}

func TestCredentialArgumentsAreHostScopedAndNeverCarryTheToken(t *testing.T) {
	values := map[string]string{TokenEnvVariable: "FAKE_MEMORY_TOKEN", "FAKE_MEMORY_TOKEN": fakeToken}
	credential, err := ResolveCredential("https://github.com/owner/memory.git", lookupFrom(values))
	if err != nil || credential == nil {
		t.Fatalf("credential=%v err=%v", credential, err)
	}
	if credential.Origin() != "https://github.com" || credential.Variable() != "FAKE_MEMORY_TOKEN" {
		t.Fatalf("origin=%q variable=%q", credential.Origin(), credential.Variable())
	}
	args := credential.ConfigArgs()
	want := []string{
		"-c", "credential.helper=",
		"-c", `credential.https://github.com.helper=!f() { test "$1" = get || return 0; printf 'password=%s\n' "$FAKE_MEMORY_TOKEN"; }; f`,
		"-c", "credential.https://github.com.username=x-access-token",
		"-c", "http.followRedirects=false",
	}
	if !slices.Equal(args, want) {
		t.Fatalf("arguments:\n got %q\nwant %q", args, want)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + fakeToken))
	for _, argument := range args {
		if strings.Contains(argument, fakeToken) || strings.Contains(argument, encoded) {
			t.Fatalf("argument carries the token: %q", argument)
		}
	}

	values[UsernameEnvVariable] = "fixture-user"
	custom, err := ResolveCredential("https://git.example.test:8443/memory.git", lookupFrom(values))
	if err != nil {
		t.Fatal(err)
	}
	if got := custom.ConfigArgs()[5]; got != "credential.https://git.example.test:8443.username=fixture-user" {
		t.Fatalf("custom username argument = %q", got)
	}
}

func TestResolveCredentialErrorsNameTheVariableButNeverTheValue(t *testing.T) {
	for _, test := range []struct {
		name   string
		values map[string]string
		want   string
	}{
		{"unset", map[string]string{TokenEnvVariable: "FAKE_MEMORY_TOKEN"}, "FAKE_MEMORY_TOKEN, which is unset or empty"},
		{"empty", map[string]string{TokenEnvVariable: "FAKE_MEMORY_TOKEN", "FAKE_MEMORY_TOKEN": ""}, "FAKE_MEMORY_TOKEN, which is unset or empty"},
		{"line break", map[string]string{TokenEnvVariable: "FAKE_MEMORY_TOKEN", "FAKE_MEMORY_TOKEN": fakeToken + "\nextra"}, "FAKE_MEMORY_TOKEN, whose value contains a line break or NUL"},
		{"stripped git prefix", map[string]string{TokenEnvVariable: "GIT_TOKEN", "GIT_TOKEN": fakeToken}, "GIT_TOKEN, which engram removes"},
		{"stripped engram prefix", map[string]string{TokenEnvVariable: "ENGRAM_TOKEN", "ENGRAM_TOKEN": fakeToken}, "ENGRAM_TOKEN, which engram removes"},
		{"bad username", map[string]string{TokenEnvVariable: "FAKE_MEMORY_TOKEN", "FAKE_MEMORY_TOKEN": fakeToken, UsernameEnvVariable: "two words"}, UsernameEnvVariable},
	} {
		t.Run(test.name, func(t *testing.T) {
			credential, err := ResolveCredential("https://github.com/owner/memory.git", lookupFrom(test.values))
			if err == nil || credential != nil {
				t.Fatalf("credential=%v err=%v", credential, err)
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error %q does not contain %q", err, test.want)
			}
			if strings.Contains(err.Error(), fakeToken) {
				t.Fatalf("error leaks the token: %q", err)
			}
		})
	}
}

func TestResolveCredentialRefusesInjectionAndTokenAsVariableWithoutEcho(t *testing.T) {
	for _, variable := range []string{
		`FAKE;touch /tmp/pwned`,
		`FAKE"$(id)"`,
		"fake_memory_token",
		"github_pat_11FAKEFAKEFAKE0123456789_fakefakefakefake",
		"ghp_FakeFakeFake0123456789",
		"1FAKE",
	} {
		credential, err := ResolveCredential("https://github.com/owner/memory.git", lookupFrom(map[string]string{TokenEnvVariable: variable}))
		if err == nil || credential != nil {
			t.Fatalf("%q: credential=%v err=%v", variable, credential, err)
		}
		if strings.Contains(err.Error(), variable) {
			t.Fatalf("invalid variable name was echoed: %q", err)
		}
	}
}

func TestResolveCredentialRefusesPasswordInURL(t *testing.T) {
	values := map[string]string{TokenEnvVariable: "FAKE_MEMORY_TOKEN", "FAKE_MEMORY_TOKEN": fakeToken}
	_, err := ResolveCredential("https://user:secret-in-url@github.com/owner/memory.git", lookupFrom(values))
	if err == nil || strings.Contains(err.Error(), "secret-in-url") {
		t.Fatalf("err = %v", err)
	}
}

func TestRedactRemovesTokenAndBasicEncoding(t *testing.T) {
	values := map[string]string{TokenEnvVariable: "FAKE_MEMORY_TOKEN", "FAKE_MEMORY_TOKEN": fakeToken}
	credential, err := ResolveCredential("https://github.com/owner/memory.git", lookupFrom(values))
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + fakeToken))
	input := "fatal: token " + fakeToken + " and Authorization: Basic " + encoded + " twice " + fakeToken
	got := credential.RedactString(input)
	if strings.Contains(got, fakeToken) || strings.Contains(got, encoded) {
		t.Fatalf("redacted output leaks: %q", got)
	}
	if want := "fatal: token [REDACTED] and Authorization: Basic [REDACTED] twice [REDACTED]"; got != want {
		t.Fatalf("redacted = %q, want %q", got, want)
	}
	wrapped := credential.RedactError(errors.New("git failed: " + fakeToken))
	if strings.Contains(wrapped.Error(), fakeToken) {
		t.Fatalf("redacted error leaks: %q", wrapped)
	}
	plain := errors.New("no secret here")
	if credential.RedactError(plain) != plain {
		t.Fatal("RedactError replaced an error without the token")
	}
}

func TestEnvironmentLookupUsesLastAssignment(t *testing.T) {
	lookup := EnvironmentLookup([]string{"A=1", "B", "A=2"})
	if value, ok := lookup("A"); !ok || value != "2" {
		t.Fatalf("A = %q %t", value, ok)
	}
	if _, ok := lookup("B"); ok {
		t.Fatal("malformed entry was found")
	}
}

// TestGitOffersTheTokenOnlyToTheRepositoryHost drives the real Git
// credential machinery with the exact -c options and an isolated environment.
func TestGitOffersTheTokenOnlyToTheRepositoryHost(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("system Git is unavailable")
	}
	values := map[string]string{TokenEnvVariable: "FAKE_MEMORY_TOKEN", "FAKE_MEMORY_TOKEN": fakeToken}
	credential, err := ResolveCredential("https://github.com/owner/memory.git", lookupFrom(values))
	if err != nil {
		t.Fatal(err)
	}
	environment := []string{"FAKE_MEMORY_TOKEN=" + fakeToken}
	for _, item := range os.Environ() {
		name, _, _ := strings.Cut(item, "=")
		upper := strings.ToUpper(name)
		if strings.HasPrefix(upper, "GIT_") || strings.HasPrefix(upper, "ENGRAM_") || upper == "SSH_ASKPASS" {
			continue
		}
		environment = append(environment, item)
	}
	environment = append(environment, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0")
	fill := func(request string) (string, error) {
		arguments := append(HardeningConfig(), credential.ConfigArgs()...)
		arguments = append(arguments, "credential", "fill")
		command := exec.Command(git, arguments...)
		command.Env = environment
		command.Stdin = strings.NewReader(request)
		output, err := command.CombinedOutput()
		return string(output), err
	}

	output, err := fill("protocol=https\nhost=github.com\npath=owner/memory.git\n\n")
	if err != nil {
		t.Fatalf("fill for the repository host: %v\n%s", err, output)
	}
	if !strings.Contains(output, "username=x-access-token\n") || !strings.Contains(output, "password="+fakeToken+"\n") {
		t.Fatalf("fill for the repository host did not return the credential:\n%s", credential.RedactString(output))
	}
	for _, request := range []string{
		"protocol=https\nhost=evil.example\n\n",
		"protocol=http\nhost=github.com\n\n",
		"protocol=https\nhost=github.com.evil.example\n\n",
		"protocol=https\nhost=github.com:8443\n\n",
	} {
		output, err := fill(request)
		if err == nil || strings.Contains(output, fakeToken) {
			t.Fatalf("credential offered outside its host for %q:\n%s", request, credential.RedactString(output))
		}
	}
}

func TestBasicAuthorizationIsOriginBound(t *testing.T) {
	c, err := ResolveCredential("https://github.com/x/y.git", lookupFrom(map[string]string{
		TokenEnvVariable: "SYNTHETIC", "SYNTHETIC": "password", UsernameEnvVariable: "user",
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, origin := range []string{"", "http://github.com", "https://github.com:443", "https://github.com.example", "https://github.com/"} {
		if header, ok := c.BasicAuthorization(origin); ok || header != "" {
			t.Fatal("credential offered to a different origin")
		}
	}
	header, ok := c.BasicAuthorization("https://github.com")
	if !ok || header != "Basic dXNlcjpwYXNzd29yZA==" || c.RedactString(header) != "Basic [REDACTED]" {
		t.Fatal("unexpected authorization format or redaction")
	}
}
