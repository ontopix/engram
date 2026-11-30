package testgitserver

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestServerRequiresBasicAuthenticationAndServesSmartHTTP(t *testing.T) {
	root := t.TempDir()
	bare := filepath.Join(root, "remote.git")
	git(t, "", nil, "init", "--bare", "--quiet", bare)
	server := Start(t, root, "fixture-user", "fixture-password")

	denied := exec.Command("git", "-c", "http.sslCAInfo="+server.CAFile, "ls-remote", server.URL+"/remote.git")
	denied.Env = environment()
	if output, err := denied.CombinedOutput(); err == nil {
		t.Fatalf("unauthenticated ls-remote succeeded: %s", output)
	}
	if server.Rejected() == 0 || server.Authorized() != 0 {
		t.Fatalf("rejected=%d authorized=%d", server.Rejected(), server.Authorized())
	}

	authenticated := strings.Replace(server.URL, "https://", "https://fixture-user:fixture-password@", 1) + "/remote.git"
	git(t, "", nil, "-c", "http.sslCAInfo="+server.CAFile, "ls-remote", authenticated)
	if server.Authorized() == 0 {
		t.Fatal("authenticated request was not observed")
	}
}

func git(t *testing.T, root string, input []byte, arguments ...string) string {
	t.Helper()
	if root != "" {
		arguments = append([]string{"-C", root}, arguments...)
	}
	command := exec.Command("git", arguments...)
	command.Env = environment()
	if input != nil {
		command.Stdin = strings.NewReader(string(input))
	}
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(arguments, " "), err, output)
	}
	return string(output)
}

func environment() []string {
	result := []string{}
	for _, item := range os.Environ() {
		name, _, _ := strings.Cut(item, "=")
		upper := strings.ToUpper(name)
		if strings.HasPrefix(upper, "GIT_") || strings.Contains(upper, "PROXY") {
			continue
		}
		result = append(result, item)
	}
	return append(result, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0", "NO_PROXY=*")
}
