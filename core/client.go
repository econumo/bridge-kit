package core

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"
)

var (
	errHost    = errors.New("host not allowed")
	errAddress = errors.New("address not allowed")
)

type hostList []string

func (l hostList) allows(host string) bool { return l.allowsPort(host, "443") }

func (l hostList) allowsPort(host, port string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return slices.ContainsFunc(l, func(allowed string) bool {
		allowed, wanted, named := strings.Cut(allowed, ":")
		if !named {
			wanted = "443"
		}
		if port != wanted {
			return false
		}
		if domain, ok := strings.CutPrefix(allowed, "*"); ok {
			return len(host) > len(domain) && strings.HasSuffix(host, domain)
		}
		return host == allowed
	})
}

func (l hostList) check(u *url.URL) error {
	if u.Scheme != "https" || !l.allowsPort(u.Hostname(), cmp.Or(u.Port(), "443")) {
		return errHost
	}
	return nil
}

type guardedTransport struct {
	hosts hostList
	next  http.RoundTripper
}

// RoundTrip also sees every redirect, so none leaves the listed hosts.
func (t guardedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := t.hosts.check(r.URL); err != nil {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, err
	}
	return t.next.RoundTrip(r)
}

var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")

func publicAddress(address string) bool {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return false
	}
	ip := ap.Addr().Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !carrierNAT.Contains(ip)
}

// NewClient reaches only the hosts, as in Service.Hosts, for SearchBanks: Run has
// Call.HTTP. It has no environment proxy. It opens a connection per request,
// because Go silently repeats some requests when a reused connection breaks,
// and a repeated request may send a second code.
func NewClient(hosts ...string) *http.Client { return newClient(nil, hosts...) }

// rootPool has the public roots and those in text. Without text it is nil, which means the public ones.
func rootPool(text []byte) (*x509.CertPool, error) {
	if len(text) == 0 {
		return nil, nil
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		return nil, err
	}
	if !pool.AppendCertsFromPEM(text) {
		return nil, mistake("Roots has no certificate")
	}
	return pool, nil
}

func newClient(roots *x509.CertPool, hosts ...string) *http.Client {
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		// Checked when connecting, after the name was resolved.
		ControlContext: func(_ context.Context, _, address string, _ syscall.RawConn) error {
			if !publicAddress(address) {
				return errAddress
			}
			return nil
		},
	}
	return &http.Client{
		Timeout: time.Minute,
		Transport: guardedTransport{hosts: hosts, next: &http.Transport{
			Proxy:                  nil,
			DialContext:            dialer.DialContext,
			DisableKeepAlives:      true,
			TLSClientConfig:        &tls.Config{RootCAs: roots},
			TLSHandshakeTimeout:    10 * time.Second,
			MaxResponseHeaderBytes: 1 << 20,
		}},
	}
}
