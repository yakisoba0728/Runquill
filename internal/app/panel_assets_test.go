package app

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/yakisoba0728/Runquill/internal/webui"
)

func TestPanelRoutes(t *testing.T) {
	q, err := openQueue(filepath.Join(t.TempDir(), "queue.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.close)
	access := panelAccessForTest(t, q)
	assets := webui.Panel()
	page, err := fs.ReadFile(assets, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	files, err := fs.Glob(assets, "assets/*")
	if err != nil || len(files) == 0 {
		t.Fatalf("panel assets: %v, %v", files, err)
	}
	for _, mode := range []string{"demo", "live"} {
		t.Run(mode, func(t *testing.T) {
			demo := mode == "demo"
			var panel *panelState
			var auth *panelAccess
			if !demo {
				panel, auth = newPanel(config{}), access
			}
			server := panelHTTPServer(panel, auth)
			get := func(path string, status int) *httptest.ResponseRecorder {
				t.Helper()
				rec := httptest.NewRecorder()
				server.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, access.cfg.origin+path, nil))
				if rec.Code != status {
					t.Errorf("%s: got HTTP %d, want %d", path, rec.Code, status)
				}
				for header, want := range map[string]string{
					"Cache-Control":           "no-store",
					"Content-Security-Policy": "default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'",
					"Referrer-Policy":         "no-referrer",
					"X-Content-Type-Options":  "nosniff",
				} {
					if got := rec.Header().Get(header); got != want {
						t.Errorf("%s: %s = %q, want %q", path, header, got, want)
					}
				}
				return rec
			}
			wantPage := strings.Replace(string(page), `data-mode="demo"`, `data-mode="`+mode+`"`, 1)
			if rec := get("/", 200); rec.Body.String() != wantPage || !strings.Contains(wantPage, `data-mode="`+mode+`"`) {
				t.Error("root did not serve the embedded panel page in the requested mode")
			}
			get("/theme.js", 200)
			for _, file := range files {
				status := http.StatusOK
				if !demo && strings.HasPrefix(file, "assets/demo-") {
					status = http.StatusNotFound
				}
				get("/"+file, status)
			}
			for _, path := range []string{"/assets/app.js", "/assets/panel-.js", "/assets/chunk-abc.map", "/assets/..%2Ftheme.js"} {
				get(path, 400)
			}
			// Panel v1's files and routes are gone; its hash addresses are rewritten by the page.
			for _, path := range []string{"/assets/chunk-missing.js", "/app.js", "/i18n.js", "/panel.css", "/demo.js",
				"/views/queue.js", "/demo/jobs.js", "/index.html", "/wizard.js"} {
				get(path, 404)
			}
			if demo {
				get("/api/me", 404)
			} else {
				get("/api/me", 401)
			}
		})
	}
}

// A RUNQUILL_PANEL_V2 left from the v1 opt-out is ignored with one warning, so
// an upgraded manager still starts and serves the panel.
func TestPanelIgnoresRetiredVersionSetting(t *testing.T) {
	for _, value := range []string{"", "0", "false", "invalid"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("RUNQUILL_PANEL_V2", value)
			logs := captureLogs(t)
			server := panelHTTPServer(nil, nil)
			if got, want := strings.Count(logs.String(), "RUNQUILL_PANEL_V2 is no longer used"), min(len(value), 1); got != want {
				t.Errorf("logged the warning %d times, want %d:\n%s", got, want, logs.String())
			}
			for path, want := range map[string]int{"/": http.StatusOK, "/app.js": http.StatusNotFound} {
				rec := httptest.NewRecorder()
				server.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil))
				if rec.Code != want {
					t.Errorf("GET %s: got HTTP %d, want %d", path, rec.Code, want)
				}
			}
		})
	}
}

func TestPanelEmbeddedReferences(t *testing.T) {
	assets := webui.Panel()
	htmlRef := regexp.MustCompile(`\b(?:src|href)=["']\./([^"']+)["']`)
	chunkRef := regexp.MustCompile(`\./((?:panel|chunk|demo)-[A-Za-z0-9_-]+\.(?:js|css))`)
	scripts := regexp.MustCompile(`(?i)<script\b[^>]*>`)
	scriptSource := regexp.MustCompile(`(?i)\ssrc\s*=`)
	inlineStyle := regexp.MustCompile(`(?i)<style\b|\sstyle\s*=`)
	demoChunk := false
	if err := fs.WalkDir(assets, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		source, err := fs.ReadFile(assets, name)
		if err != nil {
			return err
		}
		pattern, dir := chunkRef, "assets/"
		if name == "index.html" {
			pattern, dir = htmlRef, ""
			if inlineStyle.Match(source) {
				t.Error("index.html contains inline style")
			}
			for _, script := range scripts.FindAll(source, -1) {
				if !scriptSource.Match(script) {
					t.Error("index.html contains inline script")
				}
			}
		}
		for _, match := range pattern.FindAllStringSubmatch(string(source), -1) {
			if _, err := fs.Stat(assets, dir+match[1]); err != nil {
				t.Errorf("%s refers to %s: %v", name, dir+match[1], err)
			}
		}
		if strings.HasPrefix(name, "assets/demo-") {
			demoChunk = true
		} else if strings.Contains(string(source), "runquill-demo-") {
			t.Errorf("%s contains sample fixtures outside a demo chunk", name)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !demoChunk {
		t.Error("the panel has no embedded demo chunk")
	}
}
