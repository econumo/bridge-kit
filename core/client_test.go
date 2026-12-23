package core

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHostList(t *testing.T) {
	l := hostList{"api.bank.example", "*.shop.example"}
	for host, want := range map[string]bool{
		"api.bank.example": true, "API.bank.example.": true, "bank.example": false, "x.api.bank.example": false, "evilapi.bank.example": false,
		"a.shop.example": true, "a.b.shop.example": true, "shop.example": false, "evilshop.example": false, "api.bank.example.evil.example": false, "": false,
	} {
		if l.allows(host) != want {
			t.Errorf("%s: %v", host, !want)
		}
	}
}

func TestPublicAddress(t *testing.T) {
	for address, want := range map[string]bool{
		"93.184.216.34:443": true, "[2606:2800:220:1::1]:443": true, "127.0.0.1:443": false, "10.0.0.1:443": false, "192.168.1.1:443": false,
		"169.254.169.254:80": false, "100.64.0.1:443": false, "0.0.0.0:443": false, "[::1]:443": false, "[fd00::1]:443": false, "[fe80::1]:443": false,
		"[::ffff:127.0.0.1]:443": false, "[::ffff:100.64.0.1]:443": false, "nonsense": false,
	} {
		if publicAddress(address) != want {
			t.Errorf("%s: %v", address, !want)
		}
	}
}

// testClient is newClient with every connection sent to the test server.
func testClient(t *testing.T, server *httptest.Server, hosts ...string) *http.Client {
	c := newClient(hosts)
	g := c.Transport.(guardedTransport)
	next := g.next.(*http.Transport)
	next.TLSClientConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	next.TLSClientConfig.ServerName = "example.com"
	next.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
	}
	return c
}

func TestClientReachesOnlyListedHosts(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	var hits atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if to := r.URL.Query().Get("to"); to != "" {
			http.Redirect(w, r, to, http.StatusTemporaryRedirect)
		}
	}))
	defer server.Close()
	c := testClient(t, server, "bank.example")
	for address, want := range map[string]int32{
		"https://bank.example/": 1, "https://bank.example/?to=https://bank.example/x": 2, "https://bank.example/?to=https://evil.example/": 1,
		"https://bank.example/?to=http://bank.example/": 1, "https://evil.example/": 0, "http://bank.example/": 0, "https://bank.example:8443/": 0, "https://127.0.0.1/": 0,
	} {
		hits.Store(0)
		resp, err := c.Get(address)
		if err == nil {
			resp.Body.Close()
		}
		allowed := address == "https://bank.example/" || strings.HasSuffix(address, "bank.example/x")
		if hits.Load() != want || (err == nil) != allowed || (err != nil && !errors.Is(err, errHost)) {
			t.Errorf("%s: %d requests, %v", address, hits.Load(), err)
		}
	}
	if resp, err := testClient(t, server).Get("https://bank.example/"); err == nil {
		resp.Body.Close()
		t.Error("no hosts must mean no network")
	}
}

func TestClientRefusesPrivateAddresses(t *testing.T) {
	c := newClient([]string{"localhost"})
	c.Timeout = 5 * time.Second
	resp, err := c.Get("https://localhost/")
	if err == nil {
		resp.Body.Close()
	}
	if !errors.Is(err, errAddress) {
		t.Fatal(err)
	}
}

func TestClientDoesNotRepeatARequest(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) > 1 {
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		}
	}))
	defer server.Close()
	c := testClient(t, server, "bank.example")
	for range 2 { // the first would leave a connection to reuse
		resp, err := c.Get("https://bank.example/")
		if err == nil {
			resp.Body.Close()
		}
	}
	if hits.Load() != 2 {
		t.Fatalf("%d requests for 2", hits.Load())
	}
}
