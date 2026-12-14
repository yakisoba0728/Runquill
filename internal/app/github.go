package app

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const githubAPIBase = "https://api.github.com"

const (
	repositoryScopeEnv = "RUNQUILL_REPOSITORY_SCOPE"
	scopeAll           = "all"
	scopeSelected      = "selected"
)

var errRepositoryOutsideInstallation = errors.New("repository is outside the configured GitHub App installation")

type github struct {
	client *http.Client
	// base is the REST API root; web is the web root, empty for github.com.
	base, web       string
	appID           string
	key             *rsa.PrivateKey
	owner           string
	repositoryScope string
	organization    bool
	runnerGroupID   int64
	// allowPublic accepts jobs from the owner's public repositories, except workflow runs from forks.
	allowPublic bool
	ready       *readiness
	// polling reports whether the poller scans for jobs with the current settings; nil means it does not.
	polling func() bool

	mu           sync.Mutex
	tokens       map[string]installationToken
	blockedUntil time.Time
	// skew is GitHub's clock minus the local clock, from the Date header of GitHub API responses,
	// clamped to maxClockSkew; rawSkew is the same offset unclamped.
	skew, rawSkew time.Duration
	// rate follows the share of the rate limit left for the github.rate_remaining series.
	rate githubRate
}

// Installation tokens are refreshed this long before GitHub expires them.
const tokenRefreshMargin = 5 * time.Minute

// usable takes the local time; mintToken converts ExpiresAt from GitHub's clock to the local one.
func (t installationToken) usable(now time.Time) bool {
	return t.Token != "" && t.ExpiresAt.After(now.Add(tokenRefreshMargin))
}

// backoffUntil reports when GitHub's last rate-limit response ends, or zero if it has.
func (g *github) backoffUntil(now time.Time) time.Time {
	if g == nil {
		return time.Time{}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.blockedUntil.After(now) {
		return g.blockedUntil
	}
	return time.Time{}
}

func (g *github) backoff(until time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if until.After(g.blockedUntil) {
		g.blockedUntil = until
	}
}

// mintCached reuses an installation token with the same scope until it nears expiry.
func (g *github) mintCached(ctx context.Context, jwt string, id int64, body any) (installationToken, error) {
	scope, err := json.Marshal(body)
	if err != nil {
		return installationToken{}, err
	}
	key := strconv.FormatInt(id, 10) + " " + string(scope)
	g.mu.Lock()
	cached := g.tokens[key]
	g.mu.Unlock()
	if cached.usable(time.Now()) {
		return cached, nil
	}
	out, err := g.mintToken(ctx, jwt, id, body)
	if err != nil || !out.usable(time.Now()) {
		return out, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.tokens == nil {
		g.tokens = make(map[string]installationToken)
	}
	for key, token := range g.tokens {
		if !token.usable(time.Now()) {
			delete(g.tokens, key)
		}
	}
	g.tokens[key] = out
	return out, nil
}

func (g *github) forgetToken(token string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for key, cached := range g.tokens {
		if cached.Token == token {
			delete(g.tokens, key)
		}
	}
}

func parseRepositoryScope(value string) (string, error) {
	switch value {
	case "", scopeAll:
		return scopeAll, nil
	case scopeSelected:
		return scopeSelected, nil
	default:
		return "", errors.New("repository scope must be all or selected")
	}
}

func repositoryScopeLabel(scope string) string {
	switch scope {
	case scopeAll:
		return "All repositories"
	case scopeSelected:
		return "Only select repositories"
	default:
		return "unknown repository scope"
	}
}

func parseKey(data []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("expected a GitHub App PEM key")
	}
	switch block.Type {
	case "RSA PRIVATE KEY":
		return x509.ParsePKCS1PrivateKey(block.Bytes)
	case "PRIVATE KEY":
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, err
		}
		if rsaKey, ok := key.(*rsa.PrivateKey); ok {
			return rsaKey, nil
		}
	}
	return nil, errors.New("expected an RSA private key")
}

// maxClockSkew bounds how far App JWT times follow GitHub's clock away from the local clock.
const maxClockSkew = time.Hour

// clockSkew reports how far GitHub's clock was ahead of the local clock (negative when behind) in
// the last GitHub API response, clamped to maxClockSkew. App JWTs use local time plus this offset.
func (g *github) clockSkew() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.skew
}

// observeClock learns the clock offset from the Date header of a response to a request sent to the
// configured GitHub API with a token, so a local clock more than a minute off does not make GitHub
// refuse the App JWT. A response from another host after a redirect and webhook deliveries never
// change it.
func (g *github) observeClock(res *http.Response, received time.Time) {
	base, err := url.Parse(g.base)
	if err != nil || res.Request == nil || res.Request.URL == nil || !strings.EqualFold(res.Request.URL.Host, base.Host) {
		return
	}
	date, err := http.ParseTime(res.Header.Get("Date"))
	if err != nil {
		return
	}
	// The header has whole seconds, so offsets within a second are noise.
	raw := date.Sub(received).Truncate(time.Second)
	g.mu.Lock()
	previous := g.rawSkew
	g.rawSkew, g.skew = raw, max(-maxClockSkew, min(maxClockSkew, raw))
	g.mu.Unlock()
	if (raw - previous).Abs() < 30*time.Second {
		return
	}
	if raw.Abs() > maxClockSkew {
		slog.Error("local clock differs from GitHub by more than the correction limit; fix the clock, App JWTs will fail",
			"github_ahead_by", raw.String(), "limit", maxClockSkew.String())
		return
	}
	slog.Warn("local clock differs from GitHub; App JWTs use GitHub's time", "github_ahead_by", raw.String())
}

// jwt signs an App JWT for now shifted by the clock offset learned from GitHub.
func (g *github) jwt(now time.Time) (string, error) {
	now = now.Add(g.clockSkew())
	claims, err := json.Marshal(struct {
		Issuer   string `json:"iss"`
		IssuedAt int64  `json:"iat"`
		Expires  int64  `json:"exp"`
	}{g.appID, now.Add(-time.Minute).Unix(), now.Add(9 * time.Minute).Unix()})
	if err != nil {
		return "", err
	}
	encoding := base64.RawURLEncoding
	message := encoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + encoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(message))
	signature, err := rsa.SignPKCS1v15(nil, g.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return message + "." + encoding.EncodeToString(signature), nil
}

type githubError struct {
	method, path string
	status       int
	retryAt      time.Time
	deferred     bool
}

func (e *githubError) Error() string {
	if e.deferred {
		return fmt.Sprintf("GitHub %s %s deferred until %s after a GitHub rate limit", e.method, e.path, e.retryAt.UTC().Format(time.RFC3339))
	}
	return fmt.Sprintf("GitHub %s %s returned HTTP %d", e.method, e.path, e.status)
}

// transientGitHubError reports a failure that says nothing about the request itself:
// a network error or timeout, a GitHub server error, or a rate limit.
func transientGitHubError(err error) bool {
	var apiErr *githubError
	if errors.As(err, &apiErr) {
		return apiErr.status >= http.StatusInternalServerError || apiErr.status == http.StatusTooManyRequests || !apiErr.retryAt.IsZero()
	}
	var urlErr *url.Error
	return errors.As(err, &urlErr) || errors.Is(err, context.DeadlineExceeded)
}

func githubNotFound(err error) bool {
	var apiErr *githubError
	return errors.As(err, &apiErr) && apiErr.status == http.StatusNotFound
}

func (g *github) request(ctx context.Context, method, path, token string, body, result any) error {
	res, err := g.send(ctx, method, path, token, body, "")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if result == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(result); err != nil {
		return fmt.Errorf("decode GitHub %s %s response: %w", method, path, err)
	}
	return nil
}

type rateGateKey struct{}

// withRateGate makes requests on ctx fail without calling GitHub while a rate limit is in force.
func withRateGate(ctx context.Context) context.Context {
	return context.WithValue(ctx, rateGateKey{}, true)
}

func (g *github) send(ctx context.Context, method, path, token string, body any, etag string) (*http.Response, error) {
	if gated, _ := ctx.Value(rateGateKey{}).(bool); gated {
		if until := g.backoffUntil(time.Now()); !until.IsZero() {
			return nil, &githubError{method: method, path: path, status: http.StatusTooManyRequests, retryAt: until, deferred: true}
		}
	}
	var input io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		input = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.base+path, input)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "Runquill")
	req.Header.Set("X-GitHub-Api-Version", "2026-03-10")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	res, err := g.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GitHub %s %s: %w", method, path, err)
	}
	if token != "" {
		g.observeClock(res, time.Now())
	}
	g.rate.observe(res.Header, time.Now(), g.clockSkew())
	if res.StatusCode == http.StatusNotModified && etag != "" {
		return res, nil
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		defer res.Body.Close()
		apiErr := &githubError{method: method, path: path, status: res.StatusCode}
		if res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusTooManyRequests {
			apiErr.retryAt = githubRateLimit(res, time.Now(), g.clockSkew())
			g.backoff(apiErr.retryAt)
		}
		if res.StatusCode == http.StatusUnauthorized {
			g.forgetToken(token)
		}
		return nil, apiErr
	}
	return res, nil
}

// githubRateLimit returns when a refused request may be sent again, by the local clock. skew is how
// far GitHub's clock is ahead of the local one: X-RateLimit-Reset is an epoch time by GitHub's clock.
// The Date header that skew comes from has whole seconds, so a second either way is rounding.
func githubRateLimit(res *http.Response, now time.Time, skew time.Duration) time.Time {
	if skew.Abs() <= time.Second {
		skew = 0
	}
	if seconds, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && seconds > 0 {
		return now.Add(time.Duration(seconds) * time.Second)
	}
	if res.Header.Get("X-RateLimit-Remaining") == "0" {
		if reset, err := strconv.ParseInt(res.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil && reset > now.Add(skew).Unix() {
			return time.Unix(reset+1, 0).Add(-skew)
		}
		return now.Add(time.Minute)
	}
	var out struct{ Message string }
	json.NewDecoder(io.LimitReader(res.Body, 8<<10)).Decode(&out)
	if res.StatusCode == http.StatusTooManyRequests || strings.Contains(strings.ToLower(out.Message), "rate limit") {
		return now.Add(time.Minute)
	}
	return time.Time{}
}

type githubInstallation struct {
	ID      int64
	Account struct {
		ID    int64
		Login string
		Type  string
	}
	RepositorySelection string     `json:"repository_selection"`
	SuspendedAt         *time.Time `json:"suspended_at"`
	Permissions         map[string]string
	Events              []string
}

func (inst githubInstallation) checkRepositoryScope(expected string) error {
	if expected == "" {
		expected = scopeAll
	}
	if inst.RepositorySelection != expected {
		return fmt.Errorf("GitHub uses %s. Select %s in the App installation or update %s in the Runquill configuration",
			repositoryScopeLabel(inst.RepositorySelection), repositoryScopeLabel(expected), repositoryScopeEnv)
	}
	return nil
}

func (inst githubInstallation) accessErrors(expected string, organizationGroup bool) (scopeErr, permissionErr error) {
	scopeErr = inst.checkRepositoryScope(expected)
	if actions := inst.Permissions["actions"]; actions != "read" && actions != "write" {
		permissionErr = errors.New("set Actions to at least Read-only")
	}
	switch {
	case organizationGroup && inst.Permissions[organizationRunnerPermission] != "write":
		permissionErr = errors.Join(permissionErr, errors.New("set organization Self-hosted runners to Read and write"))
	case !organizationGroup && inst.Permissions["administration"] != "write":
		permissionErr = errors.Join(permissionErr, errors.New("set repository Administration to Read and write"))
	}
	return scopeErr, permissionErr
}

func (g *github) installation(ctx context.Context, jwt string) (githubInstallation, error) {
	var inst githubInstallation
	accountPath, accountLabel, accountType := "/users/", "personal account", "User"
	if g.organization {
		accountPath, accountLabel, accountType = "/orgs/", "organization", "Organization"
	}
	path := accountPath + url.PathEscape(g.owner) + "/installation"
	err := g.request(ctx, http.MethodGet, path, jwt, nil, &inst)
	g.observeAuth(err)
	if githubNotFound(err) {
		return inst, fmt.Errorf("install the GitHub App on the %s %s: %w", accountLabel, g.owner, err)
	}
	if err != nil {
		return inst, err
	}
	if inst.ID <= 0 || inst.Account.Type != accountType || !strings.EqualFold(inst.Account.Login, g.owner) {
		return inst, fmt.Errorf("GitHub did not return an installation on the configured %s", accountLabel)
	}
	if inst.SuspendedAt != nil {
		return inst, errors.New("the GitHub App installation is suspended")
	}
	return inst, nil
}

func (g *github) repositoryInstallation(ctx context.Context, jwt, name string, installationID int64) (githubInstallation, error) {
	var inst githubInstallation
	err := g.request(ctx, http.MethodGet, "/repos/"+name+"/installation", jwt, nil, &inst)
	g.observeAuth(err)
	if githubNotFound(err) || err == nil && inst.ID != installationID {
		return inst, errRepositoryOutsideInstallation
	}
	if err == nil && g.organization && (inst.Account.Type != "Organization" || !strings.EqualFold(inst.Account.Login, g.owner)) {
		return inst, errRepositoryOutsideInstallation
	}
	if err == nil && inst.SuspendedAt != nil {
		return inst, errors.New("the GitHub App installation is suspended")
	}
	return inst, err
}

func (g *github) checkRepositoryAccess(ctx context.Context, j job) error {
	if !g.organization && g.repositoryScope != scopeSelected {
		return nil
	}
	jwt, err := g.jwt(time.Now())
	if err != nil {
		return err
	}
	inst, err := g.repositoryInstallation(ctx, jwt, j.repository, j.installationID)
	if err != nil {
		return err
	}
	if err := inst.checkRepositoryScope(g.repositoryScope); err != nil {
		return scopeMismatchError{err}
	}
	return nil
}

// scopeMismatchError reports that the installation's repository selection differs from
// RUNQUILL_REPOSITORY_SCOPE.
type scopeMismatchError struct{ error }

func (e scopeMismatchError) Unwrap() error { return e.error }

type installationToken struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (g *github) mintToken(ctx context.Context, jwt string, id int64, body any) (installationToken, error) {
	var out installationToken
	path := fmt.Sprintf("/app/installations/%d/access_tokens", id)
	err := g.request(ctx, http.MethodPost, path, jwt, body, &out)
	if err == nil && out.Token == "" {
		err = errors.New("GitHub installation token response is empty")
	}
	if !out.ExpiresAt.IsZero() {
		// GitHub states the expiry by its own clock, learned from this response; usable compares it with
		// the local clock, here and in the poller.
		out.ExpiresAt = out.ExpiresAt.Add(-g.clockSkew())
	}
	g.observeAuth(err)
	return out, err
}

// observeAuth records the outcome of a request signed with the App JWT for /readyz.
func (g *github) observeAuth(err error) {
	var apiErr *githubError
	switch {
	case err == nil:
		g.ready.markAuth(time.Now(), nil)
	case errors.As(err, &apiErr) && (apiErr.status == http.StatusUnauthorized ||
		apiErr.status == http.StatusForbidden && apiErr.retryAt.IsZero()):
		// Rate limits, network errors and repository-scoped refusals say nothing about the App credentials.
		g.ready.markAuth(time.Now(), err)
	}
}

func (g *github) token(ctx context.Context, j job) (string, error) {
	jwt, err := g.jwt(time.Now())
	if err != nil {
		return "", err
	}
	body := map[string]any{"repository_ids": []int64{j.repositoryID}}
	if g.runnerGroupID > 0 {
		// Repository reads never use the organization runner-registration token.
		body["permissions"] = map[string]string{"actions": "read"}
	}
	// A fresh mint is how a repository leaving a selected or organization installation is noticed.
	mint := g.mintCached
	if g.organization || g.repositoryScope == scopeSelected {
		mint = g.mintToken
	}
	out, err := mint(ctx, jwt, j.installationID, body)
	var apiErr *githubError
	if (g.organization || g.repositoryScope == scopeSelected) && errors.As(err, &apiErr) &&
		(apiErr.status == http.StatusNotFound || apiErr.status == http.StatusUnprocessableEntity ||
			apiErr.status == http.StatusForbidden && apiErr.retryAt.IsZero()) {
		// A token request can fail while a repository is being removed from the installation.
		if _, lookupErr := g.repositoryInstallation(ctx, jwt, j.repository, j.installationID); errors.Is(lookupErr, errRepositoryOutsideInstallation) {
			return "", lookupErr
		}
	}
	return out.Token, err
}

func (g *github) eligible(ctx context.Context, j job, token string) (repository, bool, error) {
	var repo repository
	err := g.request(ctx, http.MethodGet, "/repos/"+j.repository, token, nil, &repo)
	return repo, g.ineligibility(j, repo) == "", err
}

// ineligibility says why repo may not run j, or is empty when it may.
func (g *github) ineligibility(j job, repo repository) string {
	switch {
	case repo.ID != j.repositoryID:
		return fmt.Sprintf("GitHub repository ID is %d, not %d", repo.ID, j.repositoryID)
	case !strings.EqualFold(repo.Owner.Login, g.owner):
		return fmt.Sprintf("repository owner is %q, not %q", repo.Owner.Login, g.owner)
	case !repo.acceptedFor(g.owner, g.allowPublic), g.organization && repo.Visibility == "":
		if v := repo.Visibility; v != "" && v != "private" && (v != "public" || !g.allowPublic) {
			return "repository is " + v
		}
		if !repo.Private && !g.allowPublic {
			return "repository is public"
		}
		if !g.allowPublic {
			return "GitHub did not report the repository visibility as private"
		}
		return "GitHub did not report a consistent repository visibility"
	case repo.Archived:
		return "repository is archived"
	case repo.Disabled:
		return "repository is disabled"
	}
	return ""
}

func (g *github) jobDetails(ctx context.Context, j job, token string) (workflowJob, error) {
	var out workflowJob
	path := fmt.Sprintf("/repos/%s/actions/jobs/%d", j.repository, j.id)
	err := g.request(ctx, http.MethodGet, path, token, nil, &out)
	return out, err
}

// workflowRun is what Runquill reads from GitHub about the workflow run of a job it launches.
type workflowRun struct {
	ID         int64  `json:"id"`
	WorkflowID int64  `json:"workflow_id"`
	Status     string `json:"status"`
	Event      string `json:"event"`
	HeadBranch string `json:"head_branch"`
	Repository *struct {
		ID int64 `json:"id"`
	} `json:"repository"`
	HeadRepository *struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
	} `json:"head_repository"`
}

// workflowRun reads the workflow run of j from GitHub with the repository token, never from the
// job's own output, so the job cannot influence what Runquill decides from it.
func (g *github) workflowRun(ctx context.Context, j job, runID int64, token string) (workflowRun, error) {
	var run workflowRun
	if runID <= 0 {
		return run, fmt.Errorf("GitHub did not report the workflow run of job %d", j.id)
	}
	path := fmt.Sprintf("/repos/%s/actions/runs/%d", j.repository, runID)
	if err := g.request(ctx, http.MethodGet, path, token, nil, &run); err != nil {
		return run, err
	}
	if run.ID != runID || run.Repository == nil || run.Repository.ID != j.repositoryID {
		return run, fmt.Errorf("GitHub returned a different workflow run for run %d", runID)
	}
	return run, nil
}

// forkReason says why the workflow run of a public repository's job came from a fork, or is empty
// when the run's head repository is the job's repository. Anyone can open a pull request from a
// fork of a public repository and change runs-on, so such runs never reach a Runquill runner.
func (run workflowRun) forkReason(j job) string {
	switch {
	case run.HeadRepository == nil:
		return "the workflow run comes from a fork that no longer exists; Runquill does not run workflow runs from forks of public repositories"
	case run.HeadRepository.ID != j.repositoryID:
		return fmt.Sprintf("the workflow run comes from the fork %s; Runquill does not run workflow runs from forks of public repositories",
			run.HeadRepository.FullName)
	}
	return ""
}

// cacheWriteEvents start runs whose code is the head branch's own. Other events either run code
// from a pull request (pull_request*) or run on the default branch with input from outside it
// (issue_comment, workflow_run, repository_dispatch), which is how default-branch caches get poisoned.
var cacheWriteEvents = []string{"push", "schedule", "workflow_dispatch"}

// writesCache reports whether a pool with cache_writes "default_branch" may let run's jobs write
// the shared cache: a push, schedule or manual run on the repository's own default branch.
// shortcut: GitHub's run has no full ref, so a tag with the default branch's name also passes;
// a tag ruleset closes that until GitHub reports the ref.
func (run workflowRun) writesCache(j job, defaultBranch string) bool {
	return slices.Contains(cacheWriteEvents, run.Event) && defaultBranch != "" && run.HeadBranch == defaultBranch &&
		run.HeadRepository != nil && run.HeadRepository.ID == j.repositoryID
}

// forkApprovalPolicy is the only fork pull request approval policy under which an outside
// contributor's fork workflow cannot queue a job without an administrator's approval.
const forkApprovalPolicy = "all_external_contributors"

// unfinishedRunStatuses are the workflow run states whose jobs can be queued for a runner. A
// requested or pending run, for example one held by a concurrency group, can queue its jobs later.
// They are listed in the order a run moves through them, so a run that advances between two
// listings is listed again in a later state instead of slipping past one already listed.
var unfinishedRunStatuses = []string{"pending", "requested", "waiting", "queued", "in_progress"}

// unlistedRunStatuses are the unfinished run states in which GitHub may not list the run's jobs yet.
var unlistedRunStatuses = []string{"requested", "pending"}

// guardPublicRepository fails, so the job waits and retries, unless the public repository requires
// approval for every external contributor and no fork workflow run has an unfinished job with a
// Runquill label that could take the runner registered for j. token reads Actions; adminToken,
// minted when empty, reads the repository's Actions settings.
//
// Within a scheduler tick, a repository that failed the guard fails it again without calling
// GitHub, so a backlog of its jobs costs one check per tick. A repository that passed is checked
// again for every runner, because a fork run can be approved at any moment.
func (g *github) guardPublicRepository(ctx context.Context, j job, token, adminToken string) error {
	cache, _ := ctx.Value(forkGuardCacheKey{}).(*forkGuardCache)
	blocked, cached := cache.lookup(j.repositoryID)
	if !cached {
		blocked = g.checkPublicRepository(ctx, j, token, adminToken)
		if blocked.err != nil || blocked.found {
			cache.store(j.repositoryID, blocked)
		}
	}
	if blocked.err != nil || !blocked.found {
		return blocked.err
	}
	run := blocked.run
	fork := "a deleted fork"
	if run.HeadRepository != nil {
		fork = run.HeadRepository.FullName
	}
	if blocked.unlisted {
		if own, ok := g.ownRun(ctx, j, token); ok && own.WorkflowID != 0 && own.WorkflowID == run.WorkflowID {
			// A concurrency group can hold the fork run until this job's run finishes, and this job
			// waits for the fork run: neither moves until someone cancels the fork run.
			return fmt.Errorf("a fork workflow run (#%d from %s) of the same workflow as run #%d waits in %s without listing its jobs; this looks like a concurrency group deadlock, so cancel the fork run, or this job fails at its 24-hour deadline",
				run.ID, fork, own.ID, j.repository)
		}
		return fmt.Errorf("a fork workflow run (#%d from %s) in %s does not list the labels of its jobs yet, so it could want a Runquill runner; cancel that run, or the job waits until it lists its jobs",
			run.ID, fork, j.repository)
	}
	return fmt.Errorf("a fork workflow run (#%d from %s) is waiting for a Runquill runner in %s; cancel that run", run.ID, fork, j.repository)
}

// forkGuardResult is the outcome of the public repository checks: an error, a fork run with an
// unfinished job that could take a Runquill runner, or neither.
type forkGuardResult struct {
	err             error
	run             workflowRun
	found, unlisted bool
}

type forkGuardCacheKey struct{}

// forkGuardCache holds the public repositories that failed the guard during one scheduler tick.
type forkGuardCache struct {
	mu      sync.Mutex
	blocked map[int64]forkGuardResult
}

// withForkGuardCache gives the launches on ctx one forkGuardCache.
func withForkGuardCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, forkGuardCacheKey{}, &forkGuardCache{blocked: make(map[int64]forkGuardResult)})
}

func (c *forkGuardCache) lookup(repositoryID int64) (forkGuardResult, bool) {
	if c == nil {
		return forkGuardResult{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	result, ok := c.blocked[repositoryID]
	return result, ok
}

func (c *forkGuardCache) store(repositoryID int64, result forkGuardResult) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.blocked[repositoryID] = result
}

// checkPublicRepository reads the approval policy and the unfinished fork runs of j's repository.
func (g *github) checkPublicRepository(ctx context.Context, j job, token, adminToken string) forkGuardResult {
	if adminToken == "" {
		var err error
		if adminToken, err = g.repositoryAdminToken(ctx, j); err != nil {
			return forkGuardResult{err: err}
		}
	}
	var approval struct {
		Policy string `json:"approval_policy"`
	}
	err := g.request(ctx, http.MethodGet, "/repos/"+j.repository+"/actions/permissions/fork-pr-contributor-approval", adminToken, nil, &approval)
	var apiErr *githubError
	if errors.As(err, &apiErr) && (apiErr.status == http.StatusForbidden && apiErr.retryAt.IsZero() || apiErr.status == http.StatusNotFound) {
		return forkGuardResult{err: fmt.Errorf("read the fork pull request approval policy of public repository %s (grant the GitHub App repository Administration read access): %w", j.repository, err)}
	}
	if err != nil {
		return forkGuardResult{err: err}
	}
	if approval.Policy != forkApprovalPolicy {
		return forkGuardResult{err: fmt.Errorf("public repository %s must require approval for all external contributors (%s) before fork pull request workflows run (Settings → Actions → General)",
			j.repository, forkApprovalPolicy)}
	}
	run, found, unlisted, err := g.unfinishedRunWithLabel(ctx, j, token, func(run workflowRun) bool {
		return run.HeadRepository != nil && run.HeadRepository.ID == j.repositoryID
	}, runquillRunnerCouldTake, true)
	return forkGuardResult{err: err, run: run, found: found, unlisted: unlisted}
}

// ownRun reads the unfinished workflow run of the queued job j. It reports false for a repository
// check without a job, such as another public member of a runner group, or when a lookup fails.
func (g *github) ownRun(ctx context.Context, j job, token string) (workflowRun, bool) {
	if j.id <= 0 {
		return workflowRun{}, false
	}
	details, err := g.jobDetails(ctx, j, token)
	if err != nil {
		return workflowRun{}, false
	}
	run, err := g.workflowRun(ctx, j, details.RunID, token)
	return run, err == nil && run.Status != "completed"
}

// cacheLabelContested reports whether a run that may not write the shared cache has an unfinished
// job that j's runner could take: one whose labels are all among j's label and the default runner
// labels. GitHub gives j's runner to any such queued job, so it could otherwise take a runner that
// mounts the shared cache.
func (g *github) cacheLabelContested(ctx context.Context, j job, runID int64, defaultBranch, token string) (bool, error) {
	_, found, _, err := g.unfinishedRunWithLabel(ctx, j, token, func(run workflowRun) bool {
		return run.ID == runID || run.writesCache(j, defaultBranch)
	}, func(labels []string) bool {
		return runnerSatisfies(labels, func(label string) bool { return strings.EqualFold(label, j.route) })
	}, false)
	return found, err
}

// unfinishedRunWithLabel finds an unfinished workflow run of j's repository, other than those skip
// accepts, with an unfinished job of its latest attempt whose labels match accepts. With
// conservative, a requested or pending run that lists no jobs yet, or an unfinished job without
// labels, also counts and is reported as unlisted, because its jobs could still ask for a matching
// label. That needs no request beyond the job listing every run already gets.
func (g *github) unfinishedRunWithLabel(ctx context.Context, j job, token string, skip func(workflowRun) bool, match func([]string) bool,
	conservative bool) (workflowRun, bool, bool, error) {
	pages := &poller{github: g, token: installationToken{Token: token}, cache: make(map[string]pollPage)}
	base := "/repos/" + j.repository + "/actions/runs"
	seen := make(map[int64]bool)
	for _, status := range unfinishedRunStatuses {
		runs, err := polledPages[workflowRun](ctx, pages, base+"?per_page=100&status="+status, "workflow_runs")
		if err != nil {
			return workflowRun{}, false, false, err
		}
		for _, run := range runs {
			if run.ID <= 0 || seen[run.ID] || skip(run) {
				continue
			}
			seen[run.ID] = true
			jobs, err := polledPages[struct {
				Status string   `json:"status"`
				Labels []string `json:"labels"`
			}](ctx, pages, fmt.Sprintf("%s/%d/jobs?per_page=100&filter=latest", base, run.ID), "jobs")
			if err != nil {
				return workflowRun{}, false, false, err
			}
			unlisted := conservative && slices.Contains(unlistedRunStatuses, status) && len(jobs) == 0
			for _, candidate := range jobs {
				if candidate.Status == "completed" {
					continue
				}
				if len(candidate.Labels) > 0 && match(candidate.Labels) {
					return run, true, false, nil
				}
				unlisted = unlisted || conservative && slices.Contains(unlistedRunStatuses, status) && len(candidate.Labels) == 0
			}
			if unlisted {
				return run, true, true, nil
			}
		}
	}
	return workflowRun{}, false, false, nil
}

func runquillLabel(label string) bool {
	return strings.HasPrefix(strings.ToLower(label), "runquill-")
}

// defaultRunnerLabels are the read-only labels GitHub gives every JIT runner besides the labels
// Runquill registers: self-hosted, the OS and the architecture. Runquill runners run Linux on amd64
// or arm64 hosts, and the check does not know which host a runner will start on, so both count.
var defaultRunnerLabels = []string{"self-hosted", "linux", "x64", "arm64"}

// runnerSatisfies reports whether a runner with the default runner labels and the labels own accepts
// can take a job asking for labels. GitHub assigns a job to a self-hosted runner that has every one
// of the job's labels, compared without case, so runs-on: self-hosted or [self-hosted, linux] fits
// any Runquill runner.
func runnerSatisfies(labels []string, own func(string) bool) bool {
	return len(labels) > 0 && !slices.ContainsFunc(labels, func(label string) bool {
		return !own(label) && !slices.ContainsFunc(defaultRunnerLabels, func(d string) bool { return strings.EqualFold(d, label) })
	})
}

// runquillRunnerCouldTake reports whether some Runquill runner could take a job asking for labels.
func runquillRunnerCouldTake(labels []string) bool {
	return runnerSatisfies(labels, runquillLabel)
}

// repositoryAdminToken mints a token that can read j's repository Actions settings.
func (g *github) repositoryAdminToken(ctx context.Context, j job) (string, error) {
	jwt, err := g.jwt(time.Now())
	if err != nil {
		return "", err
	}
	out, err := g.mintCached(ctx, jwt, j.installationID, map[string]any{
		"repository_ids": []int64{j.repositoryID},
		"permissions":    map[string]string{"actions": "read", "administration": "read"},
	})
	var apiErr *githubError
	if errors.As(err, &apiErr) && apiErr.status == http.StatusUnprocessableEntity {
		return "", fmt.Errorf("grant the GitHub App repository Administration read access to run jobs from public repository %s: %w", j.repository, err)
	}
	return out.Token, err
}

func (g *github) provision(ctx context.Context, j job, name, token string) (int64, string, error) {
	body := struct {
		Name   string   `json:"name"`
		Group  int64    `json:"runner_group_id"`
		Labels []string `json:"labels"`
	}{name, max(1, g.runnerGroupID), []string{j.route}}
	var out struct {
		Runner struct {
			ID int64 `json:"id"`
		} `json:"runner"`
		Config string `json:"encoded_jit_config"`
	}
	path := g.runnersPath(j) + "/generate-jitconfig"
	if err := g.request(ctx, http.MethodPost, path, token, body, &out); err != nil {
		return 0, "", err
	}
	if out.Runner.ID <= 0 || out.Config == "" {
		return 0, "", errors.New("incomplete GitHub JIT configuration")
	}
	return out.Runner.ID, out.Config, nil
}

type githubRunner struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Busy   bool   `json:"busy"`
}

// runnerToken mints a token that can manage the runner registrations for a job.
func (g *github) runnerToken(ctx context.Context, j job) (string, error) {
	if g.runnerGroupID > 0 {
		return g.organizationJobToken(ctx, j, false)
	}
	return g.token(ctx, j)
}

// findRunner returns the registration named j.runnerName, or a zero ID when GitHub has none.
func (g *github) findRunner(ctx context.Context, j job, token string) (githubRunner, error) {
	var out struct {
		Runners []githubRunner `json:"runners"`
	}
	err := g.request(ctx, http.MethodGet, g.runnersPath(j)+"?name="+url.QueryEscape(j.runnerName), token, nil, &out)
	if err != nil {
		return githubRunner{}, err
	}
	for _, runner := range out.Runners {
		if runner.Name == j.runnerName && runner.ID > 0 {
			return runner, nil
		}
	}
	return githubRunner{}, nil
}

func (g *github) deleteRunner(ctx context.Context, j job, token string, id int64) error {
	err := g.request(ctx, http.MethodDelete, fmt.Sprintf("%s/%d", g.runnersPath(j), id), token, nil, nil)
	if githubNotFound(err) {
		return nil
	}
	return err
}

func (g *github) remove(ctx context.Context, j job) error {
	token, err := g.runnerToken(ctx, j)
	if err != nil {
		if githubNotFound(err) || errors.Is(err, errRepositoryOutsideInstallation) {
			return nil
		}
		return err
	}
	id := j.runnerID
	if id == 0 {
		// GitHub may have accepted a request before the manager saved the runner ID.
		runner, err := g.findRunner(ctx, j, token)
		if err != nil && !githubNotFound(err) {
			return err
		}
		id = runner.ID
	}
	if id > 0 {
		return g.deleteRunner(ctx, j, token, id)
	}
	return nil
}
