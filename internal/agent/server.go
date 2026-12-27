// Adapted from monolithcms-app/agent/server.go: authenticated JSON API and
// asynchronous provisioning, now with bounded work and fail-closed auth.
package agent

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"github.com/agim/lidza/pkg/gateway"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func Fail(w http.ResponseWriter, status int, err error) {
	JSON(w, status, map[string]string{"error": err.Error()})
}
func Decode(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if err := d.Decode(&struct{}{}); err != io.EOF {
		return errors.New("expected one JSON object")
	}
	return nil
}
func tlsAllowHandler(m *Manager) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			w.WriteHeader(403)
			return
		}
		domain := strings.ToLower(r.URL.Query().Get("domain"))
		if m.domainAllowed(r.Context(), domain) {
			w.WriteHeader(200)
			return
		}
		w.WriteHeader(403)
	})
}
func Handler(m *Manager) http.Handler {
	if m.cfg.IngressOnly {
		return IngressHealth(m)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { JSON(w, 200, map[string]string{"status": "ok"}) })
	// Caddy calls this loopback endpoint before issuing any certificate.
	mux.Handle("GET /tls/allow", tlsAllowHandler(m))
	private := http.NewServeMux()
	m.nativeRoutes(private)
	private.HandleFunc("GET /v1/apps/{id}/migration-plan", m.migrationPlanRoute)
	private.HandleFunc("POST /v1/apps/{id}/master-key", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		_, native := m.data.NativeApps[r.PathValue("id")]
		m.mu.Unlock()
		if native {
			apply, err := m.generateNativeMasterKey(r.PathValue("id"))
			if err != nil {
				Fail(w, 409, err)
				return
			}
			settings, err := m.nativeSettings(r.PathValue("id"))
			if err != nil {
				Fail(w, 409, err)
				return
			}
			for _, entry := range settings.Environment {
				if entry.Key == "LIDZA_MASTER_KEY" {
					w.Header().Set("Cache-Control", "no-store")
					JSON(w, 200, MasterKeyGenerated{EnvironmentEntry: entry, Apply: apply})
					return
				}
			}
			Fail(w, 500, errors.New("generated key metadata unavailable"))
			return
		}
		apply, err := m.GenerateMasterKeyApply(r.PathValue("id"))
		if err != nil {
			Fail(w, 409, err)
			return
		}
		settings, err := m.Settings(r.PathValue("id"))
		if err != nil {
			Fail(w, 404, err)
			return
		}
		for _, entry := range settings.Environment {
			if entry.Key == "LIDZA_MASTER_KEY" {
				w.Header().Set("Cache-Control", "no-store")
				JSON(w, 200, MasterKeyGenerated{EnvironmentEntry: entry, Apply: apply})
				return
			}
		}
		Fail(w, 500, errors.New("generated key metadata unavailable"))
	})
	m.sshRoutes(private)
	m.containerRoutes(private)
	m.publicPortRoutes(private)
	m.consoleJobRoutes(private)
	private.HandleFunc("PUT /v1/error-reporting", m.configureErrorReporting)
	private.HandleFunc("GET /v1/server-health", m.healthRoute)
	private.HandleFunc("POST /v1/apps/{id}/restore", m.restoreRoute)
	private.HandleFunc("PUT /v1/apps/{id}/maintenance", func(w http.ResponseWriter, r *http.Request) {
		var in Maintenance
		if err := Decode(w, r, &in); err != nil {
			Fail(w, 400, err)
			return
		}
		if err := m.setMaintenance(r.PathValue("id"), in); err != nil {
			Fail(w, 409, err)
			return
		}
		JSON(w, 200, in)
	})
	private.HandleFunc("PUT /v1/apps/{id}/state", func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(2 * time.Minute))
		var in ApplicationState
		if err := Decode(w, r, &in); err != nil {
			Fail(w, 400, err)
			return
		}
		if err := m.setApplicationState(r.PathValue("id"), in); err != nil {
			Fail(w, 409, err)
			return
		}
		JSON(w, 200, in)
	})
	m.maintenanceRoutes(private)
	m.hostRoutes(private)
	m.hostIngressRoutes(private)
	m.serviceControlRoutes(private)
	m.logAccessRoutes(private)
	m.redirectRoutes(private)
	m.accessLogRoutes(private)
	m.controlRoutes(private)
	m.databaseRoutes(private)
	m.moveRoutes(private)
	m.cacheRoutes(private)
	m.retainedRoutes(private)
	m.archiveRoutes(private)
	m.appLifecycleRoutes(private)
	m.taskRoutes(private)
	m.upgradeRoutes(private)
	private.HandleFunc("DELETE /v1/previews/{id}", m.previewRoute)
	private.HandleFunc("GET /v1/application-runtimes", func(w http.ResponseWriter, r *http.Request) {
		JSON(w, 200, map[string]any{"runtimes": ApplicationRuntimes(), "build_configuration_supported": true})
	})
	private.HandleFunc("GET /v1/apps", func(w http.ResponseWriter, r *http.Request) { JSON(w, 200, append(m.Apps(), m.nativeViews()...)) })
	private.HandleFunc("POST /v1/console", func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(ConsoleResponseTimeout))
		var input ConsoleRequest
		if err := Decode(w, r, &input); err != nil {
			Fail(w, 400, err)
			return
		}
		out, err := runConsole(r.Context(), input.Command)
		if err != nil {
			Fail(w, 409, err)
			return
		}
		JSON(w, 200, out)
	})
	private.HandleFunc("PUT /v1/apps/{id}", func(w http.ResponseWriter, r *http.Request) {
		var a App
		if err := Decode(w, r, &a); err != nil {
			Fail(w, 400, err)
			return
		}
		a.ID = r.PathValue("id")
		if err := m.Upsert(a); err != nil {
			Fail(w, 409, err)
			return
		}
		JSON(w, 200, map[string]string{"status": "saved"})
	})
	private.HandleFunc("GET /v1/apps/{id}/settings", func(w http.ResponseWriter, r *http.Request) {
		out, err := m.Settings(r.PathValue("id"))
		if err != nil {
			Fail(w, 404, err)
			return
		}
		JSON(w, 200, out)
	})
	private.HandleFunc("GET /v1/apps/{id}/environment/{key}", func(w http.ResponseWriter, r *http.Request) {
		value, err := m.RevealCredential(r.PathValue("id"), r.PathValue("key"))
		if err != nil {
			Fail(w, 404, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		JSON(w, 200, map[string]string{"key": r.PathValue("key"), "value": value})
	})
	private.HandleFunc("PATCH /v1/apps/{id}/settings", func(w http.ResponseWriter, r *http.Request) {
		var p SettingsPatch
		if err := Decode(w, r, &p); err != nil {
			Fail(w, 400, err)
			return
		}
		result, err := m.PatchSettingsApply(r.PathValue("id"), p)
		if err != nil {
			Fail(w, 409, err)
			return
		}
		JSON(w, 200, map[string]any{"status": "saved", "apply": result})
	})
	private.HandleFunc("DELETE /v1/apps/{id}", func(w http.ResponseWriter, r *http.Request) {
		req, err := decodeAppRemoveRequest(w, r)
		if err != nil {
			Fail(w, 400, err)
			return
		}
		if err := m.RetireWith(r.Context(), r.PathValue("id"), req); err != nil {
			Fail(w, 409, err)
			return
		}
		JSON(w, 200, map[string]string{"status": "removed"})
	})
	private.HandleFunc("GET /v1/deployments", func(w http.ResponseWriter, r *http.Request) {
		rows := m.Deployments()
		if r.URL.Query().Get("logs") == "0" {
			for i := range rows {
				rows[i] = deploymentSummary(rows[i])
			}
		}
		JSON(w, 200, rows)
	})
	private.HandleFunc("GET /v1/deployments/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		for _, row := range m.Deployments() {
			if row.ID == r.PathValue("id") {
				JSON(w, 200, row)
				return
			}
		}
		http.NotFound(w, r)
	})
	private.HandleFunc("POST /v1/apps/{id}/reload", func(w http.ResponseWriter, r *http.Request) {
		d, err := m.Reload(r.PathValue("id"))
		if err != nil {
			Fail(w, 409, err)
			return
		}
		JSON(w, 202, d)
	})
	private.HandleFunc("POST /v1/apps/{id}/deploy", func(w http.ResponseWriter, r *http.Request) {
		var req DeployRequest
		if err := Decode(w, r, &req); err != nil {
			Fail(w, 400, err)
			return
		}
		d, err := m.Enqueue(r.PathValue("id"), req)
		if err != nil {
			Fail(w, 409, err)
			return
		}
		JSON(w, 202, d)
	})
	private.HandleFunc("POST /v1/apps/{id}/rollback", func(w http.ResponseWriter, r *http.Request) {
		if err := m.Rollback(r.Context(), r.PathValue("id")); err != nil {
			Fail(w, 409, err)
			return
		}
		JSON(w, 200, map[string]string{"status": "rolled_back"})
	})
	private.HandleFunc("GET /v1/apps/{id}/analytics-errors", m.errorsRoute)
	private.HandleFunc("POST /v1/apps/{id}/owner-claim", m.ownerClaimRoute)
	private.HandleFunc("GET /v1/apps/{id}/logs", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		a, ok := m.data.Apps[r.PathValue("id")]
		env := maps.Clone(a.Env)
		m.mu.Unlock()
		if !ok || a.Retiring || a.Current == nil {
			Fail(w, 409, errors.New("no running release"))
			return
		}
		s, err := m.runtime.Logs(r.Context(), a.Current)
		if err != nil {
			Fail(w, 409, err)
			return
		}
		JSON(w, 200, map[string]string{"logs": scrubOutput(s, outputSecrets(env))})
	})
	mux.Handle("/v1/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := sha256.Sum256([]byte(m.cfg.APIKey))
		got := sha256.Sum256([]byte(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")))
		if len(m.cfg.APIKey) < 32 || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") || subtle.ConstantTimeCompare(want[:], got[:]) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		m.notePublicHost(r.Host)
		private.ServeHTTP(w, r)
	}))
	return mux
}
func Proxy(m *Manager) http.Handler {
	transport := &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext, ResponseHeaderTimeout: 30 * time.Second, IdleConnTimeout: 90 * time.Second, MaxIdleConns: 100}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m.cfg.IngressOnly && !m.ingressAvailable() {
			http.Error(w, "routing snapshot unavailable", 503)
			return
		}
		host := strings.ToLower(r.Host)
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if r.URL.Path == domainProbePath {
			m.serveDomainProof(w, r, host)
			return
		}
		if m.serveControlPanel(w, r, host) {
			return
		}
		if operatorPath(r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		// Redirect domains never reach the application, so they keep
		// working while it is stopped or in maintenance.
		if m.serveRedirect(w, r, host) {
			return
		}
		if m.serveNativeCreated(w, r, host) {
			return
		}
		owner, found := m.nativeIngressApplication(host)
		if !found {
			owner, found = m.hostApplication(r.Context(), host)
		}
		if !found {
			http.Error(w, "application unavailable", http.StatusServiceUnavailable)
			return
		}
		if privateRuntimeSelectionPath(owner, r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		if protectedGatewayPath(owner.Current, r.URL.Path) && !gateway.RequireTLS13(r) {
			http.Error(w, "verified original TLS1.3 required", 403)
			return
		}
		if m.maintenancePage(w, r, owner.Domain) {
			return
		}
		release := owner.Current
		if release == nil || release.Port == "" {
			http.Error(w, "application unavailable", http.StatusServiceUnavailable)
			return
		}
		if protectedGatewayPath(release, r.URL.Path) {
			if !gateway.RequireTLS13(r) {
				http.Error(w, "verified original TLS1.3 required", http.StatusForbidden)
				return
			}
			if release.Stack.Gateway == nil || release.Stack.Gateway.Port == "" {
				http.Error(w, "protected application ingress unavailable", 503)
				return
			}
			client, err := m.gatewayClient(release.Stack.Gateway.Identity)
			if err != nil {
				http.Error(w, "protected application ingress unavailable", 503)
				return
			}
			target := "127.0.0.1:" + release.Stack.Gateway.Port
			proxy := &httputil.ReverseProxy{Transport: client.Transport, Rewrite: func(p *httputil.ProxyRequest) {
				p.Out.URL.Scheme = "https"
				p.Out.URL.Host = target
				p.Out.Host = p.In.Host
				if err := gateway.Forward(p.Out, p.In); err != nil {
					p.Out.URL.Scheme = "invalid"
				}
			}, ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
				http.Error(w, "protected upstream unavailable", 502)
			}}
			proxy.ServeHTTP(w, r)
			return
		}
		// Never carry origin evidence onto the legacy plaintext backend path.
		r = r.Clone(r.Context())
		r.Header.Del(gateway.Header)
		for _, name := range gateway.EdgeHeaderNames() {
			r.Header.Del(name)
		}
		port := release.Port
		if release.Stack != nil {
			for _, route := range release.Stack.Routes {
				if route.Published != "" && (r.URL.Path == route.Prefix || strings.HasPrefix(r.URL.Path, route.Prefix+"/")) {
					port = route.Published
					if route.StripPrefix {
						r.URL.Path = strings.TrimPrefix(r.URL.Path, route.Prefix)
						if r.URL.Path == "" {
							r.URL.Path = "/"
						}
						r.URL.RawPath = ""
					}
					break
				}
			}
		}
		target := &url.URL{Scheme: "http", Host: "127.0.0.1:" + port}
		p := httputil.NewSingleHostReverseProxy(target)
		p.Transport = transport
		p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
			http.Error(w, "upstream unavailable", http.StatusBadGateway)
		}
		// Only the local TLS terminator supplies trusted forwarding headers.
		remote, _, _ := net.SplitHostPort(r.RemoteAddr)
		if ip := net.ParseIP(remote); ip == nil || !ip.IsLoopback() {
			r.Header.Del("X-Forwarded-For")
			r.Header.Del("X-Forwarded-Host")
			r.Header.Del("X-Forwarded-Proto")
		}
		p.ServeHTTP(w, r)
	})
}
