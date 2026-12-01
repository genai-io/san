package web

import (
	"fmt"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"
)

const dialTimeout = 10 * time.Second

func isPublicIP(ip net.IP) bool {
	return ip.IsGlobalUnicast() && !ip.IsPrivate()
}

// Check the address actually dialed, not a separate DNS lookup that could race it.
var publicDialer = &net.Dialer{
	Timeout: dialTimeout,
	Control: func(_, address string, _ syscall.RawConn) error {
		host, _, _ := net.SplitHostPort(address)
		if !isPublicIP(net.ParseIP(host)) {
			return fmt.Errorf("blocked: request to private/internal address %s", host)
		}
		return nil
	},
}

type webFetchTransport struct {
	direct  *http.Transport
	proxied *http.Transport
}

func newWebFetchTransport() *webFetchTransport {
	return &webFetchTransport{
		direct: &http.Transport{DialContext: publicDialer.DialContext},
		proxied: &http.Transport{
			Proxy:       http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{Timeout: dialTimeout}).DialContext,
		},
	}
}

func (t *webFetchTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	proxy, err := t.proxied.Proxy(req)
	if err != nil {
		return nil, err
	}
	if proxy == nil {
		return t.direct.RoundTrip(req)
	}

	// The configured proxy may itself be local. Validate the requested target
	// separately on every hop; only the proxy can enforce the resolved IP policy
	// for a hostname that it resolves on our behalf.
	host := req.URL.Hostname()
	if !isPublicProxyTarget(host) {
		return nil, fmt.Errorf("blocked: request to private/internal address %s", host)
	}
	return t.proxied.RoundTrip(req)
}

func (t *webFetchTransport) CloseIdleConnections() {
	t.direct.CloseIdleConnections()
	t.proxied.CloseIdleConnections()
}

func isPublicProxyTarget(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if ip := net.ParseIP(host); ip != nil {
		return isPublicIP(ip)
	}
	// Reject bare names and legacy numeric IP spellings, which a proxy may
	// interpret differently from net.ParseIP.
	dot := strings.LastIndexByte(host, '.')
	if dot < 1 || dot == len(host)-1 || ('0' <= host[dot+1] && host[dot+1] <= '9') {
		return false
	}
	for _, suffix := range []string{"localhost", "localdomain", "local", "internal", "home.arpa"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return false
		}
	}
	return !strings.ContainsAny(host, ":%")
}
