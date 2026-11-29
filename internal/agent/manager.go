package agent

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/agim/lidza-deploy/internal/release"
	"github.com/agim/lidza/pkg/credentials"
	"github.com/agim/lidza/pkg/gateway"
	"golang.org/x/sync/singleflight"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Runtime interface {
	Deploy(context.Context, App, string, string) (*Release, error)
	Remove(context.Context, *Release) error
	Ready(context.Context, *Release) error
	Logs(context.Context, *Release) (string, error)
}
type job struct {
	nativeRelease *nativeReleaseIntent
	// nativeRestart restarts a release-managed application after a
	// settings save (native_settings_apply.go).
	nativeRestart bool
	native        bool
	credentials   DeployRequest
	reload        bool
	backupIDs     []string
	app           App
	deployment    string
	token         string
}
type Manager struct {
	// plugins holds verified plugin manifests between the steps of an
	// install and one lock per plugin (plugins.go).
	plugins    *pluginStaging
	pluginOnce sync.Once
	// pluginHostState is the last status and maintenance of each plugin
	// (plugin_host.go).
	pluginHostState *pluginHostState
	pluginHostOnce  sync.Once

	// releasedReservations mirrors State.ReleasedReservations for
	// reservation checks made with or without m.mu held.
	releasedReservations atomic.Pointer[map[string]string]
	// publicHost is the name the control panel reaches this agent by
	// (public_host.go).
	publicHost atomic.Pointer[string]

	// moveTransfers counts running move exports, downloads and restores; an
	// agent upgrade waits for them because it restarts the agent.
	moveTransfers atomic.Int64
	// backupToolProblems are the pinned backup tools that changed and could
	// not be re-approved, by path; backupToolChecked and backupToolDpkg
	// schedule the next check (native_backup_tool.go). Guarded by mu.
	backupToolProblems map[string]backupToolProblem
	backupToolChecked  time.Time
	backupToolDpkg     time.Time
	// databaseConfigProblems are the changed database.yml files that were
	// not re-approved, by application id; databaseConfigChecked schedules
	// the next check (native_database_config.go). Guarded by mu.
	// databaseConfigMu serializes the checks themselves.
	databaseConfigProblems map[string]databaseConfigProblem
	databaseConfigChecked  time.Time
	databaseConfigMu       sync.Mutex
	nativeBackupRun        func(context.Context, string, []string) ([]NativeDatabaseBackupProof, error) // local gate fixture only
	nativePGExecutable     string                                                                       // local acceptance override; not a host configuration field
	nativeBuildCommand     func(context.Context, NativeApplication, string, []string) (string, error)
	nativeCheckout         func(context.Context, App, string, string) error
	nativeCommand          func(context.Context, []string) (string, error)
	// journal follows native service journals for the console collector;
	// journalSpawn builds its journalctl process in tests.
	journal      journalFollower
	journalSpawn func(context.Context, bool, []string) (*exec.Cmd, error)
	// Release engine fixtures; nil in production.
	nativeReleaseRun     func(context.Context, release.Command) error
	nativeReleaseUserRun func(context.Context, release.Command) error
	nativeReleaseSource  func(NativeReleasePolicy, string) release.Source
	// nativeRestartHook replaces release.Restart in tests.
	nativeRestartHook          func(context.Context, release.Plan) (release.Result, error)
	nativeCrontabCommand       func(context.Context, string, []string) (string, string, error)
	nativeReleaseHealthAddress string
	nativeReleaseHealthTLS     *tls.Config
	nativeOperations           map[string]bool
	ingressError               error
	serviceTLS                 *serviceTLSController
	gatewayKeys                map[string]gatewayPKI
	gatewayMu                  sync.Mutex
	gatewayClients             map[string]*gateway.Transport
	gatewayTLS                 *tls.Config
	gatewayVerify              func(http.Handler) http.Handler
	gatewayConfig              *GatewayConfig // effective host gateway: configured or automatic
	gatewayAuto                bool           // the agent serves its automatic gateway itself
	gatewaySetupMu             sync.Mutex     // serialises automatic gateway setup
	lastDiagnosticSave         time.Time
	consoleJobs                map[string]*consoleJob
	maintenanceOnce            sync.Once
	maintenanceRun             func(context.Context, string, ...string) (string, error)
	clickhouseFlights          singleflight.Group
	clickhouseProvision        func(context.Context, ClickHouseResource) error
	hostMu                     sync.Mutex
	hostCache                  map[string]hostVerdict
	hostFlights                singleflight.Group
	hostSlots                  chan struct{}
	lifecycle                  map[string]bool
	// stackRecoveryFailed are applications whose interrupted release switch
	// could not be completed at start, with the reason (stack_recovery.go).
	stackRecoveryFailed map[string]string
	cacheProvision      func(context.Context, CacheResource) error
	reportMu            sync.Mutex
	reportWake          chan struct{}
	cpuTotal, cpuIdle   float64
	ingressMu           sync.Mutex
	logAccessMu         sync.Mutex // serialises system log access reconciles (native_log_access.go)
	logAccessBooted     bool
	ingressDetected     *HostIngressStatus
	caddyTLSMu          sync.Mutex
	caddyTLS            *CaddyTLSReport           // latest TLS automation upkeep (caddy_tls_failover.go)
	caddyCerts          map[string]caddyCertState // certificate status of managed hostnames
	domainWake          chan struct{}
	domains             map[string]DomainStatus
	mailProbes          map[string]mailProbeResult // latest mail-port probe by application (mail_tls.go)
	databaseSlots       chan struct{}
	mu                  sync.Mutex
	removing            map[string]bool
	moveFileOps         map[string]bool // file transfers of moves, by application
	progress            progressRegistry
	build               buildResources
	key                 []byte
	cfg                 Config
	data                diskState
	runtime             Runtime
	queue               chan job
	ctx                 context.Context
	cancel              context.CancelFunc
	wg                  sync.WaitGroup
	// linkMu guards linkCancel, the running agent link (control_link.go).
	linkMu     sync.Mutex
	linkCancel context.CancelFunc

	// Per-application access logs (access_log.go): accessLogMu serialises
	// the passes; accessLogResults (guarded by mu) is the latest pass by
	// application, accessLogVersion the cached Caddy version.
	accessLogMu             sync.Mutex
	accessLogWake           chan struct{}
	accessLogResults        map[string]accessLogResult
	accessLogVersion        string
	accessLogVersionChecked time.Time
}

func NewManager(parent context.Context, cfg Config, rt Runtime) (*Manager, error) {
	if err := cfg.validateHostnames(); err != nil {
		return nil, err
	}
	if cfg.IngressOnly {
		return nil, errors.New("ingress_only must use NewIngressReader, not a deployment manager")
	}
	ctx, cancel := context.WithCancel(parent)
	m := &Manager{hostCache: map[string]hostVerdict{}, hostSlots: make(chan struct{}, 8), lifecycle: map[string]bool{}, reportWake: make(chan struct{}, 1), domains: map[string]DomainStatus{}, domainWake: make(chan struct{}, 1), accessLogWake: make(chan struct{}, 1), databaseSlots: make(chan struct{}, 2), cfg: cfg, runtime: rt, queue: make(chan job, 16), ctx: ctx, cancel: cancel, data: diskState{Apps: map[string]App{}}}
	if err := os.MkdirAll(cfg.DataDir, 0700); err != nil {
		cancel()
		return nil, err
	}
	if _, err := credentials.Generate(cfg.DataDir); err != nil {
		cancel()
		return nil, err
	}
	key, err := credentials.Key(cfg.DataDir)
	if err != nil {
		cancel()
		return nil, err
	}
	m.key = key
	if err := m.load(); err != nil {
		cancel()
		return nil, err
	}
	if err := m.recoverNativePublications(); err != nil {
		cancel()
		return nil, err
	}
	for _, app := range m.data.Apps {
		if err := m.checkReservedDomains(app); err != nil {
			cancel()
			return nil, err
		}
	}
	if err := m.initGateway(); err != nil {
		cancel()
		return nil, err
	}
	if m.data.Tasks == nil {
		m.data.Tasks = map[string]Task{}
	}
	for key, t := range m.data.Tasks {
		if t.Launching {
			t.Launching = false
			t.Running = false
			m.data.Tasks[key] = t
		}
		if t.Running && t.Mode == "schedule" {
			t.Running = false
			t.Error = "agent restarted during command; inspect before retry"
			m.data.Tasks[key] = t
		}
	}
	if m.data.ClickHouses == nil {
		m.data.ClickHouses = map[string]ClickHouseResource{}
	}
	if m.data.Caches == nil {
		m.data.Caches = map[string]CacheResource{}
	}
	if m.data.StorageVolumes == nil {
		m.data.StorageVolumes = map[string]string{}
	}
	for id, c := range m.data.Caches {
		if c.Operation {
			if c.Previous != nil {
				c = *c.Previous
			}
			c.Previous = nil
			c.Operation = false
			c.Error = "Agent restarted during cache provisioning; retry cache setup."
			m.data.Caches[id] = c
		}
	}
	if m.data.StackVolumes == nil {
		m.data.StackVolumes = map[string][]string{}
	}
	if m.data.StackTransitions == nil {
		m.data.StackTransitions = map[string]StackTransition{}
	}
	m.serviceTLS, err = newServiceTLSController(cfg)
	if err != nil {
		cancel()
		return nil, err
	}
	for _, a := range m.data.Apps {
		m.serviceTLS.setOwner(a)
	}
	if d, ok := rt.(*Docker); ok {
		d.serviceTLS = m.serviceTLS
		d.stackTransition = m.recordStackTransition
		d.prepareRuntime = m.preflightRuntime
		d.prepareStackRuntime = m.prepareStack
		d.gatewayClient = m.gatewayClient
		d.runtimeDiagnostics = func(ctx context.Context, a App) context.Context {
			return m.deploymentDiagnostics(ctx, job{app: a, deployment: deploymentID(ctx)})
		}
	}
	if m.data.Databases == nil {
		m.data.Databases = map[string]Database{}
	}
	for id, d := range m.data.Databases {
		d.Backup.Keep = 1
		m.data.Databases[id] = d
		if d.Operation != "" {
			d.Operation = ""
			d.Error = "agent restarted during database operation; retry"
			d.Event = newID()
			m.data.Databases[id] = d
		}
	}
	for id, a := range m.data.Apps {
		if a.Restoring {
			a.Restoring = false
			m.data.Apps[id] = a
		}
		if a.Bindings == nil {
			a.Bindings = map[string]string{}
			if _, ok := m.data.Databases[id]; ok && m.data.BindingsVersion == 0 {
				a.Bindings["DATABASE_URL"] = id
			}
			if a.Current != nil && a.Current.DatabaseIDs == nil {
				copy := *a.Current
				copy.DatabaseIDs = slices.Compact(slices.Sorted(maps.Values(a.Bindings)))
				a.Current = &copy
			}
			m.data.Apps[id] = a
		}
	}
	m.data.BindingsVersion = 1
	if m.data.Apps == nil {
		m.data.Apps = map[string]App{}
	}
	for i := range m.data.Deployments {
		d := &m.data.Deployments[i]
		if d.Status == "queued" || d.Status == "building" {
			d.Status = "failed"
			d.Error = "agent restarted; retry deployment"
			now := time.Now().UTC()
			d.Finished = &now
		}
	}
	if m.data.Maintenance == nil {
		m.data.Maintenance = &MaintenanceState{Policy: defaultMaintenancePolicy()}
	}
	m.data.Maintenance.Running = false
	if err := m.save(); err != nil {
		cancel()
		return nil, err
	}
	if _, ok := rt.(*Docker); ok {
		cleanup, stop := context.WithTimeout(ctx, 30*time.Second)
		removeLegacyBoundedBuilder(cleanup, cfg.DataDir)
		stop()
	}
	if err := m.recoverStackTransitions(); err != nil {
		cancel()
		return nil, err
	}
	m.enforceStoppedApps()
	m.reconcilePublicPorts()
	// Docker can assign new ephemeral host ports after container/daemon restarts.
	m.reconcileRoutes()
	m.wg.Add(1)
	go m.routeLoop()
	if _, ok := rt.(*Docker); ok {
		m.wg.Add(1)
		go m.serviceTLSLoop()
		m.wg.Add(1)
		go m.mailProbeLoop()
	}
	m.wg.Add(1)
	go m.work()
	m.wg.Add(1)
	go m.consoleLoop()
	m.wg.Add(1)
	go m.hostIngressLoop()
	m.wg.Add(1)
	go m.caddyTLSLoop()
	m.wg.Add(1)
	go m.controlRouteLoop()
	m.startControlLink()
	m.wg.Add(1)
	go m.redirectLoop()
	m.wg.Add(1)
	go m.archiveLoop()
	m.wg.Add(1)
	go m.responseHeadersLoop()
	m.wg.Add(1)
	go m.archiveLeftoversLoop()
	m.wg.Add(1)
	go m.swapLoop()
	m.wg.Add(1)
	go m.accessLogLoop()
	m.migrateConsoleService()
	m.migrateControlBootService()
	if cfg.TLSListen != "" {
		m.wg.Add(1)
		go m.domainLoop()
	}
	return m, nil
}
func (m *Manager) path() string { return filepath.Join(m.cfg.DataDir, "state.json") }
func (m *Manager) Close() {
	m.cancel()
	m.wg.Wait()
	m.gatewayMu.Lock()
	defer m.gatewayMu.Unlock()
	for _, client := range m.gatewayClients {
		client.CloseIdleConnections()
	}
}
func newID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
func (m *Manager) Apps() []App {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]App, 0, len(m.data.Apps))
	for _, a := range m.data.Apps {
		a.Env = nil
		a.EnvKinds = nil
		a.DomainStatus = nil
		a.AdditionalDomains = slices.Clone(a.AdditionalDomains)
		a.RedirectDomains = slices.Clone(m.data.Redirects[a.ID])
		a.DomainStatuses = m.domainStatusesLocked(a)
		a.Warnings = m.mailWarningsLocked(a)
		if m.cfg.TLSListen != "" {
			status, ok := m.domains[a.ID]
			if !ok || status.Domain != a.Domain {
				status = DomainStatus{Domain: a.Domain, State: "waiting_dns", RecheckSeconds: int(domainPendingInterval / time.Second)}
			}
			a.DomainStatus = &status
		}
		out = append(out, a)
	}
	slices.SortFunc(out, func(a, b App) int { return cmp.Compare(a.ID, b.ID) })
	return out
}
func (m *Manager) Deployments() []Deployment {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := append([]Deployment{}, m.data.Deployments...)
	active := ""
	for _, d := range out {
		if d.Status == "building" {
			active = d.AppID
		}
	}
	holder, _, building := m.build.gate.current()
	for i := range out {
		out[i].Duration = deploymentDuration(out[i])
		out[i].Progress = m.progress.snapshot(deploymentProgressKey(out[i].ID))
		if out[i].Progress != nil || out[i].Status != "queued" {
			continue
		}
		// Deployments run one at a time: a queued one waits for the
		// build (or the release) that is running.
		switch {
		case building && holder != out[i].AppID:
			out[i].Progress = &Progress{Phase: buildWaitingPhase(holder), StartedAt: out[i].Created, UpdatedAt: out[i].Created}
		case active != "" && active != out[i].AppID:
			out[i].Progress = &Progress{Phase: "waiting for another deployment on this server (deploying " + active + ")", StartedAt: out[i].Created, UpdatedAt: out[i].Created}
		}
	}
	return out
}
func (m *Manager) Upsert(a App) error {
	if err := a.Validate(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.busy(a.ID) || m.data.Apps[a.ID].Restoring {
		return errors.New("application has an active deployment")
	}
	if _, native := m.data.NativeApps[a.ID]; native {
		return errors.New("application ID belongs to a native application")
	}
	old, exists := m.data.Apps[a.ID]
	if exists {
		if a.Runtime == "" {
			a.Runtime = old.Runtime
		}
		if a.Rails == nil {
			a.Rails = old.Rails
		}
		if a.runtimeKind() != old.runtimeKind() {
			return errors.New("changing application language requires a new application")
		}
	}
	for key, value := range a.Env {
		if strings.HasPrefix(key, gatewayEnvPrefix) && (!exists || old.Env[key] != value) {
			return errors.New("gateway transport settings are managed by the agent")
		}
	}
	if exists && a.RuntimeProfile == "" {
		a.RuntimeProfile = old.RuntimeProfile
	}
	if exists && old.Current != nil && (old.RuntimeProfile == "") != (a.RuntimeProfile == "") {
		return errors.New("changing runtime family requires a new application")
	}
	if exists && a.AdditionalDomains == nil {
		a.AdditionalDomains = slices.Clone(old.AdditionalDomains)
	}
	if err := a.Validate(); err != nil {
		return err
	}
	if err := m.checkReservedDomains(a); err != nil {
		return err
	}
	if err := m.checkNativeDomainsLocked(a); err != nil {
		return err
	}
	if err := m.checkRedirectHostsLocked(a.Hostnames(), ""); err != nil {
		return err
	}
	a.RedirectDomains = nil
	if m.removing[a.ID] || m.data.Caches[a.ID].Operation {
		return errors.New("application cleanup or cache operation is active")
	}
	a.ResourceID = old.ResourceID // Never accept a caller-selected resource identity.
	if !exists && m.hasRetainedResourcesLocked(a.ID) {
		prefix := a.ID
		if len(prefix) > 23 {
			prefix = strings.TrimRight(prefix[:23], "-")
		}
		a.ResourceID = prefix + "-" + newID()
	}
	for key := range old.Bindings {
		if a.Env != nil && a.Env[key] != old.Env[key] {
			return errors.New("database variables are managed by database attachments")
		}
	}

	if old.Retiring || a.Retiring {
		return errors.New("application is being removed")
	}
	if !exists && len(m.data.Apps) >= 100 {
		return errors.New("agent application limit reached")
	}
	for id, other := range m.data.Apps {
		if id != a.ID && a.DomainsOverlap(other) {
			return errors.New("domain already assigned")
		}
	}
	a.AdditionalDomains = slices.Clone(a.AdditionalDomains)
	a.DomainStatuses = nil
	a.DefaultsApplied = old.DefaultsApplied
	a.EnvSources = maps.Clone(old.EnvSources)
	if a.EnvSources == nil {
		a.EnvSources = map[string]string{}
	}
	for k := range a.Env {
		delete(a.EnvSources, k)
	}
	a.DomainStatus = nil
	a.Restoring = old.Restoring
	a.Maintenance = old.Maintenance
	a.Stopped = old.Stopped
	a.Bindings = old.Bindings
	if exists && m.data.StorageVolumes[a.ID] != "" && a.Env != nil && !a.isRails() {
		a.Env = maps.Clone(a.Env)
		if dir := a.Env["STORAGE_DIR"]; dir != "" && dir != appStorageMount {
			return errors.New("STORAGE_DIR is managed by the persistent storage attachment")
		}
		a.Env["STORAGE_DIR"] = appStorageMount
	}
	if c := m.data.Caches[a.ID]; exists && c.Mode != "" {
		if c.Operation {
			return errors.New("cache operation is active")
		}
		if c.Ready && a.Env != nil {
			a.Env = maps.Clone(a.Env)
			if value := a.Env["CACHE_URL"]; value != "" && value != old.Env["CACHE_URL"] {
				return errors.New("CACHE_URL is managed through cache attachments")
			}
			a.Env["CACHE_URL"] = old.Env["CACHE_URL"]
			if a.Env["CACHE_PREFIX"] == "" && old.Env["CACHE_PREFIX"] != "" {
				a.Env["CACHE_PREFIX"] = old.Env["CACHE_PREFIX"]
			}
		}
	}
	if c := m.data.ClickHouses[a.ID]; exists && c.Ready && a.Env != nil {
		a.Env = maps.Clone(a.Env)
		for key, value := range c.env() {
			if given := a.Env[key]; given != "" && given != value {
				return errors.New("ClickHouse connection is managed by the hosting agent")
			}
			a.Env[key] = value
		}
	}
	if exists {
		a.BackupBeforeDeploy = old.BackupBeforeDeploy
	}
	a.Current = old.Current
	a.Previous = old.Previous
	if a.Env == nil {
		a.Env = old.Env
	}
	if a.EnvKinds == nil {
		a.EnvKinds = old.EnvKinds
	}
	// Managed ingress values survive full updates and remain credential metadata.
	a.Env = maps.Clone(a.Env)
	a.EnvKinds = maps.Clone(a.EnvKinds)
	for key, value := range old.Env {
		if strings.HasPrefix(key, gatewayEnvPrefix) {
			if a.Env == nil {
				a.Env = map[string]string{}
			}
			if a.EnvKinds == nil {
				a.EnvKinds = map[string]string{}
			}
			a.Env[key] = value
			a.EnvKinds[key] = EnvironmentCredential
			a.EnvSources[key] = "agent-gateway"
		}
	}
	// New applications apply their committed schema before startup. Existing
	// applications keep their migration policy, including an explicit opt-out.
	if _, supplied := a.Env["DB_MIGRATE"]; !supplied && !a.isRails() {
		if value, configured := old.Env["DB_MIGRATE"]; configured || !exists {
			a.Env = maps.Clone(a.Env)
			if a.Env == nil {
				a.Env = map[string]string{}
			}
			if !exists {
				value = "true"
				a.EnvSources["DB_MIGRATE"] = "built-in"
			}
			a.Env["DB_MIGRATE"] = value
		}
	}
	if a.isRails() {
		for _, key := range []string{"RAILS_MASTER_KEY", "SECRET_KEY_BASE", "ACTIVE_RECORD_ENCRYPTION_PRIMARY_KEY", "ACTIVE_RECORD_ENCRYPTION_DETERMINISTIC_KEY", "ACTIVE_RECORD_ENCRYPTION_KEY_DERIVATION_SALT"} {
			if a.Env[key] == "" && old.Env[key] != "" {
				if a.Env == nil {
					a.Env = map[string]string{}
				}
				a.Env[key] = old.Env[key]
			}
		}
	}
	// Full app updates that omit secrets must not rotate an existing identity.
	if a.Env["AUTH_SECRET"] == "" && old.Env["AUTH_SECRET"] != "" {
		a.Env = maps.Clone(a.Env)
		a.Env["AUTH_SECRET"] = old.Env["AUTH_SECRET"]
	}
	var err error
	if !exists {
		a, err = provisionMasterKey(a)
		if err != nil {
			return err
		}
	} else if a.Env["LIDZA_MASTER_KEY"] == "" && old.Env["LIDZA_MASTER_KEY"] != "" {
		a.Env = maps.Clone(a.Env)
		a.Env["LIDZA_MASTER_KEY"] = old.Env["LIDZA_MASTER_KEY"]
	}
	a, _, err = provisionAuthSecret(a)
	if err != nil {
		return err
	}
	a.EnvKinds = normalizeEnvironmentKinds(a.Env, a.EnvKinds)
	if err := a.Validate(); err != nil {
		return err
	}
	before := m.resourceSnapshotLocked()
	if !exists {
		m.archiveResourcesLocked(a.ID) // Migrate orphaned resources from older removals.
	}
	m.data.Apps[a.ID] = a
	if err := m.save(); err != nil {
		m.data = before
		return err
	}
	if m.serviceTLS != nil {
		m.serviceTLS.setOwner(a)
	}
	return nil
}
func (m *Manager) busy(id string) bool {
	// A switch whose recovery failed is not work in progress: it waits for
	// a new deployment, and must not block that or the agent's updates.
	if _, pending := m.data.StackTransitions[id]; pending && m.stackRecoveryFailed[id] == "" {
		return true
	}
	if m.lifecycle[id] {
		return true
	}
	for _, d := range m.data.Deployments {
		if d.AppID == id && (d.Status == "queued" || d.Status == "building") {
			return true
		}
	}
	return false
}
func (m *Manager) Enqueue(id string, req DeployRequest) (Deployment, error) {
	m.mu.Lock()
	_, native := m.data.NativeApps[id]
	m.mu.Unlock()
	if native {
		return m.enqueueNativeStatic(id, req)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.data.Apps[id]
	if !ok || a.Retiring {
		return Deployment{}, errors.New("application unavailable")
	}
	return m.queueLocked(a, req, false)
}
func (m *Manager) queueLocked(a App, req DeployRequest, reload bool, changes ...[]string) (Deployment, error) {
	wasStopped := a.Stopped
	if a.Stopped && !req.resume {
		if reload {
			return Deployment{}, m.save()
		}
		return Deployment{}, errors.New("application is stopped; start it before deploying")
	}
	if req.resume {
		a.UseRecordedSelection = wasStopped
		a.Stopped = false
	}
	if m.upgradePending() {
		return Deployment{}, errors.New("agent upgrade in progress")
	}
	if a.Restoring {
		return Deployment{}, errors.New("wait for database restore")
	}
	if err := validateCheckoutCredential(req); err != nil {
		return Deployment{}, err
	}
	if len(req.Key) > 200 || len(req.Token) > 4096 {
		return Deployment{}, errors.New("request exceeds limit")
	}
	if req.Key != "" {
		for _, d := range m.data.Deployments {
			if d.AppID == a.ID && d.Key == req.Key {
				return d, nil
			}
		}
	}
	if reload && m.busy(a.ID) {
		return Deployment{}, errors.New("application has an active deployment or reload")
	}
	if reload && a.Current == nil {
		return Deployment{}, nil
	}
	if reload {
		if _, ok := m.runtime.(interface {
			Reload(context.Context, App, string) (*Release, error)
		}); !ok {
			return Deployment{}, errors.New("runtime does not support reload")
		}
	}
	var ids []string
	networks := map[string]bool{}
	if c := m.data.ClickHouses[a.ID]; c.Ready {
		networks[c.Network] = true
	}
	if c := m.data.Caches[a.ID]; c.Mode != "" {
		if c.Operation {
			return Deployment{}, errors.New("wait for cache provisioning")
		}
		if c.Ready && c.Mode == "local" {
			networks[c.Network] = true
		}
	}
	for _, id := range a.Bindings {
		d, ok := m.data.Databases[id]
		if !ok || !d.Ready || d.Operation != "" {
			return Deployment{}, errors.New("attached database not ready or busy")
		}
		ids = append(ids, id)
		if d.Network != "" {
			networks[d.Network] = true
		}
	}
	if a.Current != nil {
		ids = append(ids, a.Current.DatabaseIDs...)
	}
	a.Networks = slices.Sorted(maps.Keys(networks))
	a.BindingNetworks = map[string]string{}
	seenDatabases := map[string]bool{}
	for key, id := range a.Bindings {
		db := m.data.Databases[id]
		a.BindingNetworks[key] = db.Network
		if db.Mode == "local" && !seenDatabases[id] {
			a.DatabaseBudgets = append(a.DatabaseBudgets, databaseResourceBudget(db))
			seenDatabases[id] = true
		}
	}
	a.StorageVolume = m.data.StorageVolumes[a.ID]
	ids = slices.Compact(slices.Sorted(slices.Values(ids)))
	if len(m.queue) == cap(m.queue) {
		return Deployment{}, errors.New("deployment queue full; retry later")
	}
	// Backfill older apps only when explicitly deployed/reloaded. Persist before
	// enqueueing so concurrent requests, retries and restarts reuse the same key.
	oldApp := m.data.Apps[a.ID]
	if err := ValidateRuntimeDefaults(req.DefaultsRuntime, req.Defaults); err != nil {
		return Deployment{}, err
	}
	if !reload {
		a = m.initialDefaults(a, defaultsFor(a, req))
	}
	var err error
	a, _, err = provisionAuthSecret(a)
	if err != nil {
		return Deployment{}, err
	}
	if err := a.Validate(); err != nil {
		return Deployment{}, err
	}
	updated := oldApp
	updated.Env = maps.Clone(a.Env)
	updated.EnvSources = maps.Clone(a.EnvSources)
	updated.DefaultsApplied = a.DefaultsApplied
	m.data.Apps[a.ID] = updated
	d := Deployment{ID: newID(), AppID: a.ID, Status: "queued", Created: time.Now().UTC(), Key: req.Key, Kind: "deploy", Branch: a.Branch, Domain: a.Domain, Changes: changeKeys(m.data.Apps[a.ID], a)}
	if len(changes) > 0 {
		d.Changes = slices.Clone(changes[0])
	}
	if reload {
		d.Kind = "reload"
	}
	if req.resume {
		d.Kind = "start"
	}
	before := slices.Clone(m.data.Deployments)
	m.data.Deployments = append(m.data.Deployments, d)
	if len(m.data.Deployments) > 500 {
		m.data.Deployments = m.data.Deployments[1:]
	}
	if err := m.save(); err != nil {
		m.data.Deployments = before
		m.data.Apps[a.ID] = oldApp
		return Deployment{}, err
	}
	m.queue <- job{app: a, deployment: d.ID, credentials: req, token: req.Token, reload: reload, backupIDs: ids}
	return d, nil
}
func (m *Manager) Reload(id string) (Deployment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.data.Apps[id]
	if !ok || a.Retiring || a.Stopped {
		return Deployment{}, errors.New("application unavailable")
	}
	if a.Current == nil {
		return Deployment{}, errors.New("deploy the application before reloading")
	}
	return m.queueLocked(a, DeployRequest{}, true)
}
func (m *Manager) update(id, status string, release *Release, err error) error {
	for i := range m.data.Deployments {
		d := &m.data.Deployments[i]
		if d.ID != id {
			continue
		}
		d.Status = status
		if status == "building" {
			now := time.Now().UTC()
			d.Started = &now
		}
		if release != nil {
			d.Commit = release.Commit
			d.CommitMessage = release.CommitMessage
		}
		if err != nil {
			d.Error = err.Error()
		}
		if status == "live" || status == "failed" || status == "setup_required" || status == "prepared" {
			now := time.Now().UTC()
			d.Finished = &now
		}
		break
	}
	return m.save()
}
func (m *Manager) work() {
	defer m.wg.Done()
	for {
		select {
		case <-m.ctx.Done():
			return
		case j := <-m.queue:
			if j.native {
				if j.nativeRestart {
					m.workNativeRestart(j)
				} else if j.nativeRelease != nil {
					m.workNativeRelease(j)
				} else {
					m.workNativeStatic(j)
				}
				continue
			}
			m.mu.Lock()
			err := m.update(j.deployment, "building", nil, nil)
			m.mu.Unlock()
			if err != nil {
				continue
			}
			ctx, cancel := context.WithTimeout(m.ctx, 2*time.Hour)
			ctx = m.deploymentDiagnostics(ctx, j)
			ctx = withBuildSlot(ctx, m.containerBuildSlot(j.app.ID))
			commandDiagnostic(ctx, "deployment", "Preparing deployment prerequisites.")
			var release *Release
			if _, containers := m.runtime.(*Docker); containers {
				// The first container application on a server installs Docker.
				err = ensureDocker(ctx, m)
			}
			if err == nil && (j.app.BackupBeforeDeploy == nil || *j.app.BackupBeforeDeploy) {
				then := "The image build starts after this completes."
				if j.reload {
					then = "The application restarts with its new settings after this completes."
				}
				err = m.backupBeforeRelease(withBackupThen(ctx, then), j.backupIDs)
			}
			if err == nil && j.credentials.CredentialURL != "" {
				j.token, err = m.checkoutCredential(ctx, j.credentials)
			}
			if err == nil {
				runCtx, stopRun := context.WithTimeout(ctx, 20*time.Minute)
				if j.reload {
					release, err = m.runtime.(interface {
						Reload(context.Context, App, string) (*Release, error)
					}).Reload(runCtx, j.app, j.deployment)
				} else {
					runCtx = m.deploymentDiagnostics(runCtx, j)
					release, err = m.runtime.Deploy(runCtx, j.app, j.deployment, j.token)
				}
				stopRun()
			}
			if release != nil {
				release.DatabaseIDs = slices.Compact(slices.Sorted(maps.Values(j.app.Bindings)))
			}
			j.token = ""
			m.mu.Lock()
			var retired *Release
			if err == nil {
				old := m.data.Apps[j.app.ID]
				a := old
				retired = a.Previous
				a.Previous = a.Current
				a.Current = release
				if j.credentials.resume {
					a.Stopped = false
				}
				m.data.Apps[a.ID] = a
				pending, pendingExists := m.data.StackTransitions[a.ID]
				delete(m.data.StackTransitions, a.ID)
				status := "live"
				if release.Stack != nil && release.Stack.Bootstrap {
					status = "setup_required"
				}
				if saveErr := m.update(j.deployment, status, release, nil); saveErr != nil {
					if pendingExists {
						m.data.StackTransitions[a.ID] = pending
					}
					m.data.Apps[a.ID] = old
					err = fmt.Errorf("persist activation: %w", saveErr)
				}
			}
			if err != nil {
				_ = m.update(j.deployment, "failed", nil, err)
			}
			m.mu.Unlock()
			if err == nil {
				m.wakeDomains()
				m.checkReleaseMail(ctx, j, release)
			}
			cancel()
			cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
			if err != nil && release != nil {
				_ = m.runtime.Remove(cleanup, release)
				if release.Stack != nil && j.app.Current != nil {
					if d, ok := m.runtime.(*Docker); ok {
						if d.setReleaseRunning(cleanup, j.app.Current, true) == nil {
							_ = m.recordStackTransition(j.app.ID, nil, nil, false)
						}
					}
				}
			}
			if err == nil && retired != nil {
				_ = m.runtime.Remove(cleanup, retired)
			}
			stop()
		}
	}
}
func (m *Manager) Rollback(ctx context.Context, id string) error {
	m.mu.Lock()
	_, native := m.data.NativeApps[id]
	m.mu.Unlock()
	if native {
		return m.rollbackNativeStatic(id)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.data.Apps[id]
	if !ok || a.Retiring || a.Stopped || a.Previous == nil {
		return errors.New("no previous release")
	}
	if m.busy(id) {
		return errors.New("deployment active")
	}
	if err := validateGatewayRollback(a); err != nil {
		return err
	}
	if a.Previous.Stack != nil {
		return m.rollbackStackLocked(ctx, a)
	}
	if rt, ok := m.runtime.(lifecycleRuntime); ok {
		if err := rt.SetRunning(ctx, []string{a.Previous.Container}, true); err != nil {
			return err
		}
	}
	if rt, ok := m.runtime.(routeRuntime); ok {
		ports, err := rt.PublishedPorts(ctx, []string{a.Previous.Container})
		if err != nil {
			return err
		}
		copy := *a.Previous
		copy.Port = ports[copy.Container]
		a.Previous = &copy
	}
	if err := m.runtime.Ready(ctx, a.Previous); err != nil {
		return fmt.Errorf("previous release is unhealthy: %w", err)
	}
	old := a
	a.Current, a.Previous = a.Previous, a.Current
	m.data.Apps[id] = a
	if err := m.save(); err != nil {
		m.data.Apps[id] = old
		return err
	}
	return nil
}
func (m *Manager) Current(id string) *Release {
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.data.Apps[id]
	return a.Current
}
func (m *Manager) Target(host string) *Release {
	a, ok := m.hostApplication(m.ctx, host)
	if !ok || a.Stopped || a.Retiring {
		return nil
	}
	return a.Current
}
