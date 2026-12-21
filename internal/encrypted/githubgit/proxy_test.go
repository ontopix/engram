//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package githubgit

import (
	"context"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/networkgit"
)

func TestHTTPSProxyConfiguration(t *testing.T) {
	t.Setenv(networkgit.TokenEnvVariable, tokenName)
	t.Setenv(tokenName, tokenValue)
	t.Setenv(networkgit.UsernameEnvVariable, "")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("https_proxy", "http://proxy.invalid:3128")
	t.Setenv("MISSING_PROXY_FIXTURE", "")
	if err := os.Unsetenv("MISSING_PROXY_FIXTURE"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "GIT_PROXY", "ENGRAM_PROXY", tokenName, "not-a-name", "http://proxy.invalid:3128", "MISSING_PROXY_FIXTURE"} {
		t.Setenv(proxyEnv, name)
		if tr, done, err := OpenOperation(t.Context(), webURL, binding(), false); err != ErrProxyConfig || tr != nil || done != nil {
			t.Fatal("accepted invalid or missing proxy grant")
		}
	}
	t.Setenv(proxyEnv, "https_proxy")
	for _, raw := range []string{
		"", "proxy.invalid:3128", "socks5://proxy.invalid", "http:///proxy.invalid", "http://",
		"https://user:secret@proxy.invalid", "https://@proxy.invalid", "https://proxy.invalid/path",
		"http://proxy.invalid?", "http://proxy.invalid/#", "http://proxy.invalid:0", "http://proxy.invalid:",
		"http://proxy.invalid:65536", "http://proxy.invalid:08", "https://proxy.invalid:xx", "http://proxy.invalid\n",
		"http://[::1%25zone]:88", "http://::1", "http://[proxy.invalid]", "http://x..y", "http://-test",
		"http://a%2fb.invalid", "http://127.1", "https://proxy.invalid\\other", "http://" + strings.Repeat("x", 64) + ".invalid",
	} {
		t.Setenv("https_proxy", raw)
		if tr, err := Open(t.Context(), webURL, binding(), false); err != ErrProxyConfig || tr != nil {
			t.Fatal("invalid proxy accepted or configuration leaked")
		}
	}
	for _, raw := range []string{"http://proxy.invalid:3128", "https://PROXY.internal/", "http://127.0.0.1:80", "https://[::1]:443", "http://proxy"} {
		t.Setenv("https_proxy", raw)
		proxy, err := selectedProxy(tokenName)
		if err != nil || proxy == nil || proxy.String() != raw {
			t.Fatal("valid proxy rejected")
		}
	}
}

// A test tunnel connects only to the loopback Git backend named by the
// fixture. The client must send github.com:443 to the proxy as a hostname.
func proxyFixture(t *testing.T, backend string, tlsProxy bool, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodConnect || r.Host != "github.com:443" || r.RequestURI != "github.com:443" ||
			r.Header.Get("Authorization") != "" || r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("unexpected CONNECT destination, method or credentials")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if backend == "" {
			http.Error(w, "private proxy detail", http.StatusProxyAuthRequired)
			return
		}
		up, err := net.DialTimeout("tcp", backend, 5*time.Second)
		if err != nil {
			t.Error("test Git unavailable")
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer up.Close()
		down, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error("could not open test tunnel")
			return
		}
		defer down.Close()
		down.SetDeadline(time.Now().Add(60 * time.Second))
		up.SetDeadline(time.Now().Add(60 * time.Second))
		if _, err := io.WriteString(down, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			io.Copy(up, rw.Reader)
			up.Close()
		}()
		io.Copy(down, up)
		down.Close()
		<-done
	})
	var server *httptest.Server
	if tlsProxy {
		server = httptest.NewTLSServer(handler)
	} else {
		server = httptest.NewServer(handler)
	}
	t.Cleanup(server.Close)
	return server
}

func proxiedHandle(t *testing.T, server *httptest.Server, roots *x509.CertPool, create bool) *transport {
	t.Helper()
	t.Setenv(proxyEnv, "HTTPS_PROXY")
	t.Setenv("HTTPS_PROXY", server.URL)
	t.Setenv("NO_PROXY", "github.com")
	tr := openHTTPSHandle(t, create, true)
	// Changing the selection after Open cannot redirect this operation.
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	host := server.Listener.Addr().String()
	loopHost, _, err := net.SplitHostPort(host)
	if err != nil {
		t.Fatal(err)
	}
	tr.web.pool.TLSClientConfig.RootCAs = roots
	tr.web.pool.TLSClientConfig.ServerName = loopHost
	tr.web.pool.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != host {
			t.Error("client attempted a direct GitHub dial or a different proxy")
			return nil, outergit.ErrBlocked
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	return tr
}

func TestHTTPSProxyScopedRoundTrip(t *testing.T) {
	for _, scheme := range []string{"http", "https"} {
		t.Run(scheme, func(t *testing.T) {
			_, origin, roots := httpsServer(t)
			var calls atomic.Int32
			proxy := proxyFixture(t, origin.Host, scheme == "https", &calls)
			if scheme == "https" {
				roots.AddCert(proxy.Certificate())
			}
			a := client(proxiedHandle(t, proxy, roots, true))
			b := client(proxiedHandle(t, proxy, roots, false))
			// Exercise the controller's workspace across acquisition, preparation,
			// dispatch and read-back, including when the system temp root is absent.
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			ctx, err := outergit.WithScratch(t.Context(), root)
			if err != nil {
				t.Fatal(err)
			}
			ev, first, err := a.PublishScoped(ctx, nil, scopedData("genesis"), allow)
			if err != nil || !ev.ExactReadback || !ev.Local.CASAttempted {
				t.Fatal("proxied creation", err)
			}
			cloned, err := b.ObserveScoped(ctx, first.Tip(), nil)
			if err != nil || cloned.Tip() != first.Tip() {
				t.Fatal("proxied clone", err)
			}
			ev, second, err := b.PublishScoped(ctx, cloned, scopedData("change"), allow)
			if err != nil || !ev.ExactReadback || ev.Expected != first.Tip() {
				t.Fatal("proxied update", err)
			}
			ev, _, err = a.PublishScoped(ctx, first, scopedData("stale"), func(context.Context, outergit.Update) error {
				t.Fatal("stale proxy write reached authorization")
				return nil
			})
			if err == nil || ev.Local.CASAttempted {
				t.Fatal("stale proxy write dispatched")
			}
			got, err := a.ObserveScoped(ctx, first.Tip(), first)
			if err != nil || got.Tip() != second.Tip() || len(got.Entries()) != 2 || calls.Load() < 2 || origin.Authorized() == 0 || origin.Rejected() != 0 {
				t.Fatal("proxied incremental read", err)
			}
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
				t.Fatal("pack workspace not released", err)
			}
		})
	}
}

func TestHTTPSProxyFailureStopsBeforeRelease(t *testing.T) {
	for _, mode := range []string{"refused", "untrusted-proxy", "untrusted-origin"} {
		t.Run(mode, func(t *testing.T) {
			_, origin, _ := httpsServer(t)
			var calls atomic.Int32
			backend := ""
			if mode == "untrusted-origin" {
				backend = origin.Host
			}
			proxy := proxyFixture(t, backend, mode == "untrusted-proxy", &calls)
			tr := proxiedHandle(t, proxy, x509.NewCertPool(), false)
			p := publication{update: outergit.Update{Binding: binding(), Expected: strings.Repeat("a", 40), Tip: strings.Repeat("b", 40)}, release: func(context.Context) ([]byte, error) {
				t.Fatal("released bytes after proxy or TLS failure")
				return nil, outergit.ErrBlocked
			}}
			want := int32(1)
			if mode == "untrusted-proxy" {
				want = 0
			}
			if err := tr.writeRemote(t.Context(), &p); err != outergit.ErrUnavailable || p.attempted || calls.Load() != want || origin.Authorized() != 0 || origin.Rejected() != 0 {
				t.Fatal("proxy failure disclosed details, retried or reached Git")
			}
		})
	}
}
