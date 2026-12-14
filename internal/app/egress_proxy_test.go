package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestEgressAllowlistMatchesHostNames(t *testing.T) {
	allow, err := compileEgressAllowlist([]string{"Registry.NPMjs.org.", "*.docker.io", "10.0.0.5", "2001:db8::1"})
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{
		"registry.npmjs.org":             true,
		"REGISTRY.npmjs.org.":            true,
		"npmjs.org":                      false,
		"evil-registry.npmjs.org":        false,
		"registry.npmjs.org.evil.com":    false,
		"registry-1.docker.io":           true,
		"a.b.docker.io":                  true,
		"docker.io":                      false, // a wildcard names the names below it, not the zone itself
		"evildocker.io":                  false,
		"10.0.0.5":                       true,
		"10.0.0.6":                       false,
		"[2001:db8::1]":                  true,
		"2001:0db8:0000::1":              true,
		"":                               false,
		"fe80::1%eth0":                   false,
		"registry.npmjs.org:443":         false, // callers split the port off first
		"169.254.169.254":                false,
		"metadata.google.internal":       false,
		"x.docker.io.attacker.example":   false,
		"registry.npmjs.org\x00.evil.io": false,
	} {
		if got := allow.allows(host); got != want {
			t.Errorf("allows(%q) = %t, want %t", host, got, want)
		}
	}
	wildcardOnly, err := compileEgressAllowlist([]string{"*.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if wildcardOnly.allows("10.0.0.1") {
		t.Error("a wildcard matched an IP address")
	}
}

func TestNormalizeEgressHost(t *testing.T) {
	for entry, want := range map[string]string{
		"registry.npmjs.org": "registry.npmjs.org",
		" Example.COM. ":     "example.com",
		"*.docker.io":        "*.docker.io",
		"*.A.example.com":    "*.a.example.com",
		"localhost-mirror":   "localhost-mirror",
		"10.0.0.5":           "10.0.0.5",
		"[2001:DB8::1]":      "2001:db8::1",
		"xn--bcher-kva.de":   "xn--bcher-kva.de",
	} {
		if got, err := normalizeEgressHost(entry); err != nil || got != want {
			t.Errorf("normalizeEgressHost(%q) = %q, %v; want %q", entry, got, err, want)
		}
	}
	for _, entry := range []string{"", "*", "*.com", "**.example.com", "example.*", "a.*.example.com", "https://example.com",
		"example.com:443", "exa mple.com", "-example.com", "example-.com", "under_score.example.com", "10.1", "1.2.3",
		"example.com/path", strings.Repeat("a", 64) + ".com", strings.Repeat("a.", 127) + "com", "ex\x00ample.com"} {
		if got, err := normalizeEgressHost(entry); err == nil {
			t.Errorf("normalizeEgressHost(%q) accepted %q", entry, got)
		} else if !strings.Contains(err.Error(), "use a host name such as registry.npmjs.org") {
			t.Errorf("normalizeEgressHost(%q) error %q does not say what to use", entry, err)
		}
	}
	if _, err := normalizeEgressEntries(make([]string, maxEgressEntries+1)); err == nil || !strings.Contains(err.Error(), "at most 128 hosts") {
		t.Fatalf("too many entries: %v", err)
	}
	entries, err := normalizeEgressEntries([]string{"b.example.com", "B.example.com.", "a.example.com"})
	if err != nil || strings.Join(entries, ",") != "b.example.com,a.example.com" {
		t.Fatalf("normalizeEgressEntries kept %v (%v); want the first of each repeated entry in order", entries, err)
	}
}

func TestRefuseLocalEgress(t *testing.T) {
	for address, refused := range map[string]bool{
		"127.0.0.1:443":       true,
		"[::1]:443":           true,
		"0.0.0.0:80":          true,
		"169.254.169.254:80":  true, // cloud metadata services
		"[fe80::1]:443":       true,
		"224.0.0.1:5353":      true,
		"10.0.0.5:5000":       false, // a private registry mirror is the operator's choice
		"140.82.112.3:443":    false,
		"[2606:50c0::1]:443":  false,
		"registry.example:80": true, // the dialer passes resolved addresses only
	} {
		err := refuseLocalEgress("tcp", address, nil)
		if (err != nil) != refused {
			t.Errorf("refuseLocalEgress(%q) = %v, want refused %t", address, err, refused)
		}
	}
}

// egressTestProxy serves the proxy with a dialer that sends the named hosts to the given listeners, and
// returns its URL and its log.
func egressTestProxy(t *testing.T, allowed []string, targets map[string]string) (*url.URL, *syncBuffer) {
	t.Helper()
	allow, err := compileEgressAllowlist(allowed)
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	proxy := newEgressProxy(allow, "build", slog.New(slog.NewJSONHandler(logs, nil)))
	proxy.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		target, ok := targets[address]
		if !ok {
			t.Errorf("proxy dialed unexpected %s", address)
			return nil, &net.OpError{Op: "dial", Err: io.EOF}
		}
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, target)
	}
	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)
	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return u, logs
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func connectThrough(t *testing.T, proxy *url.URL, authority string) (*http.Response, net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", proxy.Host, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, "CONNECT "+authority+" HTTP/1.1\r\nHost: "+authority+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	return resp, conn, reader
}

func TestEgressProxyTunnelsAllowedConnectAndRefusesOthers(t *testing.T) {
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			conn, err := echo.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				io.Copy(conn, conn)
			}()
		}
	}()
	proxy, logs := egressTestProxy(t, []string{"registry.npmjs.org", "*.docker.io"},
		map[string]string{"registry.npmjs.org:443": echo.Addr().String(), "registry-1.docker.io:443": echo.Addr().String()})

	for _, authority := range []string{"registry.npmjs.org:443", "REGISTRY-1.docker.io:443"} {
		resp, conn, reader := connectThrough(t, proxy, authority)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("CONNECT %s: %s", authority, resp.Status)
		}
		// The tunnel carries bytes both ways, such as a TLS handshake.
		if _, err := io.WriteString(conn, "hello through the tunnel\n"); err != nil {
			t.Fatal(err)
		}
		line, err := reader.ReadString('\n')
		if err != nil || line != "hello through the tunnel\n" {
			t.Fatalf("tunnel to %s echoed %q (%v)", authority, line, err)
		}
	}

	for _, authority := range []string{"evil.example.com:443", "docker.io:443", "169.254.169.254:80", "registry.npmjs.org.evil.com:443"} {
		resp, _, _ := connectThrough(t, proxy, authority)
		if resp.StatusCode != http.StatusForbidden || resp.Header.Get("X-Runquill-Egress") != "denied" {
			t.Fatalf("CONNECT %s: %s, want 403 with X-Runquill-Egress", authority, resp.Status)
		}
		body, _ := io.ReadAll(resp.Body)
		if !strings.Contains(string(body), `is not in the egress allowlist of worker pool "build"`) {
			t.Fatalf("refusal body %q does not name the pool", body)
		}
	}
	resp, _, _ := connectThrough(t, proxy, "registry.npmjs.org")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("CONNECT without a port: %s", resp.Status)
	}

	var denied []string
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		var entry struct{ Msg, Pool, Method, Host, Port, Client string }
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("proxy log line %q is not JSON: %v", line, err)
		}
		if entry.Msg == egressDeniedMessage {
			if entry.Pool != "build" || entry.Method != http.MethodConnect || entry.Client != "127.0.0.1" {
				t.Errorf("denial log %+v lacks the pool, method or client", entry)
			}
			denied = append(denied, entry.Host+":"+entry.Port)
		}
	}
	if strings.Join(denied, ",") != "evil.example.com:443,docker.io:443,169.254.169.254:80,registry.npmjs.org.evil.com:443" {
		t.Fatalf("logged refusals %v", denied)
	}
}

func TestEgressProxyForwardsAllowedHTTPAndRefusesOthers(t *testing.T) {
	var seen []string
	var mu sync.Mutex
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Host+r.URL.RequestURI()+" "+r.Header.Get("Proxy-Authorization")+r.Header.Get("X-Forwarded-For"))
		mu.Unlock()
		io.WriteString(w, "package index")
	}))
	defer upstream.Close()
	target := strings.TrimPrefix(upstream.URL, "http://")
	proxy, logs := egressTestProxy(t, []string{"deb.debian.org"}, map[string]string{"deb.debian.org:80": target})
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxy)}}

	resp, err := client.Get("http://deb.debian.org/debian/dists/bookworm/Release")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "package index" {
		t.Fatalf("allowed request: %s %q", resp.Status, body)
	}
	if len(seen) != 1 || seen[0] != "deb.debian.org/debian/dists/bookworm/Release " {
		t.Fatalf("upstream saw %q; want the original host and path without proxy headers", seen)
	}

	resp, err = client.Get("http://evil.example.com/exfiltrate")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get("X-Runquill-Egress") != "denied" {
		t.Fatalf("refused request: %s", resp.Status)
	}
	if !strings.Contains(logs.String(), `"msg":"egress denied"`) || !strings.Contains(logs.String(), `"host":"evil.example.com","port":"80"`) {
		t.Fatalf("refusal was not logged: %s", logs.String())
	}

	// A request sent to the proxy as if it were a web server is not forwarded anywhere.
	direct, err := http.Get(proxy.String() + "/")
	if err != nil {
		t.Fatal(err)
	}
	direct.Body.Close()
	if direct.StatusCode != http.StatusBadRequest || len(seen) != 1 {
		t.Fatalf("direct request: %s, upstream saw %d", direct.Status, len(seen))
	}
}

// BusyBox wget, the wget of Alpine and BusyBox images, closes its sending side once its request is out.
func TestEgressProxyAnswersAClientThatClosesItsSendingSide(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Answer after the proxy has read the client's end of input, as a remote server does.
		time.Sleep(300 * time.Millisecond)
		io.WriteString(w, "package index")
	}))
	defer upstream.Close()
	proxy, logs := egressTestProxy(t, []string{"deb.debian.org"}, map[string]string{"deb.debian.org:80": strings.TrimPrefix(upstream.URL, "http://")})
	conn, err := net.DialTimeout("tcp", proxy.Host, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, "GET http://deb.debian.org/debian/dists/bookworm/Release HTTP/1.1\r\nHost: deb.debian.org\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "package index" {
		t.Fatalf("half-closed client got %s %q; proxy log: %s", resp.Status, body, logs.String())
	}
}

func TestEgressProxyCommandRefusesAnInvalidAllowlist(t *testing.T) {
	t.Setenv(egressAllowEnv, "github.com,https://evil.example.com")
	var stdout, stderr bytes.Buffer
	if code := egressProxyCommand(t.Context(), []string{"--listen", "127.0.0.1:0"}, &stdout, &stderr); code != 2 {
		t.Fatalf("exit %d, stdout %s", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), "invalid egress allowlist") {
		t.Fatalf("missing log line: %s", stdout.String())
	}
	if code := egressProxyCommand(t.Context(), []string{"extra"}, &stdout, &stderr); code != 2 {
		t.Fatalf("extra argument: exit %d", code)
	}
}

func TestEgressProxyCommandServesUntilStopped(t *testing.T) {
	t.Setenv(egressAllowEnv, "github.com")
	t.Setenv(egressPoolEnv, "build")
	ctx, cancel := context.WithCancel(t.Context())
	logs := &syncBuffer{}
	done := make(chan int, 1)
	go func() { done <- egressProxyCommand(ctx, []string{"--listen", "127.0.0.1:0"}, logs, io.Discard) }()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(logs.String(), "egress proxy started") {
		if time.Now().After(deadline) {
			t.Fatalf("proxy did not start: %s", logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(logs.String(), `"pool":"build"`) || !strings.Contains(logs.String(), `"allowed":1`) {
		t.Fatalf("start log: %s", logs.String())
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d: %s", code, logs.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("proxy did not stop")
	}
}
