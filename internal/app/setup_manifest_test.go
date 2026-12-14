package app

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

type manifestTestOutput chan string

func (o manifestTestOutput) Write(p []byte) (int, error) {
	o <- string(p)
	return len(p), nil
}

func TestRegisterManifestApp(t *testing.T) {
	for _, test := range []struct {
		name, owner, accountType, action, permission string
		opts                                         setupOptions
		// ghes serves GitHub Enterprise Server from the test server: the web root and the API under /api/v3.
		ghes bool
	}{
		{"personal", "alice", "User", "/settings/apps/new", "administration", setupOptions{}, false},
		{"organization", "team", "Organization", "/organizations/team/settings/apps/new", "administration", setupOptions{organization: "team"}, false},
		{"organization group", "team", "Organization", "/organizations/team/settings/apps/new", organizationRunnerPermission, setupOptions{organization: "team", runnerGroupID: 12}, false},
		{"enterprise server", "alice", "User", "/settings/apps/new", "administration", setupOptions{}, true},
		{"enterprise server organization", "team", "Organization", "/organizations/team/settings/apps/new", "administration", setupOptions{organization: "team"}, true},
	} {
		for _, migrate := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s migrate=%t", test.name, migrate), func(t *testing.T) {
				testRegisterManifestApp(t, test.opts, migrate, test.ghes, test.owner, test.accountType, test.action, test.permission)
			})
		}
	}
}

func TestMigrationPermissions(t *testing.T) {
	if got := manifestPermissions("administration", false); !reflect.DeepEqual(got, map[string]string{"actions": "read", "administration": "write"}) {
		t.Fatalf("default manifest permissions: %v", got)
	}
	if setupMigrate(t.Context()) || !setupMigrate(withSetupMigrate(t.Context(), true)) {
		t.Fatal("the migrate opt-in must default to off and follow the context")
	}
	var inst githubInstallation
	inst.Permissions = map[string]string{"contents": "read", "workflows": "write", "administration": "write"}
	if got := missingMigrationPermissions(inst); !reflect.DeepEqual(got, []string{"contents", "pull_requests"}) {
		t.Fatalf("missing permissions: %v", got)
	}
	inst.Permissions["contents"], inst.Permissions["pull_requests"] = "write", "write"
	if got := missingMigrationPermissions(inst); len(got) != 0 {
		t.Fatalf("missing permissions: %v", got)
	}
}

func testRegisterManifestApp(t *testing.T, opts setupOptions, migrate, ghes bool, owner, accountType, action, permission string) {
	converting := make(chan struct{}, 1)
	finish := make(chan struct{})
	prefix := ""
	if ghes {
		prefix = "/api/v3"
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != prefix+"/app-manifests/test-code/conversions" {
			t.Errorf("unexpected conversion request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Error("manifest conversion received an authorization header")
		}
		converting <- struct{}{}
		select {
		case <-finish:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"id":123,"slug":"runquill-test","pem":"fixture-key","owner":{"login":%q,"type":%q}}`, owner, accountType)
	}))
	defer api.Close()
	apiBase, web := api.URL, "https://github.com"
	if ghes {
		var err error
		if opts.github, err = parseGitHubEndpoints(api.URL, ""); err != nil {
			t.Fatal(err)
		}
		apiBase, web = opts.github.apiURL(), api.URL
		if apiBase != api.URL+"/api/v3" {
			t.Fatalf("GitHub Enterprise Server API URL: %s", apiBase)
		}
	}
	ctx, cancel := context.WithTimeout(withSetupMigrate(t.Context(), migrate), 5*time.Second)
	defer cancel()
	output := make(manifestTestOutput, 2)
	apps := make(chan manifestApp, 1)
	errs := make(chan error, 1)
	go func() {
		app, err := registerManifestApp(ctx, output, api.Client(), apiBase, opts)
		apps <- app
		errs <- err
	}()

	var browserURL string
	select {
	case line := <-output:
		browserURL = strings.Fields(line)[1]
	case err := <-errs:
		t.Fatalf("setup stopped before opening the browser: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	browser, base := setupBrowser(t, browserURL)
	request := func(method, address, host string) (int, string, http.Header) {
		t.Helper()
		return setupRequest(t, ctx, browser, method, address, host)
	}
	// Another local user can reach the port but has neither the key nor its cookie.
	for _, address := range []string{base, base + "?key=wrong", base + "wizard.css"} {
		if status, _, _ := request(http.MethodGet, address, ""); status != http.StatusUnauthorized {
			t.Fatalf("%s without the key returned HTTP %d", address, status)
		}
	}
	if status, _, _ := request(http.MethodGet, browserURL, "setup.invalid"); status != http.StatusBadRequest {
		t.Fatalf("wrong Host accepted with HTTP %d", status)
	}
	status, page, headers := request(http.MethodGet, browserURL, "")
	if status != http.StatusOK || headers.Get("Cache-Control") != "no-store" || headers.Get("Referrer-Policy") != "no-referrer" ||
		!strings.Contains(headers.Get("Content-Security-Policy"), "form-action 'self' "+web+";") {
		t.Fatalf("setup page has HTTP %d and headers %v", status, headers)
	}
	form := regexp.MustCompile(`action="` + regexp.QuoteMeta(web+action) + `\?state=([a-zA-Z0-9_-]+)"`).FindStringSubmatch(page)
	field := regexp.MustCompile(`name="manifest" value="([^"]+)"`).FindStringSubmatch(page)
	if len(form) != 2 || len(form[1]) < 22 || len(field) != 2 {
		t.Fatalf("could not find the registration form, token, and manifest: %s", page)
	}
	var manifest struct {
		Public         *bool
		RedirectURL    string                 `json:"redirect_url"`
		HookAttributes struct{ Active *bool } `json:"hook_attributes"`
		Permissions    map[string]string      `json:"default_permissions"`
	}
	if err := json.Unmarshal([]byte(html.UnescapeString(field[1])), &manifest); err != nil {
		t.Fatal(err)
	}
	permissions := map[string]string{"actions": "read", permission: "write"}
	if migrate {
		permissions["contents"], permissions["pull_requests"], permissions["workflows"] = "write", "write", "write"
	}
	if manifest.Public == nil || *manifest.Public || manifest.HookAttributes.Active == nil || *manifest.HookAttributes.Active ||
		manifest.RedirectURL != base+"callback" || strings.Contains(page, "migration pull requests") != migrate ||
		!reflect.DeepEqual(manifest.Permissions, permissions) {
		t.Fatalf("unexpected App configuration: %+v", manifest)
	}
	callback := manifest.RedirectURL + "?" + url.Values{"code": {"test-code"}, "state": {form[1]}}.Encode()
	// Even with the state, a callback without the cookie cannot register another App.
	if status, _, _ := setupRequest(t, ctx, &http.Client{Timeout: 2 * time.Second}, http.MethodGet, callback, ""); status != http.StatusUnauthorized {
		t.Fatalf("callback without the setup cookie returned HTTP %d", status)
	}
	if status, _, _ := request(http.MethodGet, manifest.RedirectURL+"?code=test-code&state=wrong", ""); status != http.StatusBadRequest {
		t.Fatalf("wrong state accepted with HTTP %d", status)
	}
	if status, _, _ := request(http.MethodHead, callback, ""); status != http.StatusMethodNotAllowed {
		t.Fatalf("HEAD callback accepted with HTTP %d", status)
	}

	type response struct {
		res *http.Response
		err error
	}
	responses := make(chan response, 1)
	go func() {
		res, err := browser.Get(callback)
		responses <- response{res, err}
	}()
	select {
	case <-converting:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if status, _, _ := request(http.MethodGet, callback, ""); status != http.StatusConflict {
		t.Fatalf("duplicate conversion accepted with HTTP %d", status)
	}
	close(finish)
	result := <-responses
	if result.err != nil {
		t.Fatal(result.err)
	}
	defer result.res.Body.Close()
	body, err := io.ReadAll(result.res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if result.res.StatusCode != http.StatusOK || strings.Contains(string(body), "fixture-key") || strings.Contains(string(body), "test-code") {
		t.Fatalf("unexpected callback result HTTP %d: %s", result.res.StatusCode, body)
	}
	app, err := <-apps, <-errs
	if err != nil || app.ID != 123 || app.Slug != "runquill-test" || app.Owner.Login != owner || app.PEM != "fixture-key" {
		t.Fatalf("manifest conversion returned unexpected credentials or error: %v", err)
	}
}

func TestConcurrentSetupRunsKeepTheirOwnCookies(t *testing.T) {
	defaultKey := setupBrowserKey
	t.Cleanup(func() { setupBrowserKey = defaultKey })
	// One browser opens the links of two setup processes, such as two servers
	// forwarded over SSH. Cookies ignore the port, so both runs share a jar.
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	browser := &http.Client{Jar: jar, Timeout: 2 * time.Second}
	var bases []string
	for _, key := range []string{"first-setup-key-0123456789", "second-setup-key-012345678"} {
		setupBrowserKey = func() string { return key }
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "form") })
		mux.HandleFunc("GET /callback", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "callback") })
		output := make(manifestTestOutput, 2)
		finished := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			_, err := runSetupBrowser(t.Context(), output, listener, mux, "to test", "", finished)
			done <- err
		}()
		t.Cleanup(func() { close(finished); <-done })
		link := strings.Fields(<-output)[1]
		if res, err := browser.Get(link); err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("open %s: %v", link, err)
		} else {
			res.Body.Close()
		}
		bases = append(bases, strings.TrimSuffix(link, "?key="+key))
	}
	for _, base := range bases {
		res, err := browser.Get(base + "callback")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%scallback after opening both setup links: HTTP %d", base, res.StatusCode)
		}
	}
}

// setupBrowser returns a browser with a cookie jar and the setup origin, ending
// in a slash, for a setup link printed by runSetupBrowser.
func setupBrowser(t *testing.T, link string) (*http.Client, string) {
	t.Helper()
	base, key, found := strings.Cut(link, "?key=")
	if !found || len(key) < 26 {
		t.Fatalf("the setup link %q has no key", link)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Jar: jar, Timeout: 2 * time.Second}, base
}

func setupRequest(t *testing.T, ctx context.Context, client *http.Client, method, address, host string) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(body), res.Header
}

func TestConvertManifestCodeKeepsCredentialsOutOfErrors(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "response may contain a PEM", http.StatusUnprocessableEntity)
	}))
	defer api.Close()
	if _, err := convertManifestCode(t.Context(), api.Client(), api.URL, "secret-code"); err == nil ||
		!strings.Contains(err.Error(), "HTTP 422") ||
		strings.Contains(err.Error(), "secret-code") || strings.Contains(err.Error(), "PEM") {
		t.Fatalf("unexpected conversion error: %v", err)
	}
}
