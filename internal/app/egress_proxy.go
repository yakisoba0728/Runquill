package app

// runquill egress-proxy is the allowlist proxy of a worker pool with an egress setting. It runs in the
// manager image on each Docker host of the pool, attached to the engine's default network and to the
// pool's internal network, where runners reach it through HTTP_PROXY and HTTPS_PROXY. It forwards
// plain HTTP requests and CONNECT tunnels to allowed host names only, and logs every refusal.

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	egressProxyPort = 3128
	// egressAllowEnv and egressPoolEnv configure the proxy container; the manager or outbound worker sets them.
	egressAllowEnv = "RUNQUILL_EGRESS_ALLOW"
	egressPoolEnv  = "RUNQUILL_EGRESS_POOL"
	// egressDeniedMessage is the log message of a refused request; runquill doctor counts these lines.
	egressDeniedMessage = "egress denied"
	egressDialTimeout   = 15 * time.Second
	// egressResponseHeaderTimeout bounds the wait for a forwarded request's response headers, which
	// does not end when the client closes its side.
	egressResponseHeaderTimeout = 5 * time.Minute
)

// egressAllowlist matches host names: exact names and IP addresses, and *.example.com wildcards that
// match every name below example.com but not example.com itself.
type egressAllowlist struct {
	exact    map[string]bool
	suffixes []string // ".example.com" for *.example.com
}

func compileEgressAllowlist(entries []string) (*egressAllowlist, error) {
	list := &egressAllowlist{exact: make(map[string]bool)}
	for _, entry := range entries {
		normalized, err := normalizeEgressHost(entry)
		if err != nil {
			return nil, err
		}
		if base, wildcard := strings.CutPrefix(normalized, "*."); wildcard {
			list.suffixes = append(list.suffixes, "."+base)
		} else {
			list.exact[normalized] = true
		}
	}
	return list, nil
}

func (a *egressAllowlist) allows(host string) bool {
	host = canonicalEgressHost(host)
	if host == "" {
		return false
	}
	if a.exact[host] {
		return true
	}
	if net.ParseIP(host) != nil {
		return false // wildcards name DNS zones, never address ranges
	}
	for _, suffix := range a.suffixes {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

// canonicalEgressHost lowercases a request host and drops a trailing dot, IPv6 brackets and a zone.
func canonicalEgressHost(host string) string {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	if strings.Contains(host, "%") {
		return ""
	}
	return host
}

// egressProxy serves the proxy protocol: absolute-form requests and CONNECT.
type egressProxy struct {
	allow  *egressAllowlist
	pool   string
	logger *slog.Logger
	dial   func(ctx context.Context, network, address string) (net.Conn, error)
	// forward relays plain HTTP requests to allowed hosts.
	forward *httputil.ReverseProxy
}

func newEgressProxy(allow *egressAllowlist, pool string, logger *slog.Logger) *egressProxy {
	dialer := &net.Dialer{Timeout: egressDialTimeout, KeepAlive: 30 * time.Second, Control: refuseLocalEgress}
	p := &egressProxy{allow: allow, pool: pool, logger: logger, dial: dialer.DialContext}
	transport := &http.Transport{
		Proxy: nil, // the proxy's own environment never chains to another proxy
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			return p.dial(ctx, network, address)
		},
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   egressDialTimeout,
		ResponseHeaderTimeout: egressResponseHeaderTimeout,
		ExpectContinueTimeout: time.Second,
	}
	p.forward = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			// The client sent an absolute URL; forward it as it is, without X-Forwarded headers.
			r.Out.Host = r.In.Host
			// BusyBox wget closes its sending side once its request is out, and the HTTP server takes
			// that end of input for a disconnect and cancels the request's context. Forward the request
			// without that cancellation. For a client that is really gone, the relay of the response
			// still stops at the first failed write.
			r.Out = r.Out.WithContext(context.WithoutCancel(r.Out.Context()))
		},
		Transport: transport,
		ErrorLog:  slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			logger.Warn("egress request failed", "pool", pool, "client", clientAddress(r), "method", r.Method, "host", r.URL.Hostname(), "error", err)
			http.Error(w, "runquill egress proxy: "+r.URL.Hostname()+" could not be reached", http.StatusBadGateway)
		},
	}
	return p
}

// refuseLocalEgress keeps an allowed name that resolves to the proxy's own host, a link-local metadata
// service or a multicast group from reaching it.
func refuseLocalEgress(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return fmt.Errorf("egress to %s is refused", host)
	}
	return nil
}

func clientAddress(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (p *egressProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.connect(w, r)
		return
	}
	if !r.URL.IsAbs() || r.URL.Host == "" || r.URL.Scheme != "http" && r.URL.Scheme != "https" {
		http.Error(w, "runquill egress proxy: send requests through HTTP_PROXY or HTTPS_PROXY", http.StatusBadRequest)
		return
	}
	host, port := r.URL.Hostname(), r.URL.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[r.URL.Scheme]
	}
	if !p.allow.allows(host) {
		p.deny(w, r, host, port)
		return
	}
	p.logger.Debug("egress allowed", "pool", p.pool, "client", clientAddress(r), "method", r.Method, "host", host, "port", port)
	p.forward.ServeHTTP(w, r)
}

func (p *egressProxy) deny(w http.ResponseWriter, r *http.Request, host, port string) {
	p.logger.Warn(egressDeniedMessage, "pool", p.pool, "client", clientAddress(r), "method", r.Method, "host", canonicalEgressHost(host), "port", port)
	w.Header().Set("X-Runquill-Egress", "denied")
	http.Error(w, fmt.Sprintf("runquill egress proxy: %s is not in the egress allowlist of worker pool %q", host, p.pool), http.StatusForbidden)
}

func (p *egressProxy) connect(w http.ResponseWriter, r *http.Request) {
	host, port, err := net.SplitHostPort(r.Host)
	if n, convErr := strconv.Atoi(port); err != nil || convErr != nil || n < 1 || n > 65535 || host == "" {
		http.Error(w, "runquill egress proxy: CONNECT needs host:port", http.StatusBadRequest)
		return
	}
	if !p.allow.allows(host) {
		p.deny(w, r, host, port)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), egressDialTimeout)
	upstream, err := p.dial(ctx, "tcp", net.JoinHostPort(canonicalEgressHost(host), port))
	cancel()
	if err != nil {
		p.logger.Warn("egress request failed", "pool", p.pool, "client", clientAddress(r), "method", r.Method, "host", host, "port", port, "error", err)
		http.Error(w, "runquill egress proxy: "+host+" could not be reached", http.StatusBadGateway)
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		upstream.Close()
		http.Error(w, "runquill egress proxy: CONNECT is unavailable on this connection", http.StatusInternalServerError)
		return
	}
	client, buffered, err := hijacker.Hijack()
	if err != nil {
		upstream.Close()
		return
	}
	p.logger.Debug("egress allowed", "pool", p.pool, "client", clientAddress(r), "method", r.Method, "host", host, "port", port)
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n")); err != nil {
		client.Close()
		upstream.Close()
		return
	}
	go relayEgress(client, buffered, upstream)
}

// relayEgress copies both directions until either side ends, then closes both connections.
func relayEgress(client net.Conn, buffered *bufio.ReadWriter, upstream net.Conn) {
	defer client.Close()
	defer upstream.Close()
	done := make(chan struct{}, 2)
	go func() {
		// Bytes the client sent after CONNECT, such as a TLS ClientHello, may already be buffered.
		io.Copy(upstream, io.MultiReader(buffered.Reader, client))
		if tcp, ok := upstream.(*net.TCPConn); ok {
			tcp.CloseWrite()
		}
		done <- struct{}{}
	}()
	go func() {
		io.Copy(client, upstream)
		if tcp, ok := client.(*net.TCPConn); ok {
			tcp.CloseWrite()
		}
		done <- struct{}{}
	}()
	<-done
	<-done
}

// egressProxyCommand runs the proxy until the container stops. It logs JSON lines to stdout, where
// runquill doctor reads refusals with "docker logs".
func egressProxyCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("runquill egress-proxy", flag.ContinueOnError)
	flags.SetOutput(stderr)
	listen := flags.String("listen", ":"+strconv.Itoa(egressProxyPort), "address to listen on")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "Usage: runquill egress-proxy [--listen ADDRESS]")
		return 2
	}
	logger := slog.New(slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: egressLogLevel(os.Getenv("RUNQUILL_LOG_LEVEL"))}))
	pool := os.Getenv(egressPoolEnv)
	entries := strings.FieldsFunc(os.Getenv(egressAllowEnv), func(r rune) bool { return r == ',' || r == '\n' })
	if err := checkEgressEntries(entries, maxEgressProxyEntries); err != nil {
		logger.Error("invalid egress allowlist", "error", err)
		return 2
	}
	allow, err := compileEgressAllowlist(entries)
	if err != nil {
		logger.Error("invalid egress allowlist", "error", err)
		return 2
	}
	proxy := newEgressProxy(allow, pool, logger)
	server := &http.Server{Handler: proxy, ReadHeaderTimeout: 30 * time.Second, ErrorLog: slog.NewLogLogger(logger.Handler(), slog.LevelDebug)}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		logger.Error("listen", "error", err)
		return 1
	}
	logger.Info("egress proxy started", "pool", pool, "listen", listener.Addr().String(), "allowed", len(entries))
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		server.Shutdown(shutdown)
	}()
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("serve", "error", err)
		return 1
	}
	<-stopped
	return 0
}

func egressLogLevel(raw string) slog.Level {
	var level slog.Level
	if level.UnmarshalText([]byte(strings.TrimSpace(raw))) != nil {
		return slog.LevelInfo
	}
	return level
}
