package app

import (
	"fmt"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
)

const (
	// githubURLEnv is the web URL of the GitHub instance: github.com, or a GitHub Enterprise Server host.
	githubURLEnv = "RUNQUILL_GITHUB_URL"
	// githubAPIURLEnv overrides the REST API URL derived from githubURLEnv.
	githubAPIURLEnv  = "RUNQUILL_GITHUB_API_URL"
	defaultGitHubURL = "https://github.com"
)

// githubEndpoints are the web and REST API roots of the GitHub instance Runquill works with.
// The zero value, and empty fields, mean github.com, so code that never sets them keeps its
// github.com URLs.
type githubEndpoints struct {
	// web and api are the configured roots without a trailing slash, or empty when unset.
	web, api string
}

// webURL is where people sign in, create and install the App, and open jobs.
func (e githubEndpoints) webURL() string {
	if e.web == "" {
		return defaultGitHubURL
	}
	return e.web
}

// apiURL is the REST API root: api.github.com for github.com, and /api/v3 on any other host.
func (e githubEndpoints) apiURL() string {
	switch {
	case e.api != "":
		return e.api
	case e.web == "" || e.web == defaultGitHubURL:
		return githubAPIBase
	default:
		return e.web + "/api/v3"
	}
}

// same reports whether both select the same web and API roots.
func (e githubEndpoints) same(other githubEndpoints) bool {
	return e.webURL() == other.webURL() && e.apiURL() == other.apiURL()
}

// env returns the .env lines that select these endpoints. github.com needs none.
func (e githubEndpoints) env() string {
	var lines string
	if e.web != "" {
		lines += githubURLEnv + "=" + e.web + "\n"
	}
	if e.api != "" {
		lines += githubAPIURLEnv + "=" + e.api + "\n"
	}
	return lines
}

func githubEndpointsFromEnv() (githubEndpoints, error) {
	return parseGitHubEndpoints(os.Getenv(githubURLEnv), os.Getenv(githubAPIURLEnv))
}

// parseGitHubEndpoints checks RUNQUILL_GITHUB_URL and RUNQUILL_GITHUB_API_URL. Both take HTTPS,
// or HTTP to a loopback host for tests. The web URL has no path; the API URL may have one.
func parseGitHubEndpoints(web, api string) (githubEndpoints, error) {
	var out githubEndpoints
	var err error
	if out.web, err = parseGitHubRoot(githubURLEnv, web, false); err != nil {
		return githubEndpoints{}, err
	}
	if out.api, err = parseGitHubRoot(githubAPIURLEnv, api, true); err != nil {
		return githubEndpoints{}, err
	}
	return out, nil
}

func parseGitHubRoot(name, raw string, withPath bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	invalid := fmt.Errorf("%s must be an HTTPS URL, or an HTTP URL of a loopback host, without credentials, query or fragment", name)
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || strings.ContainsAny(raw, "#$\\'\"` ") ||
		(u.Scheme != "https" && !(u.Scheme == "http" && isPanelLoopback(u.Hostname()))) {
		return "", invalid
	}
	host := strings.ToLower(u.Host)
	if strings.HasSuffix(host, ":") {
		return "", fmt.Errorf("%s has an invalid port", name)
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("%s has an invalid port", name)
		}
		if u.Scheme == "https" && n == 443 || u.Scheme == "http" && n == 80 {
			host = strings.TrimSuffix(host, ":"+port)
		}
	}
	root := strings.TrimSuffix(u.EscapedPath(), "/")
	if root != "" && !withPath {
		return "", fmt.Errorf("%s must not have a path; set %s for an API URL that differs from %s/api/v3", name, githubAPIURLEnv, name)
	}
	if root != "" && path.Clean(root) != root {
		return "", invalid
	}
	return u.Scheme + "://" + host + root, nil
}

// webURL is the web root of the GitHub instance the App is registered on.
func (g *github) webURL() string {
	return githubEndpoints{web: g.web}.webURL()
}

// configuredGitHubURL is the web root of job links in status output and the panel. The commands that
// call GitHub refuse an invalid RUNQUILL_GITHUB_URL when they start, so an invalid value falls back to
// github.com here.
func configuredGitHubURL() string {
	endpoints, err := githubEndpointsFromEnv()
	if err != nil {
		return defaultGitHubURL
	}
	return endpoints.webURL()
}
