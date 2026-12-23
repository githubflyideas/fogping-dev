package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func httpTarget(t *testing.T, srv *httptest.Server, opts map[string]any) TargetCfg {
	t.Helper()
	host, ps, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ := strconv.Atoi(ps)
	tg := TargetCfg{Type: typeHTTP, Host: host, Port: port, Options: opts}
	if err := normalizeTarget(&tg); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	return tg
}

func httpRoundOf(t *testing.T, tg TargetCfg) Round {
	t.Helper()
	r, err := httpRound(context.Background(), tg, 3, time.Millisecond, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestHTTPMeasuresAndCountsLoss(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bad":
			w.WriteHeader(500)
		case "/moved":
			http.Redirect(w, r, "/ok", http.StatusMovedPermanently)
		default:
			w.WriteHeader(204)
		}
	}))
	defer srv.Close()

	if r := httpRoundOf(t, httpTarget(t, srv, map[string]any{"scheme": "http", "path": "/ok"})); r.R != 3 || len(r.MS) != 3 {
		t.Fatalf("healthy: %+v", r)
	}
	// A 500 is "the server answered but is broken": every probe is lost.
	if r := httpRoundOf(t, httpTarget(t, srv, map[string]any{"scheme": "http", "path": "/bad"})); r.R != 0 || r.S != 3 || r.E != "" {
		t.Fatalf("500 must be loss, not an error: %+v", r)
	}
	if r := httpRoundOf(t, httpTarget(t, srv, map[string]any{"scheme": "http", "path": "/bad", "expect_status": 500})); r.R != 3 {
		t.Fatalf("expect_status 500: %+v", r)
	}
	// Redirects: the 301 itself is the answer unless asked to follow.
	if r := httpRoundOf(t, httpTarget(t, srv, map[string]any{"scheme": "http", "path": "/moved", "expect_status": 301})); r.R != 3 {
		t.Fatalf("301 as the answer: %+v", r)
	}
	if r := httpRoundOf(t, httpTarget(t, srv, map[string]any{"scheme": "http", "path": "/moved", "follow_redirects": true})); r.R != 3 {
		t.Fatalf("followed: %+v", r)
	}
}

func TestHTTPCertificatesAreVerified(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	// The test server's certificate is not trusted: accepting it would report a
	// site healthy that every browser refuses.
	if r := httpRoundOf(t, httpTarget(t, srv, nil)); r.R != 0 {
		t.Fatalf("an untrusted certificate was accepted: %+v", r)
	}
}

func TestHTTPInputIsJudgedStrictly(t *testing.T) {
	for name, tg := range map[string]TargetCfg{
		"hostile host":    {Type: typeHTTP, Host: "good.example/@evil.example", Port: 443},
		"host with ?":     {Type: typeHTTP, Host: "a?b", Port: 443},
		"port too big":    {Type: typeHTTP, Host: "example.org", Port: 70000},
		"path no slash":   {Type: typeHTTP, Host: "example.org", Port: 443, Options: map[string]any{"path": "nope"}},
		"bad scheme":      {Type: typeHTTP, Host: "example.org", Port: 443, Options: map[string]any{"scheme": "ftp"}},
		"bad host_header": {Type: typeHTTP, Host: "example.org", Port: 443, Options: map[string]any{"host_header": "a b"}},
		"path with space": {Type: typeHTTP, Host: "example.org", Port: 443, Options: map[string]any{"path": "/a b"}},
		"path with #":     {Type: typeHTTP, Host: "example.org", Port: 443, Options: map[string]any{"path": "/a#b"}},
		"unknown option":  {Type: typeHTTP, Host: "example.org", Port: 443, Options: map[string]any{"verify": false}},
	} {
		tg := tg
		if err := normalizeTarget(&tg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestHTTPURLIsBuiltSafely(t *testing.T) {
	tg := TargetCfg{Type: typeHTTP, Host: "example.org", Port: 8443, Options: map[string]any{"path": "/p?a=b"}}
	if err := normalizeTarget(&tg); err != nil {
		t.Fatal(err)
	}
	if got := httpURL(tg); got != "https://example.org:8443/p?a=b" {
		t.Fatalf("url = %q", got)
	}
	tg = TargetCfg{Type: typeHTTP, Host: "2001:db8::1", Port: 80, Options: map[string]any{"scheme": "http"}}
	normalizeTarget(&tg)
	if got := httpURL(tg); got != "http://[2001:db8::1]:80/" {
		t.Fatalf("ipv6 url = %q", got)
	}
}

func TestHTTPStopsWithTheTarget(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer slow.Close()
	tg := httpTarget(t, slow, map[string]any{"scheme": "http"})
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	t0 := time.Now()
	if _, err := httpRound(ctx, tg, 3, time.Millisecond, time.Minute); err == nil || time.Since(t0) > 3*time.Second {
		t.Fatalf("not stopped: %v after %v", err, time.Since(t0))
	}
}

// A name that does not resolve is a round that could not be measured, not loss.
func TestHTTPUnresolvableNameIsAProbeErrorNotLoss(t *testing.T) {
	tg := TargetCfg{Type: typeHTTP, Host: "no-such-host.invalid", Port: 80, Options: map[string]any{"scheme": "http"}}
	if err := normalizeTarget(&tg); err != nil {
		t.Fatal(err)
	}
	if _, err := httpRound(context.Background(), tg, 2, time.Millisecond, time.Second); err == nil {
		t.Fatal("an unresolvable name was reported as loss")
	}
}

func newTestTLSCert(t *testing.T, dnsNames []string, ips []net.IP) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "fogping-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     dnsNames,
		IPAddresses:  ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, leaf
}

func TestHTTPHostHeaderSetsTLSSNI(t *testing.T) {
	vhostCert, vhostLeaf := newTestTLSCert(t, []string{"vhost.example"}, nil)
	destCert, destLeaf := newTestTLSCert(t, nil, []net.IP{net.ParseIP("127.0.0.1")})
	pool := x509.NewCertPool()
	pool.AddCert(vhostLeaf)
	pool.AddCert(destLeaf)

	var gotRedirectHost string
	dest := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRedirectHost = r.Host
		w.WriteHeader(204)
	}))
	dest.TLS = &tls.Config{Certificates: []tls.Certificate{destCert}}
	dest.StartTLS()
	defer dest.Close()

	var gotSNI, gotHost string
	vhost := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil {
			gotSNI = r.TLS.ServerName
		}
		gotHost = r.Host
		if r.URL.Path == "/redir" {
			http.Redirect(w, r, dest.URL+"/final", http.StatusFound)
			return
		}
		w.WriteHeader(204)
	}))
	vhost.TLS = &tls.Config{Certificates: []tls.Certificate{vhostCert}}
	vhost.StartTLS()
	defer vhost.Close()

	// Probing by IP with host_header must send SNI and verify the cert for vhost.example.
	tg := httpTarget(t, vhost, map[string]any{"scheme": "https", "host_header": "vhost.example"})
	tr := httpTransport(tg, 2*time.Second)
	tr.TLSClientConfig.RootCAs = pool
	client := &http.Client{Timeout: 2 * time.Second, Transport: tr}
	if _, ok, certExp, _, err := httpOnce(context.Background(), client, tg, httpURL(tg), 0); !ok || err != nil || certExp == 0 {
		t.Fatalf("virtual-hosted HTTPS probe failed: ok=%v err=%v certExp=%d", ok, err, certExp)
	}
	if gotSNI != "vhost.example" || gotHost != "vhost.example" {
		t.Fatalf("SNI=%q Host=%q, want vhost.example", gotSNI, gotHost)
	}

	// Without host_header, the vhost-only cert must still fail verification against 127.0.0.1.
	tgNoHost := httpTarget(t, vhost, map[string]any{"scheme": "https"})
	trNoHost := httpTransport(tgNoHost, 2*time.Second)
	trNoHost.TLSClientConfig.RootCAs = pool
	clientNoHost := &http.Client{Timeout: 2 * time.Second, Transport: trNoHost}
	if _, ok, _, _, _ := httpOnce(context.Background(), clientNoHost, tgNoHost, httpURL(tgNoHost), 0); ok {
		t.Fatal("mismatched certificate succeeded without host_header")
	}

	// Following a redirect to a different HTTPS server must verify against the redirect's own host.
	tgRedir := httpTarget(t, vhost, map[string]any{
		"scheme": "https", "path": "/redir", "host_header": "vhost.example", "follow_redirects": true,
	})
	trRedir := httpTransport(tgRedir, 2*time.Second)
	trRedir.TLSClientConfig.RootCAs = pool
	clientRedir := &http.Client{Timeout: 2 * time.Second, Transport: trRedir}
	if _, ok, _, _, err := httpOnce(context.Background(), clientRedir, tgRedir, httpURL(tgRedir), 0); !ok || err != nil {
		t.Fatalf("redirect from virtual-hosted HTTPS failed: ok=%v err=%v", ok, err)
	}
	if gotRedirectHost == "" {
		t.Fatal("redirect target was not reached")
	}
}

// No port means the scheme's own port, and a pasted URL is split into
// scheme, host, port and path with the URL's port winning.
func TestHTTPDefaultPortAndPastedURL(t *testing.T) {
	for _, tc := range []struct {
		tg       TargetCfg
		wantPort int
		wantURL  string
	}{
		{TargetCfg{Type: typeHTTP, Host: "example.org"}, 443, "https://example.org:443/"},
		{TargetCfg{Type: typeHTTP, Host: "example.org", Options: map[string]any{"scheme": "http"}}, 80, "http://example.org:80/"},
		{TargetCfg{Type: typeHTTP, Host: "https://example.org:8443/health?x=1", Port: 443}, 8443, "https://example.org:8443/health?x=1"},
		{TargetCfg{Type: typeHTTP, Host: "http://example.org/health"}, 80, "http://example.org:80/health"},
	} {
		tg := tc.tg
		if err := normalizeTarget(&tg); err != nil {
			t.Fatalf("%+v: %v", tc.tg, err)
		}
		if tg.Port != tc.wantPort || httpURL(tg) != tc.wantURL {
			t.Errorf("%+v: port %d url %q, want %d %q", tc.tg, tg.Port, httpURL(tg), tc.wantPort, tc.wantURL)
		}
	}
}

func TestHTTPKeywordAndTimeoutOptions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("all systems nominal"))
	}))
	defer srv.Close()
	if r := httpRoundOf(t, httpTarget(t, srv, map[string]any{"scheme": "http", "keyword": "nominal"})); r.R != 3 {
		t.Fatalf("keyword present: R=%d", r.R)
	}
	if r := httpRoundOf(t, httpTarget(t, srv, map[string]any{"scheme": "http", "keyword": "missing"})); r.R != 0 {
		t.Fatalf("keyword missing: R=%d", r.R)
	}
	tg := TargetCfg{Type: typeHTTP, Host: "example.org", Port: 80, Options: map[string]any{"scheme": "http", "method": "HEAD", "keyword": "x"}}
	if err := normalizeTarget(&tg); err == nil {
		t.Fatal("HEAD with keyword accepted")
	}
}

func TestHTTPHeadersAndBasicAuth(t *testing.T) {
	var gotKey, gotCustom, gotUser, gotPass string
	var gotAuth bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("X-Api-Key")
		gotCustom = r.Header.Get("X-Custom")
		gotUser, gotPass, gotAuth = r.BasicAuth()
		w.WriteHeader(204)
	}))
	defer srv.Close()
	tg := httpTarget(t, srv, map[string]any{
		"scheme": "http", "headers": "X-Api-Key: s3cret\nX-Custom: yes",
		"auth_user": "alice", "auth_password": "wonder",
	})
	if r := httpRoundOf(t, tg); r.R != 3 {
		t.Fatalf("round: %+v", r)
	}
	if gotKey != "s3cret" || gotCustom != "yes" || !gotAuth || gotUser != "alice" || gotPass != "wonder" {
		t.Fatalf("headers/auth not sent: key=%q custom=%q auth=%v %q/%q", gotKey, gotCustom, gotAuth, gotUser, gotPass)
	}
	// Masking: neither secret may appear in the masked copy.
	masked := maskedOptions(tg)
	blob := masked["headers"].(string) + masked["auth_password"].(string)
	if contains(blob, "s3cret") || contains(blob, "wonder") {
		t.Fatalf("secret leaked in masked options: %q", blob)
	}
	// Sending the mask back keeps the stored values.
	back := tg
	back.Options = maskedOptions(tg)
	restoreMaskedSecrets(&back, &tg)
	if back.OptString("auth_password") != "wonder" || !contains(back.OptString("headers"), "s3cret") {
		t.Fatalf("mask did not restore: %+v", back.Options)
	}
	// A mask with nothing stored is dropped, never probed with.
	fresh := tg
	fresh.Options = maskedOptions(tg)
	restoreMaskedSecrets(&fresh, nil)
	if fresh.OptString("auth_password") != "" || contains(fresh.OptString("headers"), secretMask) {
		t.Fatalf("mask stored as credential: %+v", fresh.Options)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestHTTPHeaderValidation(t *testing.T) {
	for name, opts := range map[string]map[string]any{
		"no colon":         {"headers": "X-Foo"},
		"bad name":         {"headers": "X Foo: bar"},
		"host reserved":    {"headers": "Host: evil.example"},
		"ua reserved":      {"headers": "User-Agent: curl"},
		"auth both":        {"headers": "Authorization: Bearer x", "auth_user": "a", "auth_password": "b"},
		"user only":        {"auth_user": "a"},
		"pass only":        {"auth_password": "b"},
		"colon in user":    {"auth_user": "a:b", "auth_password": "b"},
		"empty value":      {"headers": "X-Foo:"},
		"control in value": {"headers": "X-Foo: a\tb"},
	} {
		tg := TargetCfg{Type: typeHTTP, Host: "example.org", Port: 443, Options: opts}
		if err := normalizeTarget(&tg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestHTTPPhases(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		w.WriteHeader(204)
	}))
	defer srv.Close()
	r := httpRoundOf(t, httpTarget(t, srv, map[string]any{"scheme": "http"}))
	if r.Ph == nil {
		t.Fatal("no phases recorded")
	}
	if r.Ph.Failed != "" || r.Ph.TCP <= 0 || r.Ph.TTFB < 15 || r.Ph.Total < r.Ph.TTFB {
		t.Fatalf("phases wrong: %+v", r.Ph)
	}
	// A refused connection names the tcp stage.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	host, ps, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(ps)
	tg := TargetCfg{Type: typeHTTP, Host: host, Port: port, Options: map[string]any{"scheme": "http"}}
	if err := normalizeTarget(&tg); err != nil {
		t.Fatal(err)
	}
	r2, err := httpRound(context.Background(), tg, 1, time.Millisecond, time.Second)
	if err != nil || r2.R != 0 || r2.Ph == nil || r2.Ph.Failed != "tcp" {
		t.Fatalf("refused: err=%v round=%+v phases=%+v", err, r2, r2.Ph)
	}
	// A 500 names the status stage, with the network stages filled in.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer bad.Close()
	r3 := httpRoundOf(t, httpTarget(t, bad, map[string]any{"scheme": "http"}))
	if r3.Ph == nil || r3.Ph.Failed != "status" || r3.Ph.TCP <= 0 {
		t.Fatalf("500 phases: %+v", r3.Ph)
	}
}

func TestHTTPStripSensitiveHeadersOnRedirect(t *testing.T) {
	var gotAPIKey, gotCookie, gotAuth, gotCustom string
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAPIKey = r.Header.Get("X-API-Key")
		gotCookie = r.Header.Get("Cookie")
		gotAuth = r.Header.Get("Authorization")
		gotCustom = r.Header.Get("X-Probe-Id")
		w.WriteHeader(http.StatusOK)
	}))
	defer dest.Close()

	// Cross-host redirect (different port counts as different Host in URL.Host).
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dest.URL+"/final", http.StatusFound)
	}))
	defer origin.Close()

	tg := httpTarget(t, origin, map[string]any{
		"scheme":           "http",
		"follow_redirects": true,
		"headers":          "X-API-Key: secret-key\nCookie: sid=1\nAuthorization: Bearer tok\nX-Probe-Id: fog-1",
	})
	r := httpRoundOf(t, tg)
	if r.R != r.S || r.R == 0 {
		t.Fatalf("expected successful follow-redirect probe, got %+v", r)
	}
	if gotAPIKey != "" || gotCookie != "" || gotAuth != "" {
		t.Fatalf("sensitive headers leaked across host redirect: apiKey=%q cookie=%q auth=%q", gotAPIKey, gotCookie, gotAuth)
	}
	if gotCustom != "fog-1" {
		t.Fatalf("non-sensitive header should be preserved, got %q", gotCustom)
	}

	// Unit-check https -> http downgrade on the same host.
	req, _ := http.NewRequest("GET", "http://example.com/next", nil)
	req.Header.Set("X-API-Key", "secret")
	req.Header.Set("API-Key", "secret2")
	req.Header.Set("X-Keep", "ok")
	prev, _ := http.NewRequest("GET", "https://example.com/start", nil)
	stripSensitiveOnRedirect(req, []*http.Request{prev})
	if req.Header.Get("X-API-Key") != "" || req.Header.Get("API-Key") != "" {
		t.Fatalf("sensitive headers leaked on https->http downgrade: %+v", req.Header)
	}
	if req.Header.Get("X-Keep") != "ok" {
		t.Fatalf("non-sensitive header dropped on downgrade: %+v", req.Header)
	}

	// Same-origin redirect keeps sensitive headers.
	req2, _ := http.NewRequest("GET", "https://example.com/next", nil)
	req2.Header.Set("X-API-Key", "keep-me")
	stripSensitiveOnRedirect(req2, []*http.Request{prev})
	if req2.Header.Get("X-API-Key") != "keep-me" {
		t.Fatalf("same-origin redirect should preserve X-API-Key")
	}
}

func TestSensitiveHeaderVariants(t *testing.T) {
	for _, name := range []string{
		"Authorization", "Proxy-Authorization", "Cookie", "Set-Cookie",
		"X-API-Key", "API-Key", "X-ApiKey", "Apikey", "api_key",
		"X-Access-Key", "X-Auth-Token", "X-Custom-Secret",
		"X-Password", "X-Passwd", "X-Session-Id", "X-Credential",
	} {
		if !sensitiveHeader(name) {
			t.Errorf("sensitiveHeader(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"X-Probe-Id", "Accept", "User-Agent", "X-Request-Id"} {
		if sensitiveHeader(name) {
			t.Errorf("sensitiveHeader(%q) = true, want false", name)
		}
	}
	// A -> B -> A: headers copied back from the first request are stripped
	// again on the hop away from B.
	req, _ := http.NewRequest("GET", "https://a.example.com/back", nil)
	req.Header.Set("X-ApiKey", "secret")
	first, _ := http.NewRequest("GET", "https://a.example.com/start", nil)
	mid, _ := http.NewRequest("GET", "https://b.example.com/mid", nil)
	stripSensitiveOnRedirect(req, []*http.Request{first, mid})
	if req.Header.Get("X-ApiKey") != "" {
		t.Fatalf("sensitive header restored on A->B->A redirect: %+v", req.Header)
	}
	// Subdomain hop strips too.
	req2, _ := http.NewRequest("GET", "https://www.example.com/next", nil)
	req2.Header.Set("X-Access-Key", "secret")
	api, _ := http.NewRequest("GET", "https://api.example.com/start", nil)
	stripSensitiveOnRedirect(req2, []*http.Request{api})
	if req2.Header.Get("X-Access-Key") != "" {
		t.Fatalf("sensitive header leaked to subdomain: %+v", req2.Header)
	}
}
