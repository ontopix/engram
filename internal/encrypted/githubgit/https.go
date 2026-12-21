package githubgit

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ontopix/engram/internal/encrypted/outergit"
	"github.com/ontopix/engram/internal/networkgit"
)

// Each handle owns its credential and connections. No ambient HTTP
// transport, proxy discovery, Git helper, URL rewrite, redirect or cookie jar.
type smartHTTP struct {
	mu         sync.Mutex
	url        string
	credential *networkgit.Credential
	pool       *http.Transport
}

func newHTTPS(url string) (*smartHTTP, error) {
	// open has already checked the complete URL and destination binding.
	cred, err := networkgit.ResolveCredential(url, nil)
	if err != nil || gitPath() == "" {
		return nil, outergit.ErrUnavailable
	}
	if _, ok := cred.BasicAuthorization("https://github.com"); !ok {
		return nil, outergit.ErrUnavailable
	}
	proxy, err := selectedProxy(cred.Variable())
	if err != nil {
		return nil, err
	}
	return &smartHTTP{url: url, credential: cred, pool: httpsPool(proxy)}, nil
}

func httpsPool(proxy *url.URL) *http.Transport {
	// Keep HTTP/1.1 framing, a bounded header and the system TLS verifier.
	// Only OpenOperation opts into connection reuse, within its lifetime.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	pool := &http.Transport{
		Protocols:              protocols,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		DisableCompression:     true,
		DisableKeepAlives:      true,
		IdleConnTimeout:        15 * time.Second,
		TLSHandshakeTimeout:    15 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
	}
	if proxy != nil {
		// All requests target HTTPS. net/http asks the selected proxy
		// for a tunnel to github.com:443, then verifies GitHub's TLS
		// inside it. Request headers are never CONNECT headers.
		pool.Proxy = http.ProxyURL(proxy)
	}
	return pool
}

func (h *smartHTTP) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.credential = nil
	h.pool.CloseIdleConnections()
}

func (t *transport) httpExchange(ctx context.Context, verb string, writing bool, prepare plan) error {
	h := t.web
	if !h.mu.TryLock() {
		return outergit.ErrBlocked
	}
	defer h.mu.Unlock()
	if h.credential == nil {
		return outergit.ErrChanged
	}
	service := "git-" + verb
	var ad listing
	err := h.rpc(ctx, service, gitRequest{}, func(r io.Reader) error {
		if line, err := packet(r); err != nil || line != "# service="+service {
			return outergit.ErrInvalid
		}
		if flush, err := packet(r); err != nil || flush != "" {
			return outergit.ErrInvalid
		}
		var err error
		ad, err = t.discover(r, writing)
		return err
	})
	if err != nil {
		return err
	}
	// Release a candidate only after a complete, validated advertisement
	// including EOF. A stale parent or unchanged tip needs no POST.
	req, err := prepare(ctx, ad)
	if err != nil || req.header == "" {
		return err
	}
	return h.rpc(ctx, service, req, req.receive)
}

func (h *smartHTTP) rpc(ctx context.Context, service string, req gitRequest, receive func(io.Reader) error) error {
	method, path := http.MethodGet, "/info/refs?service="+service
	mime := "application/x-" + service
	want := mime + "-advertisement"
	var body io.Reader
	length := len(req.header)
	if req.header != "" {
		method, path, want = http.MethodPost, "/"+service, mime+"-result"
		var pack []byte
		if req.update != nil {
			pack = req.update.pack
		}
		// A fixed-length, non-rewindable POST. Never replay a publication
		// when the peer might already have received the original.
		body = io.MultiReader(strings.NewReader(req.header), bytes.NewReader(pack))
		length += len(pack)
	}
	request, err := http.NewRequestWithContext(ctx, method, h.url+path, body)
	if err != nil || request.URL.User != nil || request.Host != "github.com" {
		return outergit.ErrInvalid
	}
	auth, ok := h.credential.BasicAuthorization(request.URL.Scheme + "://" + request.URL.Host)
	if !ok {
		return outergit.ErrUnavailable
	}
	request.Header.Set("Authorization", auth)
	request.Header.Set("Accept", want)
	request.Header.Set("Accept-Encoding", "identity")
	request.Header.Set("Cache-Control", "no-cache")
	request.Header.Set("User-Agent", "engram")
	if method == http.MethodPost {
		request.Header.Set("Content-Type", mime+"-request")
		request.ContentLength = int64(length)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if req.update != nil {
		req.update.attempted = true
	}
	// RoundTrip performs one RPC without following redirects. Neither
	// transport errors, response headers nor remote messages escape.
	response, err := h.pool.RoundTrip(request)
	if err != nil {
		return failure(ctx, outergit.ErrUnavailable)
	}
	defer response.Body.Close()
	types := response.Header.Values("Content-Type")
	if response.StatusCode != http.StatusOK || len(types) != 1 || types[0] != want ||
		len(response.Header.Values("Content-Encoding")) != 0 || response.Uncompressed {
		return outergit.ErrUnavailable
	}
	if err := receive(response.Body); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	if err := endOfReply(response.Body, req.update != nil); err != nil {
		return failure(ctx, outergit.ErrUnavailable)
	}
	return ctx.Err()
}
