package core

import (
	"context"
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

func (l hostList) allows(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return slices.ContainsFunc(l, func(allowed string) bool {
		if domain, ok := strings.CutPrefix(allowed, "*"); ok {
			return len(host) > len(domain) && strings.HasSuffix(host, domain)
		}
		return host == allowed
	})
}

func (l hostList) check(u *url.URL) error {
	if u.Scheme != "https" || (u.Port() != "" && u.Port() != "443") || !l.allows(u.Hostname()) {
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
func NewClient(hosts ...string) *http.Client {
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
			TLSHandshakeTimeout:    10 * time.Second,
			MaxResponseHeaderBytes: 1 << 20,
		}},
	}
}
