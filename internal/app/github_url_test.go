package app

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseGitHubEndpoints(t *testing.T) {
	for _, test := range []struct {
		web, api           string
		wantWeb, wantAPI   string
		wantEnv            string
		wantDefaultConfig  bool
		wantErrorMentioned string
	}{
		{web: "", api: "", wantWeb: "https://github.com", wantAPI: "https://api.github.com", wantDefaultConfig: true},
		{web: "  ", api: "", wantWeb: "https://github.com", wantAPI: "https://api.github.com", wantDefaultConfig: true},
		{web: "https://github.com/", wantWeb: "https://github.com", wantAPI: "https://api.github.com", wantEnv: "RUNQUILL_GITHUB_URL=https://github.com\n"},
		{web: "https://GHE.example.com/", wantWeb: "https://ghe.example.com", wantAPI: "https://ghe.example.com/api/v3",
			wantEnv: "RUNQUILL_GITHUB_URL=https://ghe.example.com\n"},
		{web: "https://ghe.example.com:443", wantWeb: "https://ghe.example.com", wantAPI: "https://ghe.example.com/api/v3",
			wantEnv: "RUNQUILL_GITHUB_URL=https://ghe.example.com\n"},
		{web: "https://ghe.example.com:8443", wantWeb: "https://ghe.example.com:8443", wantAPI: "https://ghe.example.com:8443/api/v3",
			wantEnv: "RUNQUILL_GITHUB_URL=https://ghe.example.com:8443\n"},
		{web: "https://ghe.example.com", api: "https://api.ghe.example.com/", wantWeb: "https://ghe.example.com", wantAPI: "https://api.ghe.example.com",
			wantEnv: "RUNQUILL_GITHUB_URL=https://ghe.example.com\nRUNQUILL_GITHUB_API_URL=https://api.ghe.example.com\n"},
		{web: "https://ghe.example.com", api: "https://proxy.example.com/github/api/v3", wantWeb: "https://ghe.example.com",
			wantAPI: "https://proxy.example.com/github/api/v3",
			wantEnv: "RUNQUILL_GITHUB_URL=https://ghe.example.com\nRUNQUILL_GITHUB_API_URL=https://proxy.example.com/github/api/v3\n"},
		{web: "http://127.0.0.1:9000", wantWeb: "http://127.0.0.1:9000", wantAPI: "http://127.0.0.1:9000/api/v3",
			wantEnv: "RUNQUILL_GITHUB_URL=http://127.0.0.1:9000\n"},
		{web: "http://localhost", wantWeb: "http://localhost", wantAPI: "http://localhost/api/v3", wantEnv: "RUNQUILL_GITHUB_URL=http://localhost\n"},
		{web: "http://ghe.example.com", wantErrorMentioned: "RUNQUILL_GITHUB_URL"},
		{web: "ghe.example.com", wantErrorMentioned: "RUNQUILL_GITHUB_URL"},
		{web: "ftp://ghe.example.com", wantErrorMentioned: "RUNQUILL_GITHUB_URL"},
		{web: "https://user:pass@ghe.example.com", wantErrorMentioned: "RUNQUILL_GITHUB_URL"},
		{web: "https://ghe.example.com/api/v3", wantErrorMentioned: "RUNQUILL_GITHUB_API_URL"},
		{web: "https://ghe.example.com?x=1", wantErrorMentioned: "RUNQUILL_GITHUB_URL"},
		{web: "https://ghe.example.com#top", wantErrorMentioned: "RUNQUILL_GITHUB_URL"},
		{web: "https://ghe.example.com:0", wantErrorMentioned: "RUNQUILL_GITHUB_URL"},
		{web: "https://ghe.example.com:", wantErrorMentioned: "RUNQUILL_GITHUB_URL"},
		{web: "https://ghe.example.com", api: "http://api.ghe.example.com", wantErrorMentioned: "RUNQUILL_GITHUB_API_URL"},
		{web: "https://ghe.example.com", api: "https://ghe.example.com/api/../v3", wantErrorMentioned: "RUNQUILL_GITHUB_API_URL"},
		{web: "https://ghe.example.com", api: "https://ghe.example.com/api/v3?x", wantErrorMentioned: "RUNQUILL_GITHUB_API_URL"},
	} {
		t.Run(test.web+" "+test.api, func(t *testing.T) {
			got, err := parseGitHubEndpoints(test.web, test.api)
			if test.wantErrorMentioned != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErrorMentioned) {
					t.Fatalf("got %+v, %v; want an error naming %s", got, err, test.wantErrorMentioned)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.webURL() != test.wantWeb || got.apiURL() != test.wantAPI || got.env() != test.wantEnv ||
				(got == githubEndpoints{}) != test.wantDefaultConfig {
				t.Fatalf("got web %q, API %q, env %q (%+v)", got.webURL(), got.apiURL(), got.env(), got)
			}
		})
	}
}

// TestGitHubDefaultEndpointsUnchanged guards the URLs earlier releases used when RUNQUILL_GITHUB_URL is unset.
func TestGitHubDefaultEndpointsUnchanged(t *testing.T) {
	setTestRunEnv(t)
	t.Setenv(githubURLEnv, "")
	t.Setenv(githubAPIURLEnv, "")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	api, err := cfg.github()
	if err != nil {
		t.Fatal(err)
	}
	if api.base != "https://api.github.com" || api.webURL() != "https://github.com" ||
		api.installationURL(5) != "https://github.com/settings/installations/5" {
		t.Fatalf("default GitHub URLs changed: %q, %q, %q", api.base, api.webURL(), api.installationURL(5))
	}
	api.organization = true
	if got := api.installationURL(5); got != "https://github.com/organizations/owner/settings/installations/5" {
		t.Fatalf("organization installation URL: %s", got)
	}
	j := job{id: 42, repository: "owner/repo", route: "runquill-90-1-build"}
	if got := jobURL(j); got != "https://github.com/owner/repo/actions/runs/90/job/42" {
		t.Fatalf("default job URL: %s", got)
	}
	var zero githubEndpoints
	if zero.env() != "" || zero.webURL() != "https://github.com" || zero.apiURL() != githubAPIBase {
		t.Fatalf("zero endpoints: %q, %q, %q", zero.env(), zero.webURL(), zero.apiURL())
	}
}

func TestLoadConfigRejectsInvalidGitHubURL(t *testing.T) {
	setTestRunEnv(t)
	for name, value := range map[string]string{
		githubURLEnv:    "http://ghe.example.com",
		githubAPIURLEnv: "ftp://ghe.example.com/api/v3",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, value)
			if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("loadConfig accepted %s=%s: %v", name, value, err)
			}
			if _, err := loadPanelOAuthConfigFor(t); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("panel configuration accepted %s=%s: %v", name, value, err)
			}
			if got := configuredGitHubURL(); got != "https://github.com" {
				t.Fatalf("job links with an invalid %s: %s", name, got)
			}
		})
	}
}

func loadPanelOAuthConfigFor(t *testing.T) (panelOAuthConfig, error) {
	t.Helper()
	t.Setenv("RUNQUILL_PANEL_URL", "http://127.0.0.1:8081")
	t.Setenv("RUNQUILL_PANEL_GITHUB_CLIENT_ID", "test-client")
	t.Setenv("RUNQUILL_PANEL_GITHUB_CLIENT_SECRET", "test-secret")
	return loadPanelOAuthConfig()
}

// enterpriseServer is a GitHub Enterprise Server stand-in: the web root at its URL and the REST API
// under /api/v3. It records the paths it served.
type enterpriseServer struct {
	*httptest.Server
	mu    sync.Mutex
	paths []string
}

func newEnterpriseServer(t *testing.T, routes map[string]string) *enterpriseServer {
	t.Helper()
	ghes := &enterpriseServer{}
	var self *httptest.Server
	ghes.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ghes.mu.Lock()
		ghes.paths = append(ghes.paths, r.Method+" "+r.URL.Path)
		ghes.mu.Unlock()
		body, ok := routes[r.Method+" "+r.URL.Path]
		if !ok {
			t.Errorf("unexpected GitHub Enterprise Server request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		body = strings.ReplaceAll(body, "{server}", self.URL)
		if link, found := strings.CutPrefix(body, "LINK "); found {
			header, rest, _ := strings.Cut(link, "\n")
			w.Header().Set("Link", header)
			body = rest
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}))
	self = ghes.Server
	t.Cleanup(ghes.Close)
	return ghes
}

func (ghes *enterpriseServer) served() []string {
	ghes.mu.Lock()
	defer ghes.mu.Unlock()
	return append([]string(nil), ghes.paths...)
}

func TestGitHubEnterpriseServerAPI(t *testing.T) {
	ghes := newEnterpriseServer(t, map[string]string{
		"GET /api/v3/app":                                `{"slug":"runquill-test"}`,
		"GET /api/v3/users/owner/installation":           `{"id":7,"account":{"id":3,"login":"owner","type":"User"}}`,
		"POST /api/v3/app/installations/7/access_tokens": `{"token":"ghs-test","expires_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`,
		"GET /api/v3/installation/repositories": "LINK <{server}/api/v3/installation/repositories?per_page=100&page=2>; rel=\"next\"\n" +
			`{"repositories":[]}`,
	})
	setTestRunEnv(t)
	t.Setenv(githubURLEnv, ghes.URL+"/")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	api, err := cfg.github()
	if err != nil {
		t.Fatal(err)
	}
	api.client = ghes.Client()
	if api.base != ghes.URL+"/api/v3" || api.webURL() != ghes.URL {
		t.Fatalf("GitHub Enterprise Server roots: API %q, web %q", api.base, api.webURL())
	}
	if got := api.installationURL(7); got != ghes.URL+"/settings/installations/7" {
		t.Fatalf("installation URL: %s", got)
	}
	jwt, err := api.jwt(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var app struct{ Slug string }
	if err := api.request(t.Context(), http.MethodGet, "/app", jwt, nil, &app); err != nil || app.Slug != "runquill-test" {
		t.Fatalf("App request: %+v, %v", app, err)
	}
	inst, err := api.installation(t.Context(), jwt)
	if err != nil || inst.ID != 7 {
		t.Fatalf("installation: %+v, %v", inst, err)
	}
	token, err := api.mintToken(t.Context(), jwt, inst.ID, map[string]any{"permissions": map[string]string{"actions": "read"}})
	if err != nil || token.Token != "ghs-test" {
		t.Fatalf("installation token: %+v, %v", token, err)
	}
	// The poller follows pagination links only to the configured API root, here with its /api/v3 prefix.
	p := &poller{github: api, cache: make(map[string]pollPage)}
	p.token.Token = token.Token
	page, err := p.page(t.Context(), "/installation/repositories?per_page=100", "repositories")
	if err != nil || page.next != "/installation/repositories?per_page=100&page=2" {
		t.Fatalf("pagination through the API prefix: %+v, %v", page.next, err)
	}
	for _, path := range ghes.served() {
		if !strings.Contains(path, " /api/v3/") {
			t.Errorf("API request outside /api/v3: %s", path)
		}
	}

	t.Setenv(githubAPIURLEnv, ghes.URL+"/custom/api")
	cfg, err = loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if api, err := cfg.github(); err != nil || api.base != ghes.URL+"/custom/api" || api.webURL() != ghes.URL {
		t.Fatalf("API URL override: %+v, %v", api, err)
	}
}

func TestJobURLFollowsGitHubURL(t *testing.T) {
	j := job{id: 42, repository: "owner/repo", route: "runquill-90-1-build"}
	t.Setenv(githubURLEnv, "https://ghe.example.com")
	if got := jobURL(j); got != "https://ghe.example.com/owner/repo/actions/runs/90/job/42" {
		t.Fatalf("GitHub Enterprise Server job URL: %s", got)
	}
	t.Setenv(githubURLEnv, "")
	if got := jobURL(j); got != "https://github.com/owner/repo/actions/runs/90/job/42" {
		t.Fatalf("default job URL: %s", got)
	}
}

func TestPanelSignInWithGitHubEnterpriseServer(t *testing.T) {
	ghes := newEnterpriseServer(t, map[string]string{
		"POST /login/oauth/access_token": `{"access_token":"ephemeral-github-token"}`,
		"GET /api/v3/user":               `{"id":101,"login":"fleet-admin"}`,
		"GET /api/v3/users/octocat":      `{"id":583231,"login":"octocat","type":"User"}`,
	})
	path := filepath.Join(t.TempDir(), "queue.sqlite3")
	q, err := openQueue(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.close)
	t.Setenv(githubURLEnv, ghes.URL)
	cfg, err := loadPanelOAuthConfigFor(t)
	if err != nil {
		t.Fatal(err)
	}
	cfg.bootstrapID = 101
	access, err := newPanelAccess(t.Context(), q.DB, cfg)
	if err != nil {
		t.Fatal(err)
	}
	access.oauth.Transport = ghes.Client().Transport
	handler := panelHandler(newPanel(config{}), access)

	redirect := httptest.NewRecorder()
	handler.ServeHTTP(redirect, httptest.NewRequest(http.MethodGet, access.cfg.origin+"/auth/github", nil))
	location := redirect.Header().Get("Location")
	if redirect.Code != http.StatusFound || !strings.HasPrefix(location, ghes.URL+"/login/oauth/authorize?") {
		t.Fatalf("sign-in redirect: HTTP %d to %s", redirect.Code, location)
	}
	authorize, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	callback := httptest.NewRequest(http.MethodGet, access.cfg.origin+"/auth/github/callback?code=test&state="+authorize.Query().Get("state"), nil)
	callback.AddCookie(redirect.Result().Cookies()[0])
	result := httptest.NewRecorder()
	handler.ServeHTTP(result, callback)
	if result.Code != http.StatusSeeOther || result.Header().Get("Location") != "/" {
		t.Fatalf("sign-in callback: HTTP %d to %s", result.Code, result.Header().Get("Location"))
	}
	id, login, err := access.lookupGitHubUser(t.Context(), "octocat")
	if err != nil || id != 583231 || login != "octocat" {
		t.Fatalf("user lookup: %d %q %v", id, login, err)
	}
	want := []string{"POST /login/oauth/access_token", "GET /api/v3/user", "GET /api/v3/users/octocat"}
	if got := ghes.served(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("GitHub Enterprise Server requests: %v", got)
	}
}

func TestSetupRecordsGitHubEnterpriseServer(t *testing.T) {
	ghes, err := parseGitHubEndpoints("https://ghe.example.com", "")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	env := setupEnvironment("owner", 123, "", "") + ghes.env()
	if err := os.WriteFile(filepath.Join(dir, setupEnvFile), []byte(env), 0600); err != nil {
		t.Fatal(err)
	}
	// Setup stops before it reads the key or calls GitHub when the directory belongs to another instance.
	for _, opts := range []setupOptions{{}, {github: githubEndpoints{web: "https://other.example.com"}}} {
		err := setup(t.Context(), io.Discard, dir, nil, opts.github.apiURL(), opts)
		if err == nil || !strings.Contains(err.Error(), "https://ghe.example.com") {
			t.Fatalf("setup with %+v accepted a directory for another GitHub instance: %v", opts.github, err)
		}
	}
	err = setup(t.Context(), io.Discard, dir, nil, ghes.apiURL(), setupOptions{github: ghes})
	if err == nil || !strings.Contains(err.Error(), "setup key") {
		t.Fatalf("setup with the matching instance should continue to the key: %v", err)
	}
}
