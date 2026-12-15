package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

// Additional PostgreSQL databases of an application the agent created. An
// application starts with at most one database (DATABASE_URL); an operator
// can add more, each reached through an environment variable of its own
// (for example QUEUE_DATABASE_URL). An additional database is provisioned,
// backed up, archived, retained and removed exactly like the first one.

// postgresAll lists the application's PostgreSQL databases: the primary one
// first, then the additional ones by variable name.
func (r NativeHostDataRecord) postgresAll() []NativeHostPostgres {
	out := []NativeHostPostgres{}
	if r.Postgres != nil {
		out = append(out, *r.Postgres)
	}
	for _, key := range slices.Sorted(maps.Keys(r.ExtraPostgres)) {
		out = append(out, r.ExtraPostgres[key])
	}
	return out
}

// postgresFor returns the database whose URL is in key.
func (r NativeHostDataRecord) postgresFor(key string) (NativeHostPostgres, bool) {
	if key == "DATABASE_URL" {
		if r.Postgres == nil {
			return NativeHostPostgres{}, false
		}
		return *r.Postgres, true
	}
	pg, ok := r.ExtraPostgres[key]
	return pg, ok
}

// postgresByResource returns the database registered as resource.
func (r NativeHostDataRecord) postgresByResource(resource string) (NativeHostPostgres, bool) {
	for _, pg := range r.postgresAll() {
		if pg.Resource == resource && resource != "" {
			return pg, true
		}
	}
	return NativeHostPostgres{}, false
}

func (r *NativeHostDataRecord) putPostgres(key string, pg NativeHostPostgres) {
	if key == "DATABASE_URL" {
		r.Postgres = &pg
		return
	}
	if r.ExtraPostgres == nil {
		r.ExtraPostgres = map[string]NativeHostPostgres{}
	}
	r.ExtraPostgres[key] = pg
}

// eachPostgres changes every database of the record.
func (r *NativeHostDataRecord) eachPostgres(change func(*NativeHostPostgres)) {
	if r.Postgres != nil {
		pg := *r.Postgres
		change(&pg)
		r.Postgres = &pg
	}
	for key, pg := range r.ExtraPostgres {
		change(&pg)
		r.ExtraPostgres[key] = pg
	}
}

// updatePostgres changes the database registered as resource; false when
// the record has none.
func (r *NativeHostDataRecord) updatePostgres(resource string, change func(*NativeHostPostgres)) bool {
	if resource == "" {
		return false
	}
	if r.Postgres != nil && r.Postgres.Resource == resource {
		pg := *r.Postgres
		change(&pg)
		r.Postgres = &pg
		return true
	}
	for key, pg := range r.ExtraPostgres {
		if pg.Resource == resource {
			change(&pg)
			r.ExtraPostgres[key] = pg
			return true
		}
	}
	return false
}

// dropPostgres forgets the database registered as resource.
func (r *NativeHostDataRecord) dropPostgres(resource string) {
	if r.Postgres != nil && r.Postgres.Resource == resource {
		r.Postgres = nil
		return
	}
	for key, pg := range r.ExtraPostgres {
		if pg.Resource == resource {
			delete(r.ExtraPostgres, key)
		}
	}
	if len(r.ExtraPostgres) == 0 {
		r.ExtraPostgres = nil
	}
}

// nativeDatabasesPerApp is how many protected databases one application can
// have: the pre-release backup refuses more.
const nativeDatabasesPerApp = 4

var nativeExtraSuffix = regexp.MustCompile(`[^a-z0-9]+`)

// nativeExtraPGName is the role and database name of an additional
// database: the application's name and the variable's own part, for example
// app_shop_queue for QUEUE_DATABASE_URL. PostgreSQL identifiers hold 63
// bytes: "app_" and an id of up to 48 leave ten for the suffix.
func nativeExtraPGName(id, key string) (string, error) {
	base, err := nativePGName(id)
	if err != nil {
		return "", err
	}
	suffix := strings.Trim(nativeExtraSuffix.ReplaceAllString(strings.ToLower(strings.TrimSuffix(key, "_DATABASE_URL")), "_"), "_")
	if suffix == "" {
		return "", errors.New("the variable needs a name of its own before _DATABASE_URL")
	}
	return base + "_" + suffix[:min(len(suffix), 10)], nil
}

// validNativeExtraDatabaseKey reports whether key can carry an additional
// database's URL.
func validNativeExtraDatabaseKey(key string) error {
	if !envPattern.MatchString(key) || !validDatabaseKey(key) || key == "DATABASE_URL" || key != strings.ToUpper(key) || len(key) > 64 {
		return errors.New("name the variable for the new database in capitals, ending in _DATABASE_URL (for example QUEUE_DATABASE_URL)")
	}
	if nativeReleaseHostKey(key) {
		return fmt.Errorf("%s is managed by the host", key)
	}
	_, err := nativeExtraPGName("a", key)
	return err
}

// NativeDatabaseAdded is the answer to adding a database: no credential.
type NativeDatabaseAdded struct {
	Resource string              `json:"resource"`
	Database string              `json:"database"`
	EnvKey   string              `json:"env_key"`
	Apply    SettingsApplyResult `json:"apply"`
}

// addNativeDatabase creates an additional PostgreSQL database for an
// application this agent created, writes its URL into the application's
// environment under key and restarts the application with it. A variable
// that already has a value is never replaced.
func (m *Manager) addNativeDatabase(ctx context.Context, id, key string) (NativeDatabaseAdded, error) {
	out := NativeDatabaseAdded{EnvKey: key}
	if !idPattern.MatchString(id) {
		return out, errors.New("invalid application id")
	}
	if err := validNativeExtraDatabaseKey(key); err != nil {
		return out, err
	}
	if m.cfg.IngressOnly {
		return out, errors.New("this agent role cannot provision data services")
	}
	a, err := m.nativeApp(id)
	if err != nil {
		return out, err
	}
	m.mu.Lock()
	_, created := m.data.NativeCreated[id]
	m.mu.Unlock()
	if !created {
		return out, errors.New("a database can be added to an application created here; an application adopted from existing host configuration keeps its own databases")
	}
	_, policy, err := m.nativeReleasePolicy(id)
	if err != nil {
		return out, err
	}
	if m.upgradePending() {
		return out, errors.New("agent upgrade in progress")
	}
	// The application's deployments, settings saves and moves wait for this.
	m.mu.Lock()
	if m.nativeOperations[id] || m.busy(id) {
		m.mu.Unlock()
		return out, errors.New("another operation on this application is running; add the database after it finishes")
	}
	if m.nativeOperations == nil {
		m.nativeOperations = map[string]bool{}
	}
	m.nativeOperations[id] = true
	m.mu.Unlock()
	release := func() {
		m.mu.Lock()
		delete(m.nativeOperations, id)
		m.mu.Unlock()
	}
	out, err = m.addNativeDatabaseTo(ctx, id, key, policy)
	release()
	if err != nil {
		return out, err
	}
	log.Printf("native %s: database %s added; its URL is in %s", id, out.Database, key)
	out.Apply = m.applyNativeSettings(a.ID, settingsSubject{Runtime: policy.Runtime, Native: true}, []string{"env:" + key})
	return out, nil
}

// addNativeDatabaseTo provisions the database and writes its URL into the
// application's environment files. The caller holds the application's
// operation.
func (m *Manager) addNativeDatabaseTo(ctx context.Context, id, key string, policy NativeReleasePolicy) (NativeDatabaseAdded, error) {
	out := NativeDatabaseAdded{EnvKey: key}
	values, err := nativeReleaseEnvValues(policy)
	if err != nil {
		return out, err
	}
	record, _ := m.hostDataRecord(id)
	_, provisioned := record.ExtraPostgres[key]
	if _, taken := values[key]; taken && !provisioned {
		return out, fmt.Errorf("%s already has a value; choose another variable name or delete that variable first", key)
	}
	name, _ := nativeExtraPGName(id, key)
	for other, pg := range record.ExtraPostgres {
		if other != key && pg.Name == name {
			return out, fmt.Errorf("%s would get the same database name as %s (%s); choose a variable whose first ten characters differ", key, other, name)
		}
	}
	if !provisioned {
		// A release backs up at most four databases of an application
		// (native_database_gate.go); one more would stop its deployments.
		m.mu.Lock()
		bound := 0
		for _, binding := range m.data.NativeDatabases {
			if binding.Policy.AppID == id {
				bound++
			}
		}
		m.mu.Unlock()
		if bound >= nativeDatabasesPerApp {
			return out, fmt.Errorf("this application already has %d databases, the most a deployment backs up; it cannot get another", bound)
		}
	}
	h := nativeHostDataHost(m)
	if err := h.cfg.validate(); err != nil {
		return out, err
	}
	backup := BackupPolicy{Keep: 1}
	if record.Postgres != nil {
		// The new database follows the schedule of the application's first one.
		m.mu.Lock()
		if d, ok := m.data.Databases[record.Postgres.Resource]; ok {
			backup = d.Backup
			backup.Keep = 1
		}
		m.mu.Unlock()
	} else if backup, err = nativeHostDataBackupPolicy(NativeDataRequest{Postgres: true}); err != nil {
		return out, err
	}
	nativeHostDataMu.Lock()
	raw, resource, err := m.provisionNativePostgresFor(ctx, h, id, key, backup)
	nativeHostDataMu.Unlock()
	if err != nil {
		return out, err
	}
	out.Resource, out.Database = resource, name
	if err := rewriteNativeReleaseEnvFiles(policy.EnvFiles, map[string]*string{key: &raw}); err != nil {
		return out, fmt.Errorf("the database was created, but %s could not be written to the application's environment: %w; add the database again to retry", key, err)
	}
	m.mu.Lock()
	settings := m.data.NativeSettings[id]
	settings.Kinds = maps.Clone(settings.Kinds)
	if settings.Kinds == nil {
		settings.Kinds = map[string]string{}
	}
	settings.Kinds[key] = EnvironmentCredential
	if m.data.NativeSettings == nil {
		m.data.NativeSettings = map[string]NativeSettingsOverride{}
	}
	m.data.NativeSettings[id] = settings
	// Releases back up every database the policy declares before they run.
	if created, ok := m.data.NativeCreated[id]; ok && !slices.Contains(created.Databases, resource) {
		created.Databases = append(slices.Clone(created.Databases), resource)
		m.data.NativeCreated[id] = created
	}
	err = m.save()
	m.mu.Unlock()
	return out, err
}

func (m *Manager) addNativeDatabaseRoute(w http.ResponseWriter, r *http.Request) {
	var in struct {
		EnvKey string `json:"env_key"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&in); err != nil {
		Fail(w, 400, errors.New("invalid request"))
		return
	}
	out, err := m.addNativeDatabase(r.Context(), r.PathValue("id"), strings.TrimSpace(in.EnvKey))
	if err != nil {
		Fail(w, 409, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, 200, out)
}
