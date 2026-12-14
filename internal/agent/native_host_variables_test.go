package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A created application learns its public address from its environment:
// set at creation, added before a release when missing, never overwritten,
// and never written for an application the agent did not create.
func TestCreatedApplicationGetsItsPublicAddressInItsEnvironment(t *testing.T) {
	values, err := nativeCreateEnvironment(NativeCreateRequest{ID: "shop", Runtime: "rails", Domain: "shop.example.com"}, "/srv/apps/shop", "4100", NativeDataGrant{})
	if err != nil || values["APP_HOST"] != "shop.example.com" || values["APP_URL"] != "https://shop.example.com" {
		t.Fatalf("creation environment: %v %v", values, err)
	}
	values, _ = nativeCreateEnvironment(NativeCreateRequest{ID: "shop", Runtime: "rails", Domain: "shop.example.com", Env: map[string]string{"APP_HOST": "www.example.com"}}, "/srv/apps/shop", "4100", NativeDataGrant{})
	if values["APP_HOST"] != "www.example.com" || values["APP_URL"] != "https://shop.example.com" {
		t.Fatalf("the request's own value must win: %v", values)
	}

	m := testManager(t, &fakeRuntime{})
	file := filepath.Join(t.TempDir(), ".env")
	policy := NativeReleasePolicy{EnvFiles: []string{file}}
	register := func(id string, created bool) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.data.NativeApps == nil {
			m.data.NativeApps = map[string]NativeApplication{}
		}
		if m.data.NativeCreated == nil {
			m.data.NativeCreated = map[string]NativeReleasePolicy{}
		}
		m.data.NativeApps[id] = NativeApplication{ID: id, Name: id, Runtime: "rails", Domain: id + ".example.com"}
		if created {
			m.data.NativeCreated[id] = NativeReleasePolicy{Enabled: true}
		}
	}
	read := func() string {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	// An application created before the variables existed: both are added,
	// what the file holds stays.
	register("budget", true)
	os.WriteFile(file, []byte("RAILS_ENV=production\nSECRET_KEY_BASE='a b'\n"), 0o600)
	if err := m.ensureNativeHostVariables("budget", policy); err != nil {
		t.Fatal(err)
	}
	got := read()
	if !strings.Contains(got, "APP_HOST=budget.example.com\n") || !strings.Contains(got, "APP_URL=https://budget.example.com\n") || !strings.HasPrefix(got, "RAILS_ENV=production\nSECRET_KEY_BASE='a b'\n") {
		t.Fatalf("environment file:\n%s", got)
	}
	if info, _ := os.Stat(file); info.Mode().Perm() != 0o600 {
		t.Fatalf("the file's mode changed to %v", info.Mode().Perm())
	}
	// A second release changes nothing.
	if err := m.ensureNativeHostVariables("budget", policy); err != nil || read() != got {
		t.Fatalf("not idempotent: %v\n%s", err, read())
	}
	// The operator's value is kept, also an empty one; only the missing
	// variable is added.
	os.WriteFile(file, []byte("APP_HOST=other.example.com\n"), 0o600)
	if err := m.ensureNativeHostVariables("budget", policy); err != nil {
		t.Fatal(err)
	}
	if got := read(); !strings.Contains(got, "APP_HOST=other.example.com\n") || strings.Count(got, "APP_HOST=") != 1 || !strings.Contains(got, "APP_URL=https://budget.example.com\n") {
		t.Fatalf("environment file:\n%s", got)
	}
	os.WriteFile(file, []byte("APP_HOST=\nAPP_URL=\n"), 0o600)
	if err := m.ensureNativeHostVariables("budget", policy); err != nil || read() != "APP_HOST=\nAPP_URL=\n" {
		t.Fatalf("a value the operator emptied was replaced: %v\n%s", err, read())
	}
	// An application the agent did not create keeps its file untouched.
	register("adopted", false)
	os.WriteFile(file, []byte("RAILS_ENV=production\n"), 0o600)
	if err := m.ensureNativeHostVariables("adopted", policy); err != nil || read() != "RAILS_ENV=production\n" {
		t.Fatalf("an adopted application's environment was changed: %v\n%s", err, read())
	}
}
