package agent

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// An application gets a second database through the agent's own code and a
// real PostgreSQL: the role and database exist, the application's variable
// carries its URL, the first database is untouched, backups can reach it,
// and removing the application removes both.
func TestAnApplicationGetsAnAdditionalDatabaseOnARealServer(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("PostgreSQL refuses to run as root")
	}
	candidates, _ := filepath.Glob("/usr/lib/postgresql/*/bin/initdb")
	ran := 0
	defer func() {
		if ran == 0 {
			t.Skip("no PostgreSQL version the agent supports is installed on this machine")
		}
	}()
	for _, initdb := range candidates {
		bin := filepath.Dir(initdb)
		if major, _ := strconv.Atoi(filepath.Base(filepath.Dir(bin))); major < nativePGMinMajor || major > nativePGMaxMajor {
			continue
		}
		ran++
		t.Run("PostgreSQL "+filepath.Base(filepath.Dir(bin)), func(t *testing.T) {
			m, psql := realPostgresHost(t, bin)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			account := NativeAppAccount{User: "app-shop", UID: 1001, GID: 1001, Root: "/srv/apps/shop"}
			grant, err := provisionNativeData(ctx, m, "shop", account, NativeDataRequest{Postgres: true})
			if err != nil {
				t.Fatal(err)
			}
			env := filepath.Join(t.TempDir(), ".env")
			first, _ := nativeReleaseEnvLine("DATABASE_URL", grant.Env["DATABASE_URL"])
			taken, _ := nativeReleaseEnvLine("TAKEN_DATABASE_URL", "postgres://elsewhere/db")
			if err := os.WriteFile(env, []byte(first+"\n"+taken+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			policy := NativeReleasePolicy{Enabled: true, EnvFiles: []string{env}, Databases: grant.Databases}
			m.mu.Lock()
			m.data.NativeCreated = map[string]NativeReleasePolicy{"shop": policy}
			m.mu.Unlock()
			primary, _ := m.hostDataRecord("shop")

			added, err := m.addNativeDatabaseTo(ctx, "shop", "QUEUE_DATABASE_URL", policy)
			if err != nil {
				t.Fatal(err)
			}
			if added.Database != "app_shop_queue" || added.Resource == "" || added.Resource == primary.Postgres.Resource {
				t.Fatalf("added: %+v", added)
			}
			out, err := psql("postgres", "SELECT d.datname || ' owned by ' || r.rolname FROM pg_database d JOIN pg_roles r ON r.oid = d.datdba WHERE d.datname LIKE 'app_shop%' ORDER BY 1;")
			if err != nil || out != "app_shop owned by app_shop\napp_shop_queue owned by app_shop_queue" {
				t.Fatalf("databases on the server: %q %v", out, err)
			}
			// The application's own role can use its new database.
			if out, err := psql("app_shop_queue", "SET ROLE app_shop_queue;\nCREATE TABLE jobs (id bigint PRIMARY KEY);\nINSERT INTO jobs VALUES (1);\nSELECT count(*) FROM jobs;"); err != nil || out != "1" {
				t.Fatalf("using the new database: %q %v", out, err)
			}
			values, err := nativeReleaseEnvValues(policy)
			if err != nil {
				t.Fatal(err)
			}
			url := values["QUEUE_DATABASE_URL"]
			if !strings.HasPrefix(url, "postgres://app_shop_queue:") || !strings.HasSuffix(url, "/app_shop_queue?sslmode=disable") || values["DATABASE_URL"] != grant.Env["DATABASE_URL"] {
				t.Fatalf("environment after adding: QUEUE has prefix/suffix %v, DATABASE_URL kept %v", strings.HasPrefix(url, "postgres://app_shop_queue:"), values["DATABASE_URL"] == grant.Env["DATABASE_URL"])
			}
			hba, _ := os.ReadFile(strings.TrimSpace(mustPSQL(t, psql, "SHOW hba_file;")))
			for _, name := range []string{"app_shop", "app_shop_queue"} {
				if !strings.Contains(string(hba), name+" ") && !strings.Contains(string(hba), name+"\t") {
					t.Errorf("pg_hba.conf has no entry for %s:\n%s", name, hba)
				}
			}
			record, _ := m.hostDataRecord("shop")
			extra := record.ExtraPostgres["QUEUE_DATABASE_URL"]
			if !extra.Ready || extra.Resource != added.Resource || record.Postgres.Resource != primary.Postgres.Resource || record.Postgres.Password != primary.Postgres.Password {
				t.Fatalf("record after adding: %+v", record)
			}
			m.mu.Lock()
			binding := m.data.NativeDatabases[added.Resource]
			bound := m.nativeHostDataBoundLocked(added.Resource, binding.Policy) && m.nativeHostDataBoundLocked(primary.Postgres.Resource, m.data.NativeDatabases[primary.Postgres.Resource].Policy)
			created := m.data.NativeCreated["shop"]
			targets := m.nativeReleaseBackupTargetsLocked("shop")
			kind := m.data.NativeSettings["shop"].Kinds["QUEUE_DATABASE_URL"]
			m.mu.Unlock()
			if binding.Policy.AppID != "shop" || binding.Policy.EnvironmentKey != "QUEUE_DATABASE_URL" || !bound || kind != EnvironmentCredential {
				t.Fatalf("binding %+v bound=%v kind=%q", binding.Policy, bound, kind)
			}
			if len(created.Databases) != 2 || len(targets) != 2 {
				t.Fatalf("releases must back up both databases: policy %v, targets %v", created.Databases, targets)
			}
			// The backup path reaches the new database with its own credential.
			if raw, managed, err := m.nativeHostDataSource(binding.Policy); err != nil || !managed || raw != url {
				t.Fatalf("backup source: managed=%v same=%v %v", managed, raw == url, err)
			}
			if size, err := retainedHostSize(ctx, m, "shop", RetainedComponent{Kind: "database", Name: "app_shop_queue", Host: true}); err != nil || size < 1<<20 {
				t.Fatalf("size of the added database: %d %v", size, err)
			}

			// Adding it again repairs, never replaces: same database, same URL.
			again, err := m.addNativeDatabaseTo(ctx, "shop", "QUEUE_DATABASE_URL", policy)
			values, _ = nativeReleaseEnvValues(policy)
			if err != nil || again.Resource != added.Resource || values["QUEUE_DATABASE_URL"] != url {
				t.Fatalf("adding again: %+v %v same url=%v", again, err, values["QUEUE_DATABASE_URL"] == url)
			}
			if out := mustPSQL(t, psql2(psql, "app_shop_queue"), "SELECT count(*) FROM jobs;"); out != "1" {
				t.Fatalf("data after adding again: %s", out)
			}
			// A variable that already has a value is not taken over, and two
			// variables cannot share a database name.
			if _, err := m.addNativeDatabaseTo(ctx, "shop", "TAKEN_DATABASE_URL", policy); err == nil || !strings.Contains(err.Error(), "already has a value") {
				t.Fatalf("a set variable was taken over: %v", err)
			}
			if _, err := m.addNativeDatabaseTo(ctx, "shop", "QUEUE_2_DATABASE_URL", policy); err != nil {
				t.Fatalf("a second additional database: %v", err)
			}
			if _, err := m.addNativeDatabaseTo(ctx, "shop", "QUEUE__2_DATABASE_URL", policy); err == nil || !strings.Contains(err.Error(), "same database name") {
				t.Fatalf("two variables share a database name: %v", err)
			}

			// A deployment backs up at most four databases of an application.
			if _, err := m.addNativeDatabaseTo(ctx, "shop", "CACHE_DATABASE_URL", policy); err != nil {
				t.Fatalf("a fourth database: %v", err)
			}
			if _, err := m.addNativeDatabaseTo(ctx, "shop", "CABLE_DATABASE_URL", policy); err == nil || !strings.Contains(err.Error(), "cannot get another") {
				t.Fatalf("a fifth database was created: %v", err)
			}
			// Removing the application's data removes every database.
			if err := releaseNativeHostDataRecord(ctx, m, "shop", false); err != nil {
				t.Fatal(err)
			}
			out, err = psql("postgres", "SELECT (SELECT count(*) FROM pg_roles WHERE rolname LIKE 'app_shop%') || ' roles, ' || (SELECT count(*) FROM pg_database WHERE datname LIKE 'app_shop%') || ' databases';")
			if _, left := m.hostDataRecord("shop"); left || err != nil || out != "0 roles, 0 databases" {
				t.Fatalf("after the removal: record %v, %s %v", left, out, err)
			}
		})
	}
}

func mustPSQL(t *testing.T, psql func(database, script string) (string, error), script string) string {
	t.Helper()
	out, err := psql("postgres", script)
	if err != nil {
		t.Fatal(err, out)
	}
	return out
}

// psql2 fixes the database of a psql helper.
func psql2(psql func(database, script string) (string, error), database string) func(string, string) (string, error) {
	return func(_, script string) (string, error) { return psql(database, script) }
}

func TestAdditionalDatabaseVariableNames(t *testing.T) {
	for _, key := range []string{"QUEUE_DATABASE_URL", "CACHE_DATABASE_URL", "REPORTS_2_DATABASE_URL"} {
		if err := validNativeExtraDatabaseKey(key); err != nil {
			t.Errorf("%s refused: %v", key, err)
		}
	}
	for _, key := range []string{"DATABASE_URL", "QUEUE_URL", "queue_DATABASE_URL", "_DATABASE_URL", "QUEUE DATABASE_URL", "LIDZA_X_DATABASE_URL", ""} {
		if err := validNativeExtraDatabaseKey(key); err == nil {
			t.Errorf("%q accepted", key)
		}
	}
	if name, _ := nativeExtraPGName("my-shop", "BACKGROUND_JOBS_QUEUE_DATABASE_URL"); name != "app_my_shop_background" {
		t.Errorf("name: %s", name)
	}
}
