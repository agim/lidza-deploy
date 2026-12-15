package agent

import (
	"strings"
	"testing"
)

// A container application gets a second database of its own under the
// variable the operator named; its first database and variable stay. (The
// database container itself is started by Docker, which tests do not run.)
func TestContainerApplicationGetsAnAdditionalDatabase(t *testing.T) {
	m := testManager(t, &fakeRuntime{})
	if err := m.Upsert(testApp("shop")); err != nil {
		t.Fatal(err)
	}
	const firstURL = "postgres://app:first-secret@lidza-db-shop:5432/app?sslmode=disable"
	m.mu.Lock()
	m.data.Databases["shop"] = Database{AppID: "shop", Mode: "local", Network: "lidza-db-shop", Ready: true, URL: firstURL, Backup: BackupPolicy{Hours: 24, Keep: 1}}
	a := m.data.Apps["shop"]
	a.Bindings = map[string]string{"DATABASE_URL": "shop"}
	a.Env = map[string]string{"DATABASE_URL": firstURL}
	m.data.Apps["shop"] = a
	m.mu.Unlock()

	request := DatabaseRequest{ID: "shop-queue", EnvKey: "QUEUE_DATABASE_URL", Mode: "local", Backup: BackupPolicy{Hours: 24, Keep: 1}}
	if err := m.configureDatabase("shop", request); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	a = m.data.Apps["shop"]
	first, second := m.data.Databases["shop"], m.data.Databases["shop-queue"]
	m.mu.Unlock()
	if a.Bindings["DATABASE_URL"] != "shop" || a.Bindings["QUEUE_DATABASE_URL"] != "shop-queue" {
		t.Fatalf("bindings: %v", a.Bindings)
	}
	if first.URL != firstURL || a.Env["DATABASE_URL"] != firstURL {
		t.Fatal("the first database or its variable changed")
	}
	if second.Network != "lidza-db-shop-queue" || second.URL == "" || second.URL == firstURL || !strings.Contains(second.URL, "@lidza-db-shop-queue:5432/") || second.AdminPassword == "" {
		t.Fatalf("second database: network %q, own URL %v", second.Network, second.URL != "" && second.URL != firstURL)
	}
	// A variable someone set by hand is not taken over.
	m.mu.Lock()
	a = m.data.Apps["shop"]
	a.Env["CACHE_DATABASE_URL"] = "postgres://elsewhere/db"
	m.data.Apps["shop"] = a
	m.mu.Unlock()
	err := m.configureDatabase("shop", DatabaseRequest{ID: "shop-cache", EnvKey: "CACHE_DATABASE_URL", Mode: "local", Backup: BackupPolicy{Hours: 24, Keep: 1}})
	if err == nil || !strings.Contains(err.Error(), "manually configured variable") {
		t.Fatalf("a set variable was taken over: %v", err)
	}
}
