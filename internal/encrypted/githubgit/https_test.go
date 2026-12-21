//go:build (darwin && arm64) || (linux && (amd64 || arm64))

package githubgit

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/networkgit"
	"github.com/ontopix/engram/internal/testgitserver"
)

const (
	webURL     = "https://github.com/synthetic-owner/outer.git"
	tokenName  = "EXAMPLE_TEST_TOKEN"
	tokenValue = "synthetic-only"
)

func httpsHandle(t *testing.T, create bool) *transport {
	t.Helper()
	t.Setenv(proxyEnv, "")
	if err := os.Unsetenv(proxyEnv); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	return openHTTPSHandle(t, create, false)
}

func openHTTPSHandle(t *testing.T, create, proxied bool) *transport {
	t.Helper()
	t.Setenv("SSH_AUTH_SOCK", "")
	t.Setenv(networkgit.TokenEnvVariable, tokenName)
	t.Setenv(networkgit.UsernameEnvVariable, "")
	t.Setenv(tokenName, tokenValue)
	tr, closeHandle, err := OpenOperation(t.Context(), webURL, binding(), create)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeHandle)
	h := tr.(*transport)
	if h.web == nil || h.command != nil || h.begin != nil || (h.web.pool.Proxy != nil) != proxied || h.web.pool.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("unexpected HTTPS setup")
	}
	return h
}

// Only the test can route github.com to a TLS fixture. Keep verification
// enabled and trust only the fixture's test certificate.
func loopback(t *testing.T, tr *transport, host string, roots *x509.CertPool) {
	t.Helper()
	tr.web.pool.TLSClientConfig.RootCAs = roots
	tr.web.pool.TLSClientConfig.ServerName = "127.0.0.1"
	tr.web.pool.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "github.com:443" {
			t.Errorf("unexpected dial destination %q", addr)
			return nil, outergit.ErrInvalid
		}
		return (&net.Dialer{}).DialContext(ctx, network, host)
	}
}

func httpsServer(t *testing.T) (remote, *testgitserver.Server, *x509.CertPool) {
	t.Helper()
	root := t.TempDir()
	r := remote(filepath.Join(root, "synthetic-owner", "outer.git"))
	if err := os.MkdirAll(string(r), 0700); err != nil {
		t.Fatal(err)
	}
	r.git(t, nil, "init", "--quiet", "--bare", "--template=", "--object-format=sha1", "--initial-branch=main", ".")
	s := testgitserver.Start(t, root, networkgit.DefaultUsername, tokenValue)
	cert, err := os.ReadFile(s.CAFile)
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(cert) {
		t.Fatal("test CA", err)
	}
	return r, s, roots
}

func httpsFixture(t *testing.T) (*transport, remote, *testgitserver.Server) {
	t.Helper()
	r, s, roots := httpsServer(t)
	tr := httpsHandle(t, true)
	loopback(t, tr, s.Host, roots)
	return tr, r, s
}

func scopedData(name string) outergit.Envelope {
	return envelope(outergit.Data, outergit.ScopedProfile+"\n"+name)
}

func TestHTTPSInteroperatesWithSSHService(t *testing.T) {
	ctx := t.Context()
	tr, r, server := httpsFixture(t)
	web, ssh := client(tr), client(r.transport(false))
	// The handle must keep the original credential throughout one operation.
	t.Setenv(tokenName, "replacement")
	ev, first, err := web.PublishScoped(ctx, nil, scopedData("first"), allow)
	if err != nil || !ev.ExactReadback || !ev.Local.CASAttempted {
		t.Fatal("HTTPS creation", err)
	}
	base, err := ssh.ObserveScoped(ctx, first.Tip(), nil)
	if err != nil || base.Tip() != first.Tip() {
		t.Fatal("SSH clone", err)
	}
	count := server.Authorized()
	got, err := web.ObserveScoped(ctx, first.Tip(), first)
	if err != nil || got != first || server.Authorized() != count+1 {
		t.Fatal("unchanged HTTPS tip must only cost one discovery", err)
	}
	_, second, err := ssh.PublishScoped(ctx, base, scopedData("second"), allow)
	if err != nil {
		t.Fatal("SSH update", err)
	}
	count = server.Authorized()
	ev, _, err = web.PublishScoped(ctx, first, scopedData("stale"), func(context.Context, outergit.Update) error {
		t.Fatal("stale parent reached authorization")
		return nil
	})
	if !errors.Is(err, outergit.ErrMoved) || ev.Local.CASAttempted || server.Authorized() != count+1 {
		t.Fatal("stale HTTPS publication", err)
	}
	got, err = web.ObserveScoped(ctx, first.Tip(), first)
	if err != nil || got.Tip() != second.Tip() {
		t.Fatal("incremental HTTPS pull", err)
	}
	ev, third, err := web.PublishScoped(ctx, got, scopedData("third"), allow)
	if err != nil || !ev.ExactReadback || ev.Expected != second.Tip() {
		t.Fatal("incremental HTTPS push", err)
	}
	got, err = ssh.ObserveScoped(ctx, second.Tip(), second)
	if err != nil || got.Tip() != third.Tip() || len(got.Entries()) != 3 || server.Rejected() != 0 {
		t.Fatal("SSH pull", err)
	}
	r.git(t, nil, "repack", "-adf")
	q := outergit.Page{Tip: third.Tip(), Cursor: third.Tip(), Depth: 2}
	if raw, err := tr.ScopedPage(ctx, binding(), q); err != nil || len(raw) == 0 {
		t.Fatal("first HTTPS page", err)
	}
	q.Cursor, q.Offset, q.Shallow = first.Tip(), 2, second.Tip()
	if raw, err := tr.ScopedPage(ctx, binding(), q); err != nil || len(raw) == 0 {
		t.Fatal("second HTTPS page", err)
	}
	tr.web.close()
	if _, err := tr.Advertise(ctx, binding()); !errors.Is(err, outergit.ErrChanged) {
		t.Fatal("closed credential used", err)
	}
}

func TestHTTPSConcurrentUpdateAfterDiscovery(t *testing.T) {
	ctx := t.Context()
	tr, r, server := httpsFixture(t)
	web, ssh := client(tr), client(r.transport(false))
	_, base, err := web.PublishScoped(ctx, nil, scopedData("first"), allow)
	if err != nil {
		t.Fatal(err)
	}
	count := server.Authorized()
	var winner *outergit.ScopedBase
	ev, _, err := web.PublishScoped(ctx, base, scopedData("loser"), func(ctx context.Context, _ outergit.Update) error {
		var err error
		_, winner, err = ssh.PublishScoped(ctx, base, scopedData("winner"), allow)
		return err
	})
	if winner == nil || !errors.Is(err, outergit.ErrUncertain) || !ev.Local.CASAttempted || ev.ExactReadback || server.Authorized() != count+2 {
		t.Fatal("expected one GET and a single failed CAS", server.Authorized()-count, err)
	}
	got, err := web.ObserveScoped(ctx, base.Tip(), base)
	if err != nil || got.Tip() != winner.Tip() {
		t.Fatal("concurrent update lost", err)
	}
}

func TestHTTPSStrictDestinationAndCredential(t *testing.T) {
	if name, ok := CanonicalRemote(webURL); !ok || name != testURL || !validBinding(webURL, binding()) {
		t.Fatal("HTTPS identity differs from SSH")
	}
	for _, location := range []string{
		"http://github.com/x/y.git", "https://github.com:443/x/y.git", "https://github.com./x/y.git",
		"https://username@github.com/x/y.git", "https://username:secret@github.com/x/y.git",
		"https://github.com.evil/x/y.git", "https://github.com//x/y.git", "https://github.com/a--b/y.git",
		"https://github.com/a/b/../other.git", "https://github.com/x/%79.git", webURL + "/", webURL + "?x", webURL + "#y", webURL + "\n",
	} {
		if _, ok := CanonicalRemote(location); ok {
			t.Errorf("accepted %q", location)
		}
	}
	wrong := binding()
	wrong.Destination = sha256.Sum256([]byte(webURL))
	if validBinding(webURL, wrong) || validBinding("https://github.com/synthetic-owner/other.git", binding()) {
		t.Fatal("changed the signed destination")
	}
	t.Setenv("GITHUB_TOKEN", tokenValue)
	for _, tc := range [][3]string{{"", "", ""}, {tokenName, "", ""}, {tokenName, "oops\n", ""}, {tokenName, tokenValue, "user:other"}, {"GIT_ASKPASS", tokenValue, ""}} {
		t.Setenv(networkgit.TokenEnvVariable, tc[0])
		t.Setenv(tokenName, tc[1])
		t.Setenv(networkgit.UsernameEnvVariable, tc[2])
		if tr, done, err := OpenOperation(t.Context(), webURL, binding(), false); tr != nil || done != nil || err != outergit.ErrUnavailable {
			t.Fatal("invalid configuration succeeded or disclosed detail")
		}
	}
}

func scriptedHTTPS(t *testing.T, handler http.HandlerFunc) *transport {
	t.Helper()
	s := httptest.NewTLSServer(handler)
	t.Cleanup(s.Close)
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	tr := httpsHandle(t, true)
	loopback(t, tr, strings.TrimPrefix(s.URL, "https://"), roots)
	return tr
}

func TestHTTPSRefusesUnexpectedReplies(t *testing.T) {
	const advert = "application/x-git-upload-pack-advertisement"
	service := pkt("# service=git-upload-pack") + "0000"
	good := service + pkt(strings.Repeat("a", 40)+" refs/heads/main\x00ofs-delta no-progress") + "0000"
	for _, tc := range []struct {
		name, body, mime, encoding string
		code                       int
	}{
		{"redirect", good, advert, "", 307},
		{"authentication", tokenValue, advert, "", 401},
		{"wrong MIME", good, "text/plain", "", 200},
		{"encoded", good, advert, "gzip", 200},
		{"wrong service", strings.Replace(good, "upload", "receive", 1), advert, "", 200},
		{"missing flush", strings.Replace(good, "0000", "", 1), advert, "", 200},
		{"extra payload", good + "0000", advert, "", 200},
		{"oversize", service + "ffff", advert, "", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			tr := scriptedHTTPS(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "GET" || r.URL.RequestURI() != "/synthetic-owner/outer.git/info/refs?service=git-upload-pack" ||
					r.Host != "github.com" || r.Header.Get("Accept") != advert || r.Header.Get("Cache-Control") != "no-cache" {
					t.Error("unexpected discovery")
				}
				w.Header().Set("Content-Type", tc.mime)
				if tc.encoding != "" {
					w.Header().Set("Content-Encoding", tc.encoding)
				}
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(tc.code)
				io.WriteString(w, tc.body)
			})
			if _, err := tr.Advertise(t.Context(), binding()); err == nil || strings.Contains(err.Error(), tokenValue) || calls.Load() != 1 {
				t.Fatal("bad discovery succeeded, leaked, or retried")
			}
		})
	}
}

func TestHTTPSLostAcknowledgment(t *testing.T) {
	var posts atomic.Int32
	old, next := strings.Repeat("a", 40), strings.Repeat("b", 40)
	tr := scriptedHTTPS(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			w.Header().Set("Content-Type", "application/x-git-receive-pack-advertisement")
			io.WriteString(w, pkt("# service=git-receive-pack")+"0000"+pkt(old+" refs/heads/main\x00report-status")+"0000")
			return
		}
		posts.Add(1)
		raw, err := io.ReadAll(r.Body)
		if r.Method != "POST" || r.URL.RequestURI() != "/synthetic-owner/outer.git/git-receive-pack" || err != nil ||
			string(raw) != pkt(old+" "+next+" refs/heads/main\x00 report-status")+"0000PACK" ||
			r.Header.Get("Content-Type") != "application/x-git-receive-pack-request" || r.ContentLength != int64(len(raw)) {
			t.Error("unexpected publication")
		}
		w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
		io.WriteString(w, pkt("unpack ok"))
	})
	p := publication{update: outergit.Update{Binding: binding(), Expected: old, Tip: next}, pack: []byte("PACK")}
	if err := tr.writeRemote(t.Context(), &p); err != outergit.ErrUncertain || posts.Load() != 1 || !p.attempted {
		t.Fatal("attempt with truncated status was lost or replayed", err)
	}
}

func TestHTTPSChecksTLSBeforeCredentials(t *testing.T) {
	var seen atomic.Int32
	tr := scriptedHTTPS(t, func(w http.ResponseWriter, r *http.Request) {
		seen.Add(1)
	})
	tr.web.pool.TLSClientConfig.RootCAs = x509.NewCertPool()
	if _, err := tr.Advertise(t.Context(), binding()); err != outergit.ErrUnavailable || seen.Load() != 0 {
		t.Fatal("untrusted certificate accepted or request sent")
	}
}

func TestHTTPSCompleteDiscoveryBeforeRelease(t *testing.T) {
	old := strings.Repeat("a", 40)
	next := strings.Repeat("b", 40)
	var calls atomic.Int32
	tr := scriptedHTTPS(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/x-git-receive-pack-advertisement")
		io.WriteString(w, pkt("# service=git-receive-pack")+"0000"+pkt(old+" refs/heads/main\x00report-status")+"0000surplus")
	})
	p := publication{update: outergit.Update{Binding: binding(), Expected: old, Tip: next}, release: func(context.Context) ([]byte, error) {
		t.Fatal("released pack before validating advertisement EOF")
		return nil, outergit.ErrBlocked
	}}
	if err := tr.writeRemote(t.Context(), &p); err == nil || p.attempted || calls.Load() != 1 {
		t.Fatal("invalid advertisement allowed a POST")
	}
}

func TestHTTPSCancelledDuringDiscovery(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tr := scriptedHTTPS(t, func(w http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	})
	if _, err := tr.Advertise(ctx, binding()); !errors.Is(err, context.Canceled) {
		t.Fatal("discovery did not honor cancellation", err)
	}
}

func TestHTTPSRefusesPublicationRedirect(t *testing.T) {
	var posts atomic.Int32
	old := strings.Repeat("a", 40)
	tr := scriptedHTTPS(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			w.Header().Set("Content-Type", "application/x-git-receive-pack-advertisement")
			io.WriteString(w, pkt("# service=git-receive-pack")+"0000"+pkt(old+" refs/heads/main\x00report-status")+"0000")
			return
		}
		posts.Add(1)
		w.Header().Set("Location", "/moved")
		w.WriteHeader(http.StatusTemporaryRedirect)
	})
	p := publication{update: outergit.Update{Binding: binding(), Expected: old, Tip: strings.Repeat("b", 40)}, pack: []byte("PACK")}
	if err := tr.writeRemote(t.Context(), &p); err == nil || !p.attempted || posts.Load() != 1 {
		t.Fatal("redirected publication lost or replayed")
	}
}
