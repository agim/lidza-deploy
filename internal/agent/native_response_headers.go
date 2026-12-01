package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Response headers. A native application (a static site above all, which
// has no code that could set them) gets its security headers from a
// setting: the operator lists them per application and the server adds
// them to every response of the application's hostnames.
//
// How they are applied depends on what fronts the application. Behind a
// Caddy with an admin API, the agent publishes one small route of its own
// ahead of the others ("lidza-headers-<id>"): it matches the application's
// hostnames, sets the headers and passes the request on, so the route that
// serves the application is never edited and withdrawing the setting
// removes exactly what was added. An application the agent itself serves
// (a created application behind the agent's proxy) gets them from the
// agent. Anything else reports that it is not supported.
//
// Only headers a browser treats as response policy are accepted: nothing
// that changes how the response is delivered, cached or authenticated.

// ResponseHeaderNames are the headers the setting accepts, in their
// canonical spelling.
var ResponseHeaderNames = []string{
	"Content-Security-Policy",
	"Content-Security-Policy-Report-Only",
	"Cross-Origin-Embedder-Policy",
	"Cross-Origin-Opener-Policy",
	"Cross-Origin-Resource-Policy",
	"Permissions-Policy",
	"Referrer-Policy",
	"Strict-Transport-Security",
	"X-Content-Type-Options",
	"X-Frame-Options",
}

const nativeResponseHeaderMaxValue = 4096

var responseHeaderValuePattern = regexp.MustCompile(`^[\x20-\x7e]+$`)

// ResponseHeadersView is GET and PUT /v1/native/apps/{id}/response-headers.
type ResponseHeadersView struct {
	Headers map[string]string `json:"headers"`
	// Allowed are the header names the setting accepts.
	Allowed []string `json:"allowed"`
	// Supported is false when nothing on this server can add headers for
	// the application; Reason says why. Applied names how they are added:
	// "caddy" (a route of the host's Caddy) or "agent".
	Supported bool     `json:"supported"`
	Reason    string   `json:"reason,omitempty"`
	Applied   string   `json:"applied,omitempty"`
	Hostnames []string `json:"hostnames"`
}

// ResponseHeadersRequest replaces the application's response headers; an
// empty set removes them.
type ResponseHeadersRequest struct {
	Headers map[string]string `json:"headers"`
}

// normalizeResponseHeaders validates a set and returns it with canonical
// names; empty values drop the header.
func normalizeResponseHeaders(in map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for name, value := range in {
		canonical := ""
		for _, allowed := range ResponseHeaderNames {
			if strings.EqualFold(strings.TrimSpace(name), allowed) {
				canonical = allowed
			}
		}
		if canonical == "" {
			return nil, fmt.Errorf("%q is not a response header this setting accepts (%s)", name, strings.Join(ResponseHeaderNames, ", "))
		}
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if len(value) > nativeResponseHeaderMaxValue || !responseHeaderValuePattern.MatchString(value) {
			return nil, fmt.Errorf("the value of %s must be one line of printable ASCII, at most %d characters", canonical, nativeResponseHeaderMaxValue)
		}
		if _, twice := out[canonical]; twice {
			return nil, fmt.Errorf("%s is listed twice", canonical)
		}
		out[canonical] = value
	}
	return out, nil
}

func (m *Manager) nativeResponseHeaders(id string) map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]string{}
	for name, value := range m.data.NativeResponseHeaders[id] {
		out[name] = value
	}
	return out
}

// nativeResponseHeadersFor is the set for a host the agent serves itself.
func (m *Manager) nativeResponseHeadersFor(id string) map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.data.NativeResponseHeaders[id]
}

func nativeResponseHeadersRouteID(id string) string { return "lidza-headers-" + id }

// renderResponseHeadersRoute is the Caddy route that adds the headers: it
// matches the hostnames, sets the headers and is not terminal, so the
// routes after it serve the request as before.
func renderResponseHeadersRoute(id string, hosts []string, headers map[string]string) ([]byte, error) {
	if !idPattern.MatchString(id) || len(hosts) == 0 || len(headers) == 0 {
		return nil, errors.New("a response headers route needs an application, hostnames and headers")
	}
	set := map[string][]string{}
	for name, value := range headers {
		set[name] = []string{value}
	}
	return json.Marshal(map[string]any{
		"@id":   nativeResponseHeadersRouteID(id),
		"match": []any{map[string]any{"host": hosts}},
		"handle": []any{map[string]any{
			"handler":  "headers",
			"response": map[string]any{"set": set},
		}},
	})
}

func (c nativeCaddy) publishResponseHeaders(ctx context.Context, id string, hosts []string, headers map[string]string) error {
	if len(headers) == 0 {
		return c.publishOwnRoute(ctx, nativeResponseHeadersRouteID(id), nil)
	}
	route, err := renderResponseHeadersRoute(id, hosts, headers)
	if err != nil {
		return err
	}
	return c.publishOwnRoute(ctx, nativeResponseHeadersRouteID(id), route)
}

// publishOwnRoute puts one of the agent's own routes, known by its @id,
// ahead of the server's others, replaces it in place when it changed and
// leaves it alone when it did not; a nil route removes it.
func (c nativeCaddy) publishOwnRoute(ctx context.Context, routeID string, route []byte) error {
	path := "/id/" + routeID
	if route == nil {
		_, err := c.call(ctx, http.MethodDelete, path, nil)
		return err
	}
	var current json.RawMessage
	if found, err := c.get(ctx, path, &current); err != nil {
		return err
	} else if found && jsonEqual(current, route) {
		return nil
	}
	status, err := c.call(ctx, http.MethodPatch, path, route)
	if err != nil {
		return err
	}
	if status != http.StatusNotFound {
		return nil
	}
	_, err = c.call(ctx, http.MethodPut, "/config/apps/http/servers/"+c.cfg.Server+"/routes/0", route)
	return err
}

// ---- hashed build files ------------------------------------------------------

// A static site's build puts its stylesheets, scripts and images under a
// folder of content-hashed names (Astro: /_astro/). A file there never
// changes under the same name, so browsers may keep it for a year instead
// of asking again on every visit. The agent adds that for every Astro site
// behind an admin-API Caddy with one more route of its own
// ("lidza-cache-<id>"): the site's hostnames and that folder only, set on
// successful responses, so a missing file is never remembered as missing.

const nativeAssetCacheControl = "public, max-age=31536000, immutable"

// nativeAssetCachePaths are the hashed build folders by runtime.
var nativeAssetCachePaths = map[string][]string{"astro": {"/_astro/*"}}

const nativeAssetCachePrefix = "lidza-cache-"

func nativeAssetCacheRouteID(id string) string { return nativeAssetCachePrefix + id }

func renderAssetCacheRoute(id string, hosts, paths []string) ([]byte, error) {
	if !idPattern.MatchString(id) || len(hosts) == 0 || len(paths) == 0 {
		return nil, errors.New("an asset cache route needs an application, hostnames and paths")
	}
	return json.Marshal(map[string]any{
		"@id":   nativeAssetCacheRouteID(id),
		"match": []any{map[string]any{"host": hosts, "path": paths}},
		"handle": []any{map[string]any{
			"handler": "headers",
			"response": map[string]any{
				"set":      map[string][]string{"Cache-Control": {nativeAssetCacheControl}},
				"deferred": true,
				"require":  map[string]any{"status_code": []int{http.StatusOK, http.StatusPartialContent, http.StatusNotModified}},
			},
		}},
	})
}

// reconcileNativeAssetCache gives every static site with a hashed build
// folder its cache route and removes the route of an application that is
// gone or no longer such a site.
func (m *Manager) reconcileNativeAssetCache(ctx context.Context, caddy nativeCaddy) {
	m.mu.Lock()
	want := map[string]NativeApplication{}
	for id, a := range m.data.NativeApps {
		if len(nativeAssetCachePaths[a.Runtime]) > 0 && a.Domain != "" {
			want[id] = a
		}
	}
	m.mu.Unlock()
	bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var routes []struct {
		ID string `json:"@id"`
	}
	if _, err := caddy.get(bounded, "/config/apps/http/servers/"+caddy.cfg.Server+"/routes", &routes); err != nil {
		return
	}
	for _, route := range routes {
		if id, ours := strings.CutPrefix(route.ID, nativeAssetCachePrefix); ours {
			if _, wanted := want[id]; !wanted {
				_ = caddy.publishOwnRoute(bounded, route.ID, nil)
			}
		}
	}
	ids := make([]string, 0, len(want))
	for id := range want {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		a := want[id]
		route, err := renderAssetCacheRoute(id, append([]string{a.Domain}, a.AdditionalDomains...), nativeAssetCachePaths[a.Runtime])
		if err != nil {
			continue
		}
		_ = caddy.publishOwnRoute(bounded, nativeAssetCacheRouteID(id), route)
	}
}

// nativeResponseHeadersView reports the setting and how it can be applied.
func (m *Manager) nativeResponseHeadersView(ctx context.Context, id string) (ResponseHeadersView, error) {
	a, err := m.nativeApp(id)
	if err != nil {
		return ResponseHeadersView{}, err
	}
	hosts := append([]string{a.Domain}, a.AdditionalDomains...)
	sort.Strings(hosts[1:])
	view := ResponseHeadersView{Headers: m.nativeResponseHeaders(id), Allowed: ResponseHeaderNames, Hostnames: hosts}
	switch {
	case a.Domain == "":
		view.Reason = "the application has no hostname"
	default:
		if _, ok := m.nativeCaddy(ctx); ok {
			view.Supported, view.Applied = true, "caddy"
		} else if _, created := m.nativeCreatedApp(id); created {
			view.Supported, view.Applied = true, "agent"
		} else {
			view.Reason = "this server's web server is not one the agent can add response headers to (a Caddy with its admin API)"
		}
	}
	return view, nil
}

// setNativeResponseHeaders stores the application's headers and applies
// them. The stored set changes only when applying it worked.
func (m *Manager) setNativeResponseHeaders(ctx context.Context, id string, in map[string]string) (ResponseHeadersView, error) {
	headers, err := normalizeResponseHeaders(in)
	if err != nil {
		return ResponseHeadersView{}, err
	}
	view, err := m.nativeResponseHeadersView(ctx, id)
	if err != nil {
		return view, err
	}
	if !view.Supported {
		return view, errors.New("response headers cannot be set for this application: " + view.Reason)
	}
	if view.Applied == "caddy" {
		caddy, _ := m.nativeCaddy(ctx)
		if err := caddy.publishResponseHeaders(ctx, id, view.Hostnames, headers); err != nil {
			return view, fmt.Errorf("the web server did not accept the response headers; nothing changed: %w", err)
		}
	}
	m.mu.Lock()
	previous, existed := m.data.NativeResponseHeaders[id]
	if len(headers) == 0 {
		delete(m.data.NativeResponseHeaders, id)
	} else {
		if m.data.NativeResponseHeaders == nil {
			m.data.NativeResponseHeaders = map[string]map[string]string{}
		}
		m.data.NativeResponseHeaders[id] = headers
	}
	err = m.save()
	if err != nil {
		if existed {
			m.data.NativeResponseHeaders[id] = previous
		} else {
			delete(m.data.NativeResponseHeaders, id)
		}
	}
	m.mu.Unlock()
	if err != nil {
		return view, err
	}
	view.Headers = headers
	return view, nil
}

// reconcileNativeResponseHeaders publishes every stored set again: after a
// restart of the agent, or when the web server lost its configuration. A
// route already in place is left as it is.
func (m *Manager) reconcileNativeResponseHeaders(ctx context.Context) {
	m.mu.Lock()
	ids := make([]string, 0, len(m.data.NativeResponseHeaders))
	for id := range m.data.NativeResponseHeaders {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	caddy, ok := m.nativeCaddy(ctx)
	if !ok {
		return
	}
	m.reconcileNativeAssetCache(ctx, caddy)
	sort.Strings(ids)
	for _, id := range ids {
		bounded, cancel := context.WithTimeout(ctx, 15*time.Second)
		a, err := m.nativeApp(id)
		if err != nil || a.Domain == "" {
			// The application is gone: so are its headers.
			if caddy.publishResponseHeaders(bounded, id, nil, nil) == nil {
				m.mu.Lock()
				delete(m.data.NativeResponseHeaders, id)
				_ = m.save()
				m.mu.Unlock()
			}
			cancel()
			continue
		}
		_ = caddy.publishResponseHeaders(bounded, id, append([]string{a.Domain}, a.AdditionalDomains...), m.nativeResponseHeaders(id))
		cancel()
	}
}

// responseHeadersLoop keeps the agent's own routes (response headers, the
// cache of hashed build files) in step with the applications: shortly
// after the agent starts, then every ten minutes, so a changed hostname, a
// new site or a web server that lost its configuration is followed.
func (m *Manager) responseHeadersLoop() {
	defer m.wg.Done()
	wait := 20 * time.Second
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-time.After(wait):
		}
		m.reconcileNativeResponseHeaders(m.ctx)
		wait = 10 * time.Minute
	}
}

func (m *Manager) nativeResponseHeadersRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/native/apps/{id}/response-headers", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		view, err := m.nativeResponseHeadersView(ctx, r.PathValue("id"))
		if err != nil {
			Fail(w, 404, err)
			return
		}
		JSON(w, 200, view)
	})
	mux.HandleFunc("PUT /v1/native/apps/{id}/response-headers", func(w http.ResponseWriter, r *http.Request) {
		var in ResponseHeadersRequest
		if err := Decode(w, r, &in); err != nil {
			Fail(w, 400, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		view, err := m.setNativeResponseHeaders(ctx, r.PathValue("id"), in.Headers)
		if err != nil {
			Fail(w, 409, err)
			return
		}
		JSON(w, 200, view)
	})
}
