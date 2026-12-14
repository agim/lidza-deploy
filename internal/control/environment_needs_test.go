package control

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/agim/lidza-deploy/internal/providers/github"
)

// Written by Active Support 8.1 with the throwaway key below (see
// internal/envscan); not any application's file.
const (
	needsRailsCredentials = "PACVMqj1vbNjX7Gvm+NslcBEkh7i2dsioLMoLh8x95M0QdFsKsS8vQqF/attEQN6CnIyRcbt2qD63JA=--LIrTWXVRp1sSQ+rg--dY2v+0mlRjMx9kbGconEMg=="
	needsRailsKey         = "0123456789abcdef0123456789abcdef"
)

func needsArchive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	zipped := gzip.NewWriter(&out)
	archive := tar.NewWriter(zipped)
	_ = archive.WriteHeader(&tar.Header{Name: "acme-shop-abc123/", Typeflag: tar.TypeDir, Mode: 0755})
	for name, content := range files {
		if err := archive.WriteHeader(&tar.Header{Name: "acme-shop-abc123/" + name, Typeflag: tar.TypeReg, Mode: 0644, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		_, _ = archive.Write([]byte(content))
	}
	_ = archive.Close()
	_ = zipped.Close()
	return out.Bytes()
}

// needsFixture serves a GitHub App installation that can read acme/shop and
// its source archive the way GitHub does: a redirect to a download address
// that takes no token.
func needsFixture(t *testing.T, files map[string]string) (*Control, *atomic.Int32) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	app := gh.App{ID: 42, Slug: "deploy", PEM: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))}
	archive := needsArchive(t, files)
	downloads := &atomic.Int32{}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		encode := func(v any) { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(v) }
		switch p := r.URL.Path; p {
		case "/repos/acme/shop/installation":
			encode(map[string]any{"id": 7, "app_id": 42})
		case "/app/installations/7":
			encode(map[string]any{"id": 7, "app_id": 42, "permissions": map[string]string{"contents": "read", "pull_requests": "read"}})
		case "/app/installations/7/access_tokens":
			encode(map[string]any{"token": "needs-token", "expires_at": time.Now().Add(time.Hour)})
		case "/repos/acme/shop":
			encode(map[string]string{"default_branch": "main"})
		case "/repos/acme/shop/branches/main":
			encode(map[string]any{"commit": map[string]any{"sha": "abc123"}})
		case "/repos/acme/shop/tarball/abc123":
			if r.Header.Get("Authorization") != "Bearer needs-token" {
				t.Error("the archive was requested without the installation token")
			}
			http.Redirect(w, r, "/download/abc123?signature=short-lived", http.StatusFound)
		case "/download/abc123":
			if r.Header.Get("Authorization") != "" {
				t.Error("the token followed the redirect to the download address")
			}
			downloads.Add(1)
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(remote.Close)
	c, err := New(Config{PublicURL: "https://deploy.example.com", User: "operator@example.com", Password: "fixture-password-16", DataDir: t.TempDir(), Key: []byte(strings.Repeat("k", 32)), GitHub: &gh.Client{API: remote.URL}})
	if err != nil {
		t.Fatal(err)
	}
	c.data.GitHubApp = &githubAppConfig{App: app, Installations: map[int64]string{7: "acme"}}
	return c, downloads
}

var needsRailsFiles = map[string]string{
	"config/database.yml":             "production:\n  queue:\n    url: <%= ENV[\"QUEUE_DATABASE_URL\"] %>\n",
	"config/initializers/security.rb": "value = Rails.application.credentials.dig(:encryption, :primary_key)\n",
	"app/services/backups/crypto.rb":  "def self.key(value = ENV[\"BACKUP_KEY\"])\n",
	"config/deploy.yml":               "registry: <%= ENV.fetch(\"KAMAL_REGISTRY_SERVER\") %>\n",
	"config/credentials.yml.enc":      needsRailsCredentials,
	"sub/app/config/settings.rb":      "ENV.fetch(\"ONLY_IN_SUBDIRECTORY\")\n",
}

func TestEnvironmentNeedsReadsTheRepositoryArchiveOnce(t *testing.T) {
	c, downloads := needsFixture(t, needsRailsFiles)
	out, err := c.environmentNeeds(context.Background(), "acme/shop", "", "", 7)
	if err != nil {
		t.Fatal(err)
	}
	if out.Branch != "main" || out.Commit != "abc123" || out.Partial {
		t.Fatalf("unexpected scan %+v", out)
	}
	found := map[string]EnvironmentNeed{}
	for _, v := range out.withSet([]string{"BACKUP_KEY"}).Variables {
		found[v.Name] = v
	}
	if v := found["QUEUE_DATABASE_URL"]; !v.Needed || v.Set || v.Secret {
		t.Errorf("QUEUE_DATABASE_URL: %+v", v)
	}
	if v := found["BACKUP_KEY"]; !v.Secret || !v.Set {
		t.Errorf("BACKUP_KEY: %+v", v)
	}
	if _, ok := found["KAMAL_REGISTRY_SERVER"]; ok {
		t.Error("a deploy tool's variable was reported")
	}
	if out.Variables[0].Set {
		t.Error("marking variables as set changed the cached scan")
	}
	if out.Rails == nil || out.Rails.File != "config/credentials.yml.enc" || !out.Rails.Read {
		t.Fatalf("credentials: %+v", out.Rails)
	}
	if _, err := c.environmentNeeds(context.Background(), "acme/shop", "main", "", 7); err != nil || downloads.Load() != 1 {
		t.Fatalf("a repeated scan of the same commit downloaded again (%d): %v", downloads.Load(), err)
	}
	sub, err := c.environmentNeeds(context.Background(), "acme/shop", "main", "sub/app", 7)
	if err != nil || len(sub.Variables) != 1 || sub.Variables[0].Name != "ONLY_IN_SUBDIRECTORY" || sub.Rails != nil {
		t.Fatalf("subdirectory scan: %+v %v", sub, err)
	}
}

func TestWizardTestsTheMasterKeyAgainstTheRepository(t *testing.T) {
	c, _ := needsFixture(t, needsRailsFiles)
	for key, want := range map[string]string{needsRailsKey: "opens", strings.Repeat("ab", 32): "wrong", "": "missing"} {
		body, _ := json.Marshal(map[string]any{"repository": "acme/shop", "branch": "main", "installation": 7, "key": key})
		w := httptest.NewRecorder()
		c.repositoryRailsMasterKey(w, httptest.NewRequest("POST", "/api/control/repos/rails-master-key", bytes.NewReader(body)))
		var reply struct{ State string }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.State != want {
			t.Errorf("key of %d characters: %d %s, want %s", len(key), w.Code, w.Body.String(), want)
		}
		if key != "" && strings.Contains(w.Body.String(), key) {
			t.Error("the answer repeats the key")
		}
	}
	w := httptest.NewRecorder()
	c.repositoryEnvironment(w, httptest.NewRequest("GET", "/api/control/repos/environment?repository=acme/shop&installation=7", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"QUEUE_DATABASE_URL"`) || strings.Contains(w.Body.String(), needsRailsCredentials) {
		t.Fatalf("wizard scan: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	c.repositoryEnvironment(w, httptest.NewRequest("GET", "/api/control/repos/environment?repository=acme/shop&directory=../etc", nil))
	if w.Code != 400 {
		t.Fatalf("a directory outside the repository was accepted: %d", w.Code)
	}
}

func TestEnvironmentRoutesNeedRepositoryPermission(t *testing.T) {
	for _, pattern := range []string{"GET /api/control/repos/environment", "POST /api/control/repos/rails-master-key", "GET /api/control/apps/{id}/environment/needs"} {
		if got := routePermission(pattern); got != "deploy.repositories" {
			t.Errorf("%s: %s", pattern, got)
		}
	}
}
