package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// verifyRunquill is the Go example in docs/notifications.md and its Korean
// translation, which must show this function exactly.
// BEGIN verifyRunquill
func verifyRunquill(secret string, header http.Header, body []byte, now time.Time) bool {
	timestamp := header.Get("X-Runquill-Timestamp")
	sent, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || now.Sub(time.Unix(sent, 0)).Abs() > 5*time.Minute {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(want), []byte(header.Get("X-Runquill-Signature")))
}

// END verifyRunquill

// notifyDocExamples reads the code blocks marked <!-- verify: LANG --> in a guide.
func notifyDocExamples(t *testing.T, doc string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", doc))
	if err != nil {
		t.Fatal(err)
	}
	examples := make(map[string]string)
	for _, match := range regexp.MustCompile("(?s)<!-- verify: (\\w+) -->\n```\\w+\n(.*?)```\n").FindAllStringSubmatch(string(data), -1) {
		examples[match[1]] = match[2]
	}
	return examples
}

type notifySignedCase struct {
	name                 string
	secret               string
	timestamp, signature string
	body                 []byte
	valid                bool
}

// notifySignedCases signs a real rendered event and tampers with it.
func notifySignedCases(t *testing.T, now time.Time) []notifySignedCase {
	t.Helper()
	const secret = "0123456789abcdef0123"
	sign := func(at time.Time) (string, string, []byte) {
		channel := &webhookChannel{url: "https://hooks.example.com/x", secret: secret, now: func() time.Time { return at }}
		req, err := channel.Render(notifyGoldenMessages()[2], notifyLocaleKorean)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(req.Body)
		return req.Header.Get("X-Runquill-Timestamp"), req.Header.Get("X-Runquill-Signature"), body
	}
	ts, sig, body := sign(now.Add(-time.Minute))
	oldTS, oldSig, oldBody := sign(now.Add(-10 * time.Minute))
	tampered := []byte(strings.Replace(string(body), "acme/app", "acme/other", 1))
	return []notifySignedCase{
		{"valid", secret, ts, sig, body, true},
		{"changed body", secret, ts, sig, tampered, false},
		{"old timestamp", secret, oldTS, oldSig, oldBody, false},
		{"moved timestamp", secret, strconv.FormatInt(now.Unix(), 10), sig, body, false},
		{"wrong secret", "another secret value", ts, sig, body, false},
		{"no signature", secret, ts, "", body, false},
	}
}

func TestNotifyWebhookVerificationExamples(t *testing.T) {
	source, err := os.ReadFile("notify_webhook_doc_test.go")
	if err != nil {
		t.Fatal(err)
	}
	_, function, _ := strings.Cut(string(source), "// BEGIN verifyRunquill\n")
	function, _, _ = strings.Cut(function, "\n// END verifyRunquill")
	for _, doc := range []string{"notifications.md", "notifications.ko.md"} {
		examples := notifyDocExamples(t, doc)
		if examples["go"] != function {
			t.Errorf("%s: the Go example differs from verifyRunquill in notify_webhook_doc_test.go:\n%s", doc, examples["go"])
		}
		if len(examples) != 3 {
			t.Errorf("%s has examples for %d languages, want go, python and node", doc, len(examples))
		}
	}
	now := time.Now()
	cases := notifySignedCases(t, now)
	for _, c := range cases {
		header := http.Header{"X-Runquill-Timestamp": {c.timestamp}, "X-Runquill-Signature": {c.signature}}
		if got := verifyRunquill(c.secret, header, c.body, now); got != c.valid {
			t.Errorf("Go %s: %v", c.name, got)
		}
	}

	examples := notifyDocExamples(t, "notifications.md")
	input, _ := json.Marshal(func() []map[string]any {
		var out []map[string]any
		for _, c := range cases {
			out = append(out, map[string]any{"secret": c.secret, "timestamp": c.timestamp, "signature": c.signature,
				"body": string(c.body), "now": now.Unix()})
		}
		return out
	}())
	want := make([]bool, len(cases))
	for i, c := range cases {
		want[i] = c.valid
	}
	for _, runtime := range []struct {
		lang, command, harness string
		args                   []string
	}{
		{"python", "python3", `
import json, sys
for case in json.load(sys.stdin):
    headers = {"X-Runquill-Timestamp": case["timestamp"], "X-Runquill-Signature": case["signature"]}
    print(json.dumps(verify_runquill(case["secret"].encode(), headers, case["body"].encode(), now=case["now"])))
`, []string{"-I"}},
		{"node", "node", `
const cases = JSON.parse(require("node:fs").readFileSync(0, "utf8"));
for (const c of cases) {
  const headers = {"x-runquill-timestamp": c.timestamp, "x-runquill-signature": c.signature};
  console.log(JSON.stringify(verifyRunquill(c.secret, headers, Buffer.from(c.body), c.now * 1000)));
}
`, nil},
	} {
		t.Run(runtime.lang, func(t *testing.T) {
			path, err := exec.LookPath(runtime.command)
			if err != nil {
				t.Skipf("%s is not installed", runtime.command)
			}
			script := filepath.Join(t.TempDir(), "verify")
			if err := os.WriteFile(script, []byte(examples[runtime.lang]+runtime.harness), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), path, append(runtime.args, script)...)
			cmd.Stdin = strings.NewReader(string(input))
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			lines := strings.Fields(string(out))
			if len(lines) != len(want) {
				t.Fatalf("output %q", out)
			}
			for i, line := range lines {
				if (line == "true") != want[i] {
					t.Errorf("%s %s: %s", runtime.lang, cases[i].name, line)
				}
			}
		})
	}
}
