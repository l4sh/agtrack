package web

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// markdownGet fetches the export with the token header (or a cookie, or
// nothing) and returns the response with its body read.
func markdownGet(t *testing.T, url, token string, cookie *http.Cookie) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if token != "" {
		req.Header.Set("X-Agtrack-Token", token)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestMarkdownExportRequiresToken(t *testing.T) {
	base, _, cancel, _ := start(t, time.Hour)
	defer cancel()
	u := base + "/api/spec/orbiter:api%2Fauth/markdown"
	cases := []struct {
		name   string
		url    string
		token  string
		cookie *http.Cookie
		host   string
		want   int
	}{
		{"no token", u, "", nil, "", 403},
		{"wrong token", u, "nope", nil, "", 403},
		{"query token only", u + "?t=tok", "", nil, "", 403},

		{"header token", u, "tok", nil, "", 200},
		{"a cookie is not a token", u, "", &http.Cookie{Name: "agtrack_session_" + strings.TrimPrefix(base[strings.LastIndex(base, ":"):], ":"), Value: "tok"}, "", 403},
		{"other spec", base + "/api/spec/other/markdown", "tok", nil, "", 404},
		{"post is not an export", u, "tok", nil, "", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.want == 0 {
				got, _ := do(t, "POST", c.url, "", c.token, "application/json", `{}`)
				if got != http.StatusNotFound {
					t.Fatalf("POST status %d, want 404", got)
				}
				return
			}
			resp, body := markdownGet(t, c.url, c.token, c.cookie)
			if resp.StatusCode != c.want {
				t.Fatalf("status %d, want %d: %s", resp.StatusCode, c.want, body)
			}
		})
	}
	// DNS rebinding: a foreign Host is refused before authentication.
	if got, _ := do(t, "GET", u, "evil.example:80", "tok", "", ""); got != 403 {
		t.Fatalf("rebinding host: %d", got)
	}
}

func TestMarkdownExportHeaders(t *testing.T) {
	base, _, cancel, _ := start(t, time.Hour)
	defer cancel()
	u := base + "/api/spec/orbiter:api%2Fauth/markdown"
	resp, body := markdownGet(t, u, "tok", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	want := map[string]string{
		"Content-Type":            "text/markdown; charset=utf-8",
		"Content-Disposition":     `attachment; filename="auth-r4.md"`,
		"Cache-Control":           "no-store",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": CSP,
	}
	for k, v := range want {
		if got := resp.Header.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Error("no CORS headers, ever")
	}
	if body != "<!-- agtrack:id grace-policy -->\n# Auth\n" {
		t.Errorf("body %q", body)
	}
	// rev and pins select the revision and drop the pin lines.
	resp, body = markdownGet(t, u+"?rev=2&pins=0", "tok", nil)
	if resp.StatusCode != 200 || body != "# Auth\n" || resp.Header.Get("Content-Disposition") != `attachment; filename="auth-r2.md"` {
		t.Errorf("rev=2&pins=0: %d %q %q", resp.StatusCode, body, resp.Header.Get("Content-Disposition"))
	}
	for _, q := range []string{"?rev=0", "?rev=x", "?rev=-1", "?pins=2", "?pins=yes"} {
		if resp, body := markdownGet(t, u+q, "tok", nil); resp.StatusCode != 400 {
			t.Errorf("%s: %d %s", q, resp.StatusCode, body)
		}
	}
	if resp, _ := markdownGet(t, u+"?rev=12", "tok", nil); resp.StatusCode != 404 {
		t.Errorf("unknown revision: %d", resp.StatusCode)
	}
}

func TestMarkdownExportFilename(t *testing.T) {
	// Even a slug that escaped validation cannot inject into the header:
	// only [a-z0-9-] and the revision number reach the file name.
	f := &fake{exportSlug: "Evil\"\r\nX-Injected: 1;../a"}
	base, _, cancel, _ := startWith(t, f, time.Hour)
	defer cancel()
	resp, body := markdownGet(t, base+"/api/spec/orbiter:api%2Fauth/markdown?rev=3", "tok", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Content-Disposition"); got != `attachment; filename="-vil------njected--1----a-r3.md"` {
		t.Errorf("Content-Disposition %q", got)
	}
	if resp.Header.Get("X-Injected") != "" {
		t.Error("header injected")
	}
	for _, s := range []string{"auth", "auth-v2", "a1-b2"} {
		if got := safeSlug(s); got != s {
			t.Errorf("safeSlug(%q) = %q", s, got)
		}
	}
	if got := safeSlug(""); got != "spec" {
		t.Errorf("empty slug: %q", got)
	}
}
