package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The response headers route against a real Caddy that serves a static site
// the way an adopted one is served: a file server behind a subroute with
// its own Cache-Control for assets. The site's route must stay untouched,
// the headers must reach every response of the site's hostnames and no
// other site's, and removing the setting must remove exactly the route.
func TestResponseHeadersRouteOnARealCaddy(t *testing.T) {
	binary := os.Getenv("LIDZA_TEST_CADDY")
	if binary == "" {
		t.Skip("set LIDZA_TEST_CADDY to run against a real Caddy")
	}
	root := t.TempDir()
	for name, body := range map[string]string{"site/index.html": "<h1>site</h1>", "site/assets/app.js": "console.log(1)", "site/_astro/Layout.SQE6YTjN.css": "body{}", "other/index.html": "<h1>other</h1>", "other/_astro/x.css": "p{}"} {
		path := filepath.Join(root, name)
		os.MkdirAll(filepath.Dir(path), 0o755)
		os.WriteFile(path, []byte(body), 0o644)
	}
	admin, port := freePort(t), freePort(t)
	site := func(host, dir string) map[string]any {
		return map[string]any{"match": []any{map[string]any{"host": []string{host, "www." + host}}}, "terminal": true, "handle": []any{map[string]any{"handler": "subroute", "routes": []any{
			map[string]any{"handle": []any{map[string]any{"handler": "vars", "root": filepath.Join(root, dir)}}},
			map[string]any{"match": []any{map[string]any{"path": []string{"/assets/*"}}}, "handle": []any{map[string]any{"handler": "headers", "response": map[string]any{"set": map[string][]string{"Cache-Control": {"public, max-age=31536000"}}}}}},
			map[string]any{"handle": []any{map[string]any{"handler": "file_server"}}},
		}}}}
	}
	config, _ := json.Marshal(map[string]any{
		"admin": map[string]any{"listen": fmt.Sprintf("127.0.0.1:%d", admin)},
		"apps": map[string]any{"http": map[string]any{"servers": map[string]any{"srv0": map[string]any{
			"listen": []string{fmt.Sprintf("127.0.0.1:%d", port)}, "automatic_https": map[string]any{"disable": true},
			"routes": []any{site("site.test", "site"), site("other.test", "other")},
		}}}},
	})
	file := filepath.Join(root, "caddy.json")
	os.WriteFile(file, config, 0o600)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "run", "--config", file)
	cmd.Env = append(os.Environ(), "XDG_DATA_HOME="+filepath.Join(root, "data"), "XDG_CONFIG_HOME="+filepath.Join(root, "config"), "HOME="+root)
	var log strings.Builder
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	caddy := nativeCaddy{cfg: NativeCaddyConfig{Admin: fmt.Sprintf("http://127.0.0.1:%d", admin), Server: "srv0"}, client: &http.Client{Timeout: 10 * time.Second}}
	fetch := func(host, path string) (http.Header, string) {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("http://127.0.0.1:%d%s", port, path), nil)
		req.Host = host
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err, log.String())
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		if res.StatusCode != 200 {
			t.Fatalf("%s%s: HTTP %d", host, path, res.StatusCode)
		}
		return res.Header, string(body)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Caddy did not start:\n" + log.String())
		}
	}
	routes := func() []json.RawMessage {
		t.Helper()
		var out []json.RawMessage
		if _, err := caddy.get(ctx, "/config/apps/http/servers/srv0/routes", &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := routes()
	hosts := []string{"site.test", "www.site.test"}

	// The cache of hashed build files: a year for a file that is there,
	// nothing for one that is missing, for a page, or for another site.
	status := func(host, path string) (int, http.Header) {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("http://127.0.0.1:%d%s", port, path), nil)
		req.Host = host
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode, res.Header
	}
	cache, err := renderAssetCacheRoute("site", hosts, nativeAssetCachePaths["astro"])
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := caddy.publishOwnRoute(ctx, nativeAssetCacheRouteID("site"), cache); err != nil {
			t.Fatal(err, log.String())
		}
	}
	if code, got := status("site.test", "/_astro/Layout.SQE6YTjN.css"); code != 200 || got.Get("Cache-Control") != nativeAssetCacheControl {
		t.Fatalf("a hashed file: HTTP %d, Cache-Control %q", code, got.Get("Cache-Control"))
	}
	if code, got := status("www.site.test", "/_astro/Layout.SQE6YTjN.css"); code != 200 || got.Get("Cache-Control") != nativeAssetCacheControl {
		t.Fatalf("a hashed file on the other hostname: HTTP %d, Cache-Control %q", code, got.Get("Cache-Control"))
	}
	if code, got := status("site.test", "/_astro/missing.css"); code != 404 || got.Get("Cache-Control") != "" {
		t.Fatalf("a missing file: HTTP %d, Cache-Control %q", code, got.Get("Cache-Control"))
	}
	if code, got := status("site.test", "/"); code != 200 || got.Get("Cache-Control") != "" {
		t.Fatalf("the page: HTTP %d, Cache-Control %q", code, got.Get("Cache-Control"))
	}
	if code, got := status("other.test", "/_astro/x.css"); code != 200 || got.Get("Cache-Control") != "" {
		t.Fatalf("another site: HTTP %d, Cache-Control %q", code, got.Get("Cache-Control"))
	}
	if _, got := status("site.test", "/assets/app.js"); got.Get("Cache-Control") != "public, max-age=31536000" {
		t.Fatalf("the site's own Cache-Control for /assets changed: %q", got.Get("Cache-Control"))
	}
	if err := caddy.publishOwnRoute(ctx, nativeAssetCacheRouteID("site"), nil); err != nil {
		t.Fatal(err)
	}
	if _, got := status("site.test", "/_astro/Layout.SQE6YTjN.css"); got.Get("Cache-Control") != "" || len(routes()) != len(before) {
		t.Fatalf("the cache route was not removed cleanly: %q, %d routes", got.Get("Cache-Control"), len(routes()))
	}
	headers := map[string]string{
		"Strict-Transport-Security": "max-age=31536000; includeSubDomains",
		"X-Content-Type-Options":    "nosniff",
		"X-Frame-Options":           "DENY",
		"Referrer-Policy":           "strict-origin-when-cross-origin",
		"Content-Security-Policy":   "default-src 'self'; script-src 'self' https://www.googletagmanager.com; frame-ancestors 'none'",
	}
	if err := caddy.publishResponseHeaders(ctx, "site", hosts, headers); err != nil {
		t.Fatal(err, log.String())
	}
	// Publishing the same set again changes nothing.
	if err := caddy.publishResponseHeaders(ctx, "site", hosts, headers); err != nil {
		t.Fatal(err)
	}
	after := routes()
	if len(after) != len(before)+1 || !jsonEqual(after[1], before[0]) || !jsonEqual(after[2], before[1]) {
		t.Fatalf("the sites' own routes changed:\nbefore %s\nafter %s", before, after)
	}
	for _, request := range [][2]string{{"site.test", "/"}, {"www.site.test", "/"}, {"site.test", "/assets/app.js"}} {
		got, body := fetch(request[0], request[1])
		for name, value := range headers {
			if got.Get(name) != value {
				t.Fatalf("%s%s: %s = %q, want %q", request[0], request[1], name, got.Get(name), value)
			}
		}
		if body == "" {
			t.Fatalf("%s%s served nothing", request[0], request[1])
		}
	}
	// The site's own header for assets is still there, and only there.
	if got, _ := fetch("site.test", "/assets/app.js"); got.Get("Cache-Control") != "public, max-age=31536000" {
		t.Fatalf("the site's Cache-Control was lost: %q", got.Get("Cache-Control"))
	}
	if got, _ := fetch("site.test", "/"); got.Get("Cache-Control") != "" {
		t.Fatalf("Cache-Control leaked to the page: %q", got.Get("Cache-Control"))
	}
	// Another site on the same server gets none of them.
	if got, body := fetch("other.test", "/"); got.Get("X-Frame-Options") != "" || got.Get("Content-Security-Policy") != "" || !strings.Contains(body, "other") {
		t.Fatalf("another site was changed: %v %q", got, body)
	}
	// A changed set replaces the route in place.
	changed := map[string]string{"X-Frame-Options": "SAMEORIGIN"}
	if err := caddy.publishResponseHeaders(ctx, "site", hosts, changed); err != nil {
		t.Fatal(err)
	}
	if got, _ := fetch("site.test", "/"); got.Get("X-Frame-Options") != "SAMEORIGIN" || got.Get("Strict-Transport-Security") != "" || len(routes()) != len(before)+1 {
		t.Fatalf("after the change: %v, %d routes", got, len(routes()))
	}
	// Removing the setting removes the route and nothing else, and removing
	// it again is not an error.
	for i := 0; i < 2; i++ {
		if err := caddy.publishResponseHeaders(ctx, "site", hosts, nil); err != nil {
			t.Fatal(err)
		}
	}
	end := routes()
	if len(end) != len(before) || !jsonEqual(end[0], before[0]) || !jsonEqual(end[1], before[1]) {
		t.Fatalf("the routes are not as they were:\nbefore %s\nend %s", before, end)
	}
	if got, _ := fetch("site.test", "/"); got.Get("X-Frame-Options") != "" {
		t.Fatalf("a header stayed after the removal: %v", got)
	}
}
