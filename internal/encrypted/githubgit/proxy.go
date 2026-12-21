package githubgit

import (
	"errors"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// A proxy is a separate, per-command routing decision. Keep it outside
// the signed destination, the repository and the encrypted checkpoint.
const proxyEnv = "ENGRAM_HTTPS_PROXY_ENV"

// ErrProxyConfig intentionally omits both the variable name and its value.
var ErrProxyConfig = errors.New("invalid GitHub HTTPS proxy configuration")

var (
	proxyName = regexp.MustCompile("^[A-Za-z_][A-Za-z_0-9]{0,127}$")
	hostLabel = regexp.MustCompile("^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$")
)

func selectedProxy(tokenName string) (*url.URL, error) {
	name, configured := os.LookupEnv(proxyEnv)
	if !configured {
		return nil, nil
	}
	upper := strings.ToUpper(name)
	if !proxyName.MatchString(name) || upper == tokenName || strings.HasPrefix(upper, "GIT_") ||
		strings.HasPrefix(upper, "ENGRAM_") {
		return nil, ErrProxyConfig
	}
	// Reject alternate interpretations of the authority, including URL
	// credentials, escaped separators, empty ports and IPv6 zone IDs.
	raw := os.Getenv(name)
	if len(raw) > 512 || strings.ContainsAny(raw, "@%?#") ||
		!strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		return nil, ErrProxyConfig
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Host == "" || strings.HasSuffix(u.Host, ":") ||
		u.Path != "" && u.Path != "/" || !validProxyHost(u) {
		return nil, ErrProxyConfig
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 || port[0] == '0' {
			return nil, ErrProxyConfig
		}
	}
	return u, nil
}

func validProxyHost(u *url.URL) bool {
	host := u.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Is6() == strings.HasPrefix(u.Host, "[")
	}
	if len(host) > 253 || strings.HasPrefix(u.Host, "[") || strings.Trim(host, "0123456789.") == "" {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if !hostLabel.MatchString(label) {
			return false
		}
	}
	return true
}
