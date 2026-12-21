package gitenv

import (
	"slices"
	"testing"
)

func TestLocalExcludesEveryNamedCredential(t *testing.T) {
	environment := []string{
		"TOKEN_A=synthetic", "HOME=/home/test", "ENGRAM_HTTPS_TOKEN_ENV=TOKEN_B",
		"git_trace=1", "PATH=/usr/bin", "engram_https_token_env=TOKEN_A",
		"ENGRAM_HTTPS_USERNAME=test", "token_b=synthetic", "OTHER=keep",
		"https_proxy=http://example.invalid", "ENGRAM_HTTPS_PROXY_ENV=https_proxy",
	}
	original := slices.Clone(environment)
	if got := Local(environment); !slices.Equal(got, []string{"HOME=/home/test", "PATH=/usr/bin", "OTHER=keep"}) ||
		!slices.Equal(environment, original) || Local(nil) == nil {
		t.Fatal("unexpected local Git environment")
	}
}
