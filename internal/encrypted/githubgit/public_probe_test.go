//go:build engram_proxy_probe

package githubgit

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

var allowPublicProbe = flag.Bool("engram-public-proxy-read", false, "authorize one credential-free GitHub discovery via the approved proxy")

// An explicitly built test binary can exercise a host's authorized route
// before provisioning secrets. Never resolve a credential or accept a target
// argument. Public Git has multiple refs, so inspect only its service framing.
func TestPublicGitHubProxyRoute(t *testing.T) {
	if !*allowPublicProbe {
		t.Skip("requires explicit authorization for a public HTTPS read")
	}
	proxy, err := selectedProxy("")
	if err != nil || proxy == nil {
		t.Fatal("proxy configuration missing or unsupported")
	}
	pool := httpsPool(proxy)
	defer pool.CloseIdleConnections()
	var status atomic.Int32
	pool.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, resp *http.Response) error {
		status.Store(int32(resp.StatusCode))
		return nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	const endpoint = "https://github.com/git/git.git/info/refs?service=git-upload-pack"
	const media = "application/x-git-upload-pack-advertisement"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		t.Fatal("cannot create request")
	}
	req.Header.Set("Accept", media)
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("User-Agent", "engram")
	resp, err := pool.RoundTrip(req)
	if err != nil {
		var badCert *tls.CertificateVerificationError
		switch code := status.Load(); {
		case code != 0 && code != 200:
			t.Fatalf("proxy refused CONNECT (HTTP %d)", code)
		case errors.As(err, &badCert) && code == 0:
			t.Fatal("proxy certificate verification failed")
		case errors.As(err, &badCert):
			t.Fatal("GitHub certificate verification failed")
		case code == 0:
			t.Fatal("proxy connection or CONNECT failed")
		default:
			t.Fatal("HTTPS exchange failed inside tunnel")
		}
	}
	defer resp.Body.Close()
	if status.Load() != 200 || resp.TLS == nil || len(resp.TLS.VerifiedChains) == 0 {
		t.Fatal("missing verified tunnel")
	}
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != media {
		t.Fatalf("unexpected Git discovery response (HTTP %d)", resp.StatusCode)
	}
	if line, err := packet(resp.Body); err != nil || line != "# service=git-upload-pack" {
		t.Fatal("unexpected Git service")
	}
	if flush, err := packet(resp.Body); err != nil || flush != "" {
		t.Fatal("invalid service preamble")
	}
	if ref, err := packet(resp.Body); err != nil || len(ref) < 46 || !validID(ref[:40]) || ref[40:46] != " HEAD\x00" {
		t.Fatal("missing advertised Git HEAD")
	}
	t.Log("verified CONNECT, TLS, public Git discovery and HEAD")
}
