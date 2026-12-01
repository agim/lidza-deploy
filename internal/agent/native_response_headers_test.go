package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestResponseHeadersAcceptOnlyBrowserPolicyHeaders(t *testing.T) {
	got, err := normalizeResponseHeaders(map[string]string{"x-frame-options": " DENY ", "Strict-Transport-Security": "max-age=31536000", "Referrer-Policy": "  "})
	if err != nil || len(got) != 2 || got["X-Frame-Options"] != "DENY" || got["Strict-Transport-Security"] != "max-age=31536000" {
		t.Fatalf("%v %v", got, err)
	}
	for name, set := range map[string]map[string]string{
		"a header that changes delivery": {"Set-Cookie": "a=b"},
		"a caching header":               {"Cache-Control": "no-store"},
		"a value with a line break":      {"X-Frame-Options": "DENY\r\nSet-Cookie: a=b"},
		"a value that is not ASCII":      {"Referrer-Policy": "no\u00e9referrer"},
		"a value that is too long":       {"Content-Security-Policy": strings.Repeat("a", nativeResponseHeaderMaxValue+1)},
		"the same header twice":          {"X-Frame-Options": "DENY", "x-frame-options": "SAMEORIGIN"},
	} {
		if _, err := normalizeResponseHeaders(set); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
}

// startRealCaddy runs the Caddy named by LIDZA_TEST_CADDY with an admin API
// and one empty HTTP server "srv0"; the test is skipped without it.
func startRealCaddy(t *testing.T) (admin string, port int) {
	t.Helper()
	binary := os.Getenv("LIDZA_TEST_CADDY")
	if binary == "" {
		t.Skip("set LIDZA_TEST_CADDY to run against a real Caddy")
	}
	root := t.TempDir()
	adminPort := freePort(t)
	port = freePort(t)
	config, _ := json.Marshal(map[string]any{
		"admin": map[string]any{"listen": fmt.Sprintf("127.0.0.1:%d", adminPort)},
		"apps": map[string]any{"http": map[string]any{"servers": map[string]any{"srv0": map[string]any{
			"listen": []string{fmt.Sprintf("127.0.0.1:%d", port)}, "automatic_https": map[string]any{"disable": true},
			"routes": []any{map[string]any{"match": []any{map[string]any{"host": []string{"marketing.example.com"}}}, "terminal": true, "handle": []any{map[string]any{"handler": "static_response", "body": "the site"}}}},
		}}}},
	})
	file := filepath.Join(root, "caddy.json")
	os.WriteFile(file, config, 0o600)
	cmd := exec.Command(binary, "run", "--config", file)
	cmd.Env = append(os.Environ(), "XDG_DATA_HOME="+filepath.Join(root, "data"), "XDG_CONFIG_HOME="+filepath.Join(root, "config"), "HOME="+root)
	var log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Caddy did not start:\n" + log.String())
		}
	}
	return fmt.Sprintf("http://127.0.0.1:%d", adminPort), port
}

// The setting through the agent's API, with a real Caddy in front: saving
// publishes, a refused set changes nothing, the upkeep restores a route the
// web server lost, and an application that is gone loses its route.
func TestResponseHeadersSettingAppliesThroughARealCaddy(t *testing.T) {
	admin, port := startRealCaddy(t)
	m, a, _ := nativeStaticPublisherFixture(t)
	m.cfg.Native.Caddy = &NativeCaddyConfig{Admin: admin, Server: "srv0"}
	h := Handler(m)
	call := func(method string, body any) (int, ResponseHeadersView, string) {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		r := httptest.NewRequest(method, "/v1/native/apps/"+a.ID+"/response-headers", bytes.NewReader(raw))
		r.Header.Set("Authorization", "Bearer "+m.cfg.APIKey)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var view ResponseHeadersView
		json.Unmarshal(w.Body.Bytes(), &view)
		return w.Code, view, w.Body.String()
	}
	served := func() http.Header {
		t.Helper()
		req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/", port), nil)
		req.Host = "marketing.example.com"
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.Header
	}
	code, view, body := call("GET", nil)
	if code != 200 || !view.Supported || view.Applied != "caddy" || len(view.Headers) != 0 || len(view.Allowed) != len(ResponseHeaderNames) || view.Hostnames[0] != "marketing.example.com" {
		t.Fatalf("%d %s", code, body)
	}
	want := map[string]string{"Strict-Transport-Security": "max-age=31536000", "X-Content-Type-Options": "nosniff"}
	if code, view, body = call("PUT", ResponseHeadersRequest{Headers: map[string]string{"strict-transport-security": "max-age=31536000", "X-Content-Type-Options": "nosniff"}}); code != 200 || len(view.Headers) != 2 {
		t.Fatalf("%d %s", code, body)
	}
	for name, value := range want {
		if got := served().Get(name); got != value {
			t.Fatalf("%s = %q on the site, want %q", name, got, value)
		}
	}
	// A header the setting does not accept: nothing changes.
	if code, _, body = call("PUT", ResponseHeadersRequest{Headers: map[string]string{"Set-Cookie": "a=b"}}); code != 409 || !strings.Contains(body, "not a response header this setting accepts") {
		t.Fatalf("%d %s", code, body)
	}
	if got := m.nativeResponseHeaders(a.ID); len(got) != 2 || served().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("a refused save changed the setting: %v", got)
	}
	// The web server lost the route (a reload from an older configuration):
	// the upkeep publishes it again.
	caddy, _ := m.nativeCaddy(context.Background())
	if _, err := caddy.call(context.Background(), http.MethodDelete, "/id/"+nativeResponseHeadersRouteID(a.ID), nil); err != nil {
		t.Fatal(err)
	}
	if served().Get("X-Content-Type-Options") != "" {
		t.Fatal("the route was not removed for the test")
	}
	m.reconcileNativeResponseHeaders(context.Background())
	if served().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("the upkeep did not publish the route again")
	}
	// An empty set removes the headers and the stored setting.
	if code, view, body = call("PUT", ResponseHeadersRequest{}); code != 200 || len(view.Headers) != 0 {
		t.Fatalf("%d %s", code, body)
	}
	if served().Get("Strict-Transport-Security") != "" || len(m.nativeResponseHeaders(a.ID)) != 0 {
		t.Fatal("removing the setting left headers behind")
	}
	// An Astro site gets the cache of its hashed build files by itself,
	// and loses it when it is no longer such a site.
	cached := func() bool {
		var route json.RawMessage
		found, err := caddy.get(context.Background(), "/id/"+nativeAssetCacheRouteID(a.ID), &route)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	if a.Runtime != "astro" {
		t.Fatalf("the fixture is a %q application", a.Runtime)
	}
	if !cached() {
		t.Fatal("the Astro site has no cache route for its hashed build files")
	}
	m.mu.Lock()
	other := m.data.NativeApps[a.ID]
	other.Runtime = "rails"
	m.data.NativeApps[a.ID] = other
	m.mu.Unlock()
	m.reconcileNativeResponseHeaders(context.Background())
	if cached() {
		t.Fatal("an application that is not a static site kept the cache route")
	}
	m.mu.Lock()
	m.data.NativeApps[a.ID] = a
	m.mu.Unlock()
	m.reconcileNativeResponseHeaders(context.Background())
	if !cached() {
		t.Fatal("the cache route did not come back")
	}
	// An application that is gone loses its route at the next upkeep.
	if code, _, body = call("PUT", ResponseHeadersRequest{Headers: want}); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	m.mu.Lock()
	delete(m.data.NativeApps, a.ID)
	m.mu.Unlock()
	m.reconcileNativeResponseHeaders(context.Background())
	if served().Get("X-Content-Type-Options") != "" || len(m.nativeResponseHeaders(a.ID)) != 0 {
		t.Fatal("a removed application kept its response headers")
	}
	if cached() {
		t.Fatal("a removed application kept its cache route")
	}
}

// Without a web server the agent can configure, and for an application it
// does not serve itself, the setting says so and stores nothing.
func TestResponseHeadersAreRefusedWhereNothingCanAddThem(t *testing.T) {
	m, a, _ := nativeStaticPublisherFixture(t)
	view, err := m.nativeResponseHeadersView(context.Background(), a.ID)
	if err != nil || view.Supported || view.Reason == "" {
		t.Fatalf("%+v %v", view, err)
	}
	if _, err := m.setNativeResponseHeaders(context.Background(), a.ID, map[string]string{"X-Frame-Options": "DENY"}); err == nil || len(m.nativeResponseHeaders(a.ID)) != 0 {
		t.Fatalf("stored without a way to apply: %v", err)
	}
}
