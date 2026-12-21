package optemp

import (
	"reflect"
	"testing"
)

func TestRedact(t *testing.T) {
	got := Redact([]string{"HOME=/Users/x", "ENGRAM_HTTPS_TOKEN=ghp_secret", "BROKEN", "EMPTY="})
	want := []string{"HOME=<redacted>", "ENGRAM_HTTPS_TOKEN=<redacted>", "<redacted>", "EMPTY=<redacted>"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Redact = %v", got)
	}
}

func TestRedactArgs(t *testing.T) {
	got := RedactArgs([]string{
		"git", "-c", "http.https://example.com/.extraHeader=Authorization: Bearer abc",
		"-c", "core.askPass=", "fetch", "https://user:pw@example.com/repo.git", "ssh://git@host/x", "a=b",
	})
	want := []string{
		"git", "-c", "http.https://example.com/.extraHeader=<redacted>",
		"-c", "core.askPass=", "fetch", "https://<redacted>@example.com/repo.git", "ssh://<redacted>@host/x", "a=b",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("RedactArgs =\n%q\nwant\n%q", got, want)
	}
}

func TestIsStagingSibling(t *testing.T) {
	for path, want := range map[string]bool{
		"/d/.key.engram-123456":   true,
		"/d/.engram-export-abc":   true,
		"/d/.engram-review-abc":   true,
		"/d/.engram-review-":      false,
		"/d/key.engram-123":       false,
		"/d/.engram-":             false,
		"/d/precious":             false,
		"/d/.hidden":              false,
		"/d/.x.engram-":           false,
		"/d/..engram-1":           false,
		"/d/.destination.engram-": false,
	} {
		if got := IsStagingSibling(path); got != want {
			t.Errorf("IsStagingSibling(%q) = %v, want %v", path, got, want)
		}
	}
}
