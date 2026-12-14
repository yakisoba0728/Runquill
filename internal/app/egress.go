package app

// Runner egress limits (experimental). A worker pool with an egress setting puts its runners on an
// internal network of their engine, which has no route out, and starts one allowlist proxy per host
// (egress_proxy.go) that is attached to both that network and the engine's default network. Runners
// reach the outside only through the proxy, by HTTP_PROXY and HTTPS_PROXY.
//
// Each object carries labels, so a restarted manager or outbound worker finds them again: the network
// runquill-egress-POOL and the proxy runquill-egress-POOL-HASH, where HASH covers the proxy image and
// allowlist. A changed allowlist starts a new proxy; each runner records its proxy in a label, and a
// sweep removes proxies no runner uses and networks no container uses.

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	egressLabel      = "io.runquill.egress" // "proxy" on proxy containers and "network" on networks
	egressPoolLabel  = "io.runquill.egress.pool"
	egressProxyLabel = "io.runquill.egress.proxy" // on a runner: the proxy container it uses
	egressPrefix     = "runquill-egress-"
	// egressProxyImageEnv selects the Runquill manager image that runs the proxy.
	egressProxyImageEnv = "RUNQUILL_EGRESS_PROXY_IMAGE"
	// maxEgressEntries caps a pool's own entries; maxEgressProxyEntries leaves room for the ones Runquill adds.
	maxEgressEntries      = 128
	maxEgressProxyEntries = 160
	// egressNoProxy keeps loopback traffic, such as a job's own services on localhost, off the proxy.
	egressNoProxy       = "localhost,127.0.0.1,::1"
	egressSweepInterval = 10 * time.Minute
)

// egressPolicy is a pool's experimental egress setting. Without it the pool's runners use the engine's
// default network as before; with it they reach only Allow and the GitHub endpoints the runner needs.
type egressPolicy struct {
	// Allow lists host names: exact names or IP addresses, and wildcards such as *.example.com.
	Allow []string `json:"allow"`
}

// egressConfig is a host's resolved egress setting.
type egressConfig struct {
	// allow is the GitHub endpoints the runner needs, then the pool's own entries.
	allow []string
	// image is the Runquill manager image that runs the proxy on the host.
	image string
}

// egressRoute is where a runner sends its traffic once the proxy is running.
type egressRoute struct {
	network, proxy, url string
}

var egressHostLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// normalizeEgressHost checks one allowlist entry and returns it lowercased, without a trailing dot.
func normalizeEgressHost(entry string) (string, error) {
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(entry)), ".")
	invalid := fmt.Errorf("invalid egress host %q: use a host name such as registry.npmjs.org, a wildcard such as *.docker.io, or an IP address", entry)
	if ip := net.ParseIP(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")); ip != nil {
		return ip.String(), nil
	}
	name, wildcard := strings.CutPrefix(host, "*.")
	labels := strings.Split(name, ".")
	if name == "" || len(name) > 253 || wildcard && len(labels) < 2 {
		return "", invalid
	}
	for _, label := range labels {
		if !egressHostLabel.MatchString(label) {
			return "", invalid
		}
	}
	// A name whose last label is all digits, such as 10.1, would read as an address.
	if strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return "", invalid
	}
	return host, nil
}

// normalizeEgressEntries checks a pool's allowlist and drops repeated entries.
func normalizeEgressEntries(entries []string) ([]string, error) {
	if len(entries) > maxEgressEntries {
		return nil, fmt.Errorf("egress allows at most %d hosts", maxEgressEntries)
	}
	normalized := make([]string, 0, len(entries))
	for _, entry := range entries {
		host, err := normalizeEgressHost(entry)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(normalized, host) {
			normalized = append(normalized, host)
		}
	}
	return normalized, nil
}

// checkEgressEntries checks a full allowlist, as the proxy and an outbound worker receive it.
func checkEgressEntries(entries []string, limit int) error {
	if len(entries) > limit {
		return fmt.Errorf("egress allows at most %d hosts", limit)
	}
	for _, entry := range entries {
		if _, err := normalizeEgressHost(entry); err != nil {
			return err
		}
	}
	return nil
}

// githubRunnerHosts are the github.com endpoints the Actions runner itself reaches: essential operations,
// downloading actions, job summaries, logs, artifacts and caches, OIDC tokens and runner updates. See
// https://docs.github.com/en/actions/reference/runners/self-hosted-runners#accessible-domains-by-function
var githubRunnerHosts = []string{
	"github.com", "api.github.com", "*.actions.githubusercontent.com", "codeload.github.com",
	"*.blob.core.windows.net",
	"objects.githubusercontent.com", "objects-origin.githubusercontent.com",
	"github-releases.githubusercontent.com", "github-registry-files.githubusercontent.com",
}

// runnerEgressHosts lists what Runquill adds to every egress allowlist. A GitHub Enterprise Server runner
// reaches the instance, its subdomains and its API; Actions storage there is the administrator's choice.
func runnerEgressHosts(endpoints githubEndpoints) []string {
	web, api := urlHost(endpoints.webURL()), urlHost(endpoints.apiURL())
	var hosts []string
	if web == "github.com" {
		hosts = slices.Clone(githubRunnerHosts)
	} else if web != "" {
		hosts = append(hosts, web)
		if net.ParseIP(web) == nil {
			hosts = append(hosts, "*."+web)
		}
	}
	if api != "" && !slices.Contains(hosts, api) {
		hosts = append(hosts, api)
	}
	return hosts
}

func urlHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return canonicalEgressHost(u.Hostname())
}

// egressAllowlistFor joins the runner's endpoints and a pool's entries without repeating one.
func egressAllowlistFor(endpoints githubEndpoints, entries []string) []string {
	allow := runnerEgressHosts(endpoints)
	for _, entry := range entries {
		if !slices.Contains(allow, entry) {
			allow = append(allow, entry)
		}
	}
	return allow
}

// releaseManagerImage is <release>:<version> for a release build, or "" for a development build.
func releaseManagerImage(release, ver string) string {
	if release == "" || ver == "" || ver == "dev" || !setupImage.MatchString(release+":"+ver) {
		return ""
	}
	return release + ":" + ver
}

// egressProxyImage is the manager image that runs the proxy: RUNQUILL_EGRESS_PROXY_IMAGE, then the
// RUNQUILL_MANAGER_IMAGE that Compose started, then this release's image, then the local Compose build.
func egressProxyImage(getenv func(string) string) (string, error) {
	image := cmp.Or(strings.TrimSpace(getenv(egressProxyImageEnv)), strings.TrimSpace(getenv("RUNQUILL_MANAGER_IMAGE")),
		releaseManagerImage(releaseImage, version), "runquill-manager:local")
	if !validWorkerImage(image) {
		return "", fmt.Errorf("%s must be a container image reference", egressProxyImageEnv)
	}
	return image, nil
}

// poolsSetEgress reports whether a RUNQUILL_WORKER_POOLS value gives any pool an egress setting.
func poolsSetEgress(raw string) bool {
	var pools map[string]map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &pools) != nil {
		return false
	}
	for _, pool := range pools {
		if value, set := pool["egress"]; set && string(value) != "null" {
			return true
		}
	}
	return false
}

func (d docker) egressNetwork() string { return egressPrefix + d.pool }

// egressAllow is the proxy's allowlist on d: the pool's, and the registry mirror the inner dockerd pulls from.
func (d docker) egressAllow() []string {
	allow := slices.Clone(d.egress.allow)
	if host := urlHost(d.mirror); d.mirror != "" && host != "" && !slices.Contains(allow, host) {
		allow = append(allow, host)
	}
	return allow
}

// egressProxyName names the proxy after its pool, image and allowlist, so a change starts a new one.
func (d docker) egressProxyName() string {
	sum := sha256.Sum256([]byte(d.egress.image + "\x00" + strings.Join(d.egressAllow(), "\n")))
	return egressPrefix + d.pool + "-" + hex.EncodeToString(sum[:6])
}

func (d docker) egressLabels(kind string) []string {
	labels := []string{"--label", egressLabel + "=" + kind, "--label", egressPoolLabel + "=" + d.pool}
	if d.worker != "" {
		labels = append(labels, "--label", workerLabel+"="+d.worker)
	}
	return labels
}

func (d docker) egressFilters(kind string) []string {
	filters := []string{"--filter", "label=" + egressLabel + "=" + kind}
	if d.worker != "" {
		filters = append(filters, "--filter", "label="+workerLabel+"="+d.worker)
	}
	return filters
}

// egressLocks serialises proxy and network changes per engine within this process.
var egressLocks sync.Map

func (d docker) lockEgress() func() {
	value, _ := egressLocks.LoadOrStore(d.label()+"\x00"+d.worker, new(sync.Mutex))
	mu := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// ensureEgress makes sure the pool's network and proxy exist and run on d, and returns the route a runner uses.
func (d docker) ensureEgress(ctx context.Context) (*egressRoute, error) {
	defer d.lockEgress()()
	network, name := d.egressNetwork(), d.egressProxyName()
	state, ip, err := d.egressProxyState(ctx, name, network)
	if err != nil {
		return nil, err
	}
	if state == "running" && ip != "" {
		return newEgressRoute(network, name, ip), nil
	}
	if err := d.ensureEgressNetwork(ctx, network); err != nil {
		return nil, err
	}
	if err := d.startEgressProxy(ctx, name, network, state != ""); err != nil {
		return nil, err
	}
	if err := d.sweepEgressLocked(ctx, name, network); err != nil && ctx.Err() == nil {
		slog.Warn("remove unused egress proxies", "runner_host", d.label(), "error", err)
	}
	state, ip, err = d.egressProxyState(ctx, name, network)
	if err != nil {
		return nil, err
	}
	if state != "running" || ip == "" {
		return nil, fmt.Errorf("egress proxy %s did not start on %s (state %s)", name, d.label(), cmp.Or(state, "missing"))
	}
	return newEgressRoute(network, name, ip), nil
}

func newEgressRoute(network, proxy, ip string) *egressRoute {
	return &egressRoute{network: network, proxy: proxy, url: "http://" + net.JoinHostPort(ip, strconv.Itoa(egressProxyPort))}
}

// egressProxies lists the egress proxy containers on d by name, with their state.
func (d docker) egressProxies(ctx context.Context) (map[string]string, error) {
	args := append([]string{"ps", "-a"}, d.egressFilters("proxy")...)
	output, err := d.command(ctx, nil, append(args, "--format", "{{.Names}}\t{{.State}}")...)
	if err != nil {
		return nil, err
	}
	proxies := make(map[string]string)
	for line := range strings.SplitSeq(strings.TrimSpace(output), "\n") {
		name, state, _ := strings.Cut(line, "\t")
		// Only names Runquill gives its proxies; anything else is never touched.
		if strings.HasPrefix(name, egressPrefix) && state != "" {
			proxies[name] = state
		}
	}
	return proxies, nil
}

// egressProxyState reports the proxy's state, "" when it does not exist, and its address on network.
func (d docker) egressProxyState(ctx context.Context, name, network string) (state, ip string, err error) {
	proxies, err := d.egressProxies(ctx)
	if err != nil {
		return "", "", err
	}
	state = proxies[name]
	if state != "running" {
		return state, "", nil
	}
	output, err := d.command(ctx, nil, "inspect", "--type", "container", "--format",
		`{{range $name, $net := .NetworkSettings.Networks}}{{$name}}={{$net.IPAddress}}{{"\n"}}{{end}}`, name)
	if err != nil {
		return "", "", err
	}
	for line := range strings.SplitSeq(strings.TrimSpace(output), "\n") {
		attached, address, _ := strings.Cut(strings.TrimSpace(line), "=")
		if parsed := net.ParseIP(address); attached == network && parsed != nil && !parsed.IsUnspecified() {
			return state, parsed.String(), nil
		}
	}
	return state, "", nil
}

// ensureEgressNetwork creates the pool's internal network unless Runquill already made it.
func (d docker) ensureEgressNetwork(ctx context.Context, network string) error {
	find := func() (bool, error) {
		args := append([]string{"network", "ls"}, d.egressFilters("network")...)
		output, err := d.command(ctx, nil, append(args, "--format", "{{.Name}}\t{{.Internal}}")...)
		if err != nil {
			return false, err
		}
		for line := range strings.SplitSeq(strings.TrimSpace(output), "\n") {
			name, internal, _ := strings.Cut(line, "\t")
			if name != network {
				continue
			}
			if internal != "true" {
				return false, fmt.Errorf("network %s on %s is not internal; remove it so Runquill can create it again", network, d.label())
			}
			return true, nil
		}
		return false, nil
	}
	if found, err := find(); found || err != nil {
		return err
	}
	args := append([]string{"network", "create", "--internal"}, d.egressLabels("network")...)
	if _, err := d.command(ctx, nil, append(args, network)...); err != nil {
		// Another process may have made it meanwhile. A network of that name without Runquill's labels is not ours.
		if found, findErr := find(); found && findErr == nil {
			return nil
		}
		return fmt.Errorf("create internal network %s: %w", network, err)
	}
	return nil
}

// startEgressProxy creates and starts the proxy on d, replacing a stopped or detached one of the same name.
func (d docker) startEgressProxy(ctx context.Context, name, network string, exists bool) error {
	if exists {
		if _, err := d.command(ctx, nil, "rm", "-f", name); err != nil {
			return fmt.Errorf("replace egress proxy %s: %w", name, err)
		}
	}
	if _, err := d.command(ctx, nil, "image", "inspect", d.egress.image, "--format", "{{.Id}}"); err != nil {
		if imageMissing(err) {
			return fmt.Errorf("egress proxy image %s is not on Docker host %q yet", logImage(d.egress.image), d.label())
		}
		return err
	}
	engine, err := d.containerEngine()
	if err != nil {
		return err
	}
	args := append([]string{"create", "--name", name}, d.egressLabels("proxy")...)
	args = append(args, "--restart", "unless-stopped", "--pull", "never", "--read-only", "--cap-drop", "ALL",
		"--security-opt", "no-new-privileges", "--user", "65534:65534", "--pids-limit", "1024", "--memory", "512m")
	args = append(args, engine.logArgs...)
	args = append(args, "--env", egressAllowEnv+"="+strings.Join(d.egressAllow(), ","), "--env", egressPoolEnv+"="+d.pool,
		d.egress.image, "egress-proxy")
	if _, err := d.command(ctx, nil, args...); err != nil {
		return fmt.Errorf("create egress proxy %s: %w", name, err)
	}
	// The proxy keeps the engine's default network for the way out and joins the runners' internal network.
	if _, err := d.command(ctx, nil, "network", "connect", network, name); err != nil {
		return d.removeEgressProxy(ctx, name, fmt.Errorf("attach egress proxy %s to %s: %w", name, network, err))
	}
	if _, err := d.command(ctx, nil, "start", name); err != nil {
		return d.removeEgressProxy(ctx, name, fmt.Errorf("start egress proxy %s: %w", name, err))
	}
	slog.Info("started egress proxy", "runner_host", d.label(), "pool", d.pool, "proxy", name)
	return nil
}

func (d docker) removeEgressProxy(ctx context.Context, name string, cause error) error {
	if _, err := d.command(context.WithoutCancel(ctx), nil, "rm", "-f", name); err != nil {
		return errors.Join(cause, fmt.Errorf("remove egress proxy %s: %w", name, err))
	}
	return cause
}

// sweepEgress removes the egress proxies on d that no runner uses, except keepProxy, and the egress
// networks no container uses, except keepNetwork. Both are empty for a host without an egress setting.
func (d docker) sweepEgress(ctx context.Context, keepProxy, keepNetwork string) error {
	defer d.lockEgress()()
	return d.sweepEgressLocked(ctx, keepProxy, keepNetwork)
}

func (d docker) sweepEgressLocked(ctx context.Context, keepProxy, keepNetwork string) error {
	proxies, err := d.egressProxies(ctx)
	if err != nil {
		return err
	}
	delete(proxies, keepProxy)
	var failures []error
	if len(proxies) > 0 {
		output, err := d.listContainers(ctx, "--format", `{{.Label "`+egressProxyLabel+`"}}`)
		if err != nil {
			return err
		}
		used := make(map[string]bool)
		for line := range strings.SplitSeq(output, "\n") {
			used[strings.TrimSpace(line)] = true
		}
		for _, name := range slices.Sorted(maps.Keys(proxies)) {
			if used[name] {
				continue
			}
			if _, err := d.command(ctx, nil, "rm", "-f", name); err != nil {
				failures = append(failures, fmt.Errorf("remove egress proxy %s: %w", name, err))
				continue
			}
			slog.Info("removed unused egress proxy", "runner_host", d.label(), "proxy", name)
		}
	}
	args := append([]string{"network", "ls"}, d.egressFilters("network")...)
	output, err := d.command(ctx, nil, append(args, "--format", "{{.Name}}")...)
	if err != nil {
		return errors.Join(append(failures, err)...)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(output), "\n") {
		network := strings.TrimSpace(line)
		if network == "" || network == keepNetwork || !strings.HasPrefix(network, egressPrefix) {
			continue
		}
		// A network that runners or a proxy still use stays until a later sweep.
		if _, err := d.command(ctx, nil, "network", "rm", network); err != nil {
			slog.Debug("keep egress network", "runner_host", d.label(), "network", network, "error", err)
			continue
		}
		slog.Info("removed unused egress network", "runner_host", d.label(), "network", network)
	}
	return errors.Join(failures...)
}

// egressSweeper is implemented by runtimes that clean up egress proxies between scheduler passes.
type egressSweeper interface {
	sweepEgress(ctx context.Context, hosts []hostCapacity, now time.Time)
}

// egressSweepClock spaces the fleet's sweeps; a fleet built from new settings sweeps on its first pass.
type egressSweepClock struct {
	mu   sync.Mutex
	next time.Time
}

func (c *egressSweepClock) due(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Before(c.next) {
		return false
	}
	c.next = now.Add(egressSweepInterval)
	return true
}

// sweepEgress removes unused egress proxies and networks on the reachable local and SSH hosts. Outbound
// workers sweep their own engines.
func (f *dockerFleet) sweepEgress(ctx context.Context, hosts []hostCapacity, now time.Time) {
	if f.egressSweep == nil || !f.egressSweep.due(now) {
		return
	}
	for _, capacity := range hosts {
		host, err := f.host(capacity.Name)
		if err != nil || host.agentName() != "" || capacity.Containers == nil || capacity.Err != nil {
			continue
		}
		var keepProxy, keepNetwork string
		if host.egress != nil {
			keepProxy, keepNetwork = host.egressProxyName(), host.egressNetwork()
		}
		if err := host.sweepEgress(ctx, keepProxy, keepNetwork); err != nil && ctx.Err() == nil {
			slog.Warn("remove unused egress proxies", "runner_host", host.label(), "error", err)
		}
	}
}

// egressDenials counts the requests the proxy refused since the given duration, by host.
func (d docker) egressDenials(ctx context.Context, name string, since time.Duration) (map[string]int, error) {
	output, err := d.command(ctx, nil, "logs", "--since", since.String(), name)
	if err != nil {
		return nil, err
	}
	denied := make(map[string]int)
	scanner := bufio.NewScanner(strings.NewReader(output))
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for scanner.Scan() {
		var line struct {
			Msg  string `json:"msg"`
			Host string `json:"host"`
		}
		if json.Unmarshal(scanner.Bytes(), &line) == nil && line.Msg == egressDeniedMessage {
			denied[cmp.Or(line.Host, "?")]++
		}
	}
	return denied, scanner.Err()
}

// describeEgressDenials names the most refused hosts first.
func describeEgressDenials(denied map[string]int) (int, string) {
	total := 0
	hosts := slices.Collect(maps.Keys(denied))
	for _, count := range denied {
		total += count
	}
	slices.SortFunc(hosts, func(a, b string) int { return cmp.Or(cmp.Compare(denied[b], denied[a]), strings.Compare(a, b)) })
	var parts []string
	for _, host := range hosts[:min(len(hosts), 5)] {
		parts = append(parts, fmt.Sprintf("%s (%d)", host, denied[host]))
	}
	if len(hosts) > 5 {
		parts = append(parts, fmt.Sprintf("%d more", len(hosts)-5))
	}
	return total, strings.Join(parts, ", ")
}

// checkEgress reports the proxy image, the proxy and its recent refusals for a local or SSH host.
func checkEgress(ctx context.Context, target docker, images *imageReadiness, report func(string, error), warn func(string)) {
	image := logImage(target.egress.image)
	_, err := target.command(ctx, nil, "image", "inspect", target.egress.image, "--format", "{{.Id}}")
	switch {
	case err != nil && imageMissing(err) && images.enabled():
		report(fmt.Sprintf("egress proxy image %s is not on this host yet; the manager pulls it (RUNQUILL_IMAGE_PULL=%s)", image, images.policy), nil)
	case err != nil && imageMissing(err):
		report("egress proxy image "+image, fmt.Errorf("load %s on this host or set %s", image, egressProxyImageEnv))
	default:
		report("egress proxy image "+image, err)
	}
	name := target.egressProxyName()
	state, ip, err := target.egressProxyState(ctx, name, target.egressNetwork())
	switch {
	case err != nil:
		report("egress proxy", err)
		return
	case state == "":
		report(fmt.Sprintf("egress proxy of worker pool %q: starts with the pool's next runner", target.pool), nil)
		return
	case state == "running" && ip != "":
		report(fmt.Sprintf("egress proxy %s on network %s at %s", name, target.egressNetwork(), ip), nil)
	default:
		report(fmt.Sprintf("egress proxy %s is %s; the pool's next runner replaces it", name, state), nil)
	}
	denied, err := target.egressDenials(ctx, name, 24*time.Hour)
	if err != nil {
		report("egress proxy log", err)
		return
	}
	if total, hosts := describeEgressDenials(denied); total > 0 {
		warn(fmt.Sprintf("egress proxy of worker pool %q on %s refused %d requests in the last 24 hours: %s. Add the hosts the jobs need to the pool's egress allowlist",
			target.pool, target.label(), total, hosts))
	}
}
