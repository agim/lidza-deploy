package control

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/agim/lidza-deploy/internal/agent"
	"github.com/agim/lidza-deploy/internal/buildinfo"
	"github.com/agim/lidza-deploy/internal/updates"
	"golang.org/x/mod/semver"
)

type UpdateTarget struct {
	ServerID string    `json:"server_id"`
	Name     string    `json:"name"`
	State    string    `json:"state"`
	Message  string    `json:"message,omitempty"`
	Started  time.Time `json:"started,omitempty"`
	// Updated is when State or Message last changed; the activity drawer
	// orders and expires finished targets by it.
	Updated time.Time `json:"updated,omitempty"`
	// Local marks the control panel's own host, which the plan updates last.
	Local bool `json:"local,omitempty"`
}
type UpdateSettings struct {
	Automatic  bool           `json:"automatic"`
	Latest     string         `json:"latest,omitempty"`
	Checked    time.Time      `json:"checked,omitempty"`
	CheckError string         `json:"check_error,omitempty"`
	Version    string         `json:"version,omitempty"`
	Targets    []UpdateTarget `json:"targets"`
	Channel    *UpdateChannel `json:"channel,omitempty"`
	Bundle     *UpdateBundle  `json:"bundle,omitempty"`
}

func localUpdateServer(s Server) bool {
	u, e := url.Parse(s.URL)
	if e != nil {
		return false
	}
	h := u.Hostname()
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}
func (c *Control) updateSettingsSnapshot() UpdateSettings {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := c.data.Updates
	v.Targets = slices.Clone(v.Targets)
	if v.Targets == nil {
		v.Targets = []UpdateTarget{}
	}
	return v
}
func (c *Control) saveUpdateSettings(v UpdateSettings) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	old := c.data.Updates
	v.Targets = slices.Clone(v.Targets)
	annotateUpdateQueue(v.Targets, old.Targets, time.Now().UTC())
	c.data.Updates = v
	if err := c.save(); err != nil {
		c.data.Updates = old
		return err
	}
	return nil
}

// Queue messages say why a target that is not being updated yet waits: the
// rollout updates one server at a time, in order, with the control panel's
// host last. The tick sets every other message (a move hold, a busy agent);
// these are only written where a target has no message of its own.
const (
	updateQueueNext   = "Starts with the next update check (within a minute)"
	updateQueueWaits  = "Waits for %s to finish updating"
	updateQueueFailed = "Waits for %s, whose update failed; retry the update after fixing it"
	updateQueueLast   = "; the control panel's host updates last"
	// updateUnreachable marks a remote server whose agent did not answer:
	// it has not received the release, so it says nothing about the
	// release, and the other servers, the control panel's host last, update
	// without it. It is asked again on every tick.
	updateUnreachable = "Agent unreachable; asked again every minute. The other servers update without it"
	// updateSkippedMessage is shown on a server left out of a signed rollout.
	updateSkippedMessage = "Left out of this update: its agent was installed from a different build and cannot verify this distribution's signed updates. Install this distribution's agent bundle on the server once; the other servers were not held back"
)

func updateQueueMessage(message string) bool {
	return message == "" || message == updateQueueNext || strings.HasPrefix(message, "Waits for ")
}

// annotateUpdateQueue gives each waiting target behind the rollout's
// current one the reason it waits, and stamps Updated on every target whose
// state or message changed since old.
func annotateUpdateQueue(targets, old []UpdateTarget, now time.Time) {
	head := -1
	for i, t := range targets {
		if t.State != "succeeded" && t.State != "skipped" && !(t.State == "waiting" && t.Message == updateUnreachable) {
			head = i
			break
		}
	}
	for i := range targets {
		t := &targets[i]
		if t.State == "waiting" && updateQueueMessage(t.Message) && head >= 0 {
			switch {
			case i == head:
				t.Message = updateQueueNext
			case targets[head].State == "failed":
				t.Message = fmt.Sprintf(updateQueueFailed, cmp.Or(targets[head].Name, targets[head].ServerID))
			default:
				t.Message = fmt.Sprintf(updateQueueWaits, cmp.Or(targets[head].Name, targets[head].ServerID))
				if i == len(targets)-1 && i > 0 && t.Local {
					t.Message += updateQueueLast
				}
			}
		}
		changed := true
		for _, o := range old {
			if o.ServerID == t.ServerID {
				changed = o.State != t.State || o.Message != t.Message
				if !changed {
					t.Updated = cmp.Or(t.Updated, o.Updated)
				}
			}
		}
		if changed || t.Updated.IsZero() {
			t.Updated = now
		}
	}
}

func updateInProgress(v UpdateSettings) bool {
	for _, t := range v.Targets {
		if t.State == "failed" {
			return false
		}
	}
	for _, t := range v.Targets {
		if t.State == "waiting" || t.State == "updating" {
			return true
		}
	}
	return false
}
func (c *Control) checkUpdateRelease(r *http.Request) error {
	latest, err := c.latestRelease(r)
	v := c.updateSettingsSnapshot() // a channel check records the verified bundle itself
	v.Checked = time.Now().UTC()
	v.CheckError = ""
	if err != nil {
		v.CheckError = err.Error()
	} else {
		v.Latest = latest
	}
	if e := c.saveUpdateSettings(v); e != nil {
		return e
	}
	return err
}
func (c *Control) updates(w http.ResponseWriter, r *http.Request) {
	if r.Method == "POST" || r.Method == "PATCH" {
		c.updateMu.Lock()
		defer c.updateMu.Unlock()
	}
	switch r.Method {
	case "PATCH":
		var in struct {
			Automatic bool `json:"automatic"`
		}
		if err := agent.Decode(w, r, &in); err != nil {
			agent.Fail(w, 400, err)
			return
		}
		if in.Automatic && !c.updatesAvailable() {
			agent.Fail(w, 409, errors.New("configure the signed update channel before enabling automatic updates"))
			return
		}
		v := c.updateSettingsSnapshot()
		v.Automatic = in.Automatic
		if err := c.saveUpdateSettings(v); err != nil {
			agent.Fail(w, 500, err)
			return
		}
		agent.JSON(w, 200, v)
		return
	case "POST":
		if r.PathValue("action") == "channel" {
			c.updateChannelRoute(w, r)
			return
		}
		if r.PathValue("action") == "check" {
			if err := c.checkUpdateRelease(r); err != nil {
				failAgent(w, err)
				return
			}
			agent.JSON(w, 200, c.updateSettingsSnapshot())
			return
		}
		if r.PathValue("action") != "install" {
			http.NotFound(w, r)
			return
		}
		v := c.updateSettingsSnapshot()
		if updateInProgress(v) {
			agent.Fail(w, 409, errors.New("an update is already in progress"))
			return
		}
		if err := c.checkUpdateRelease(r); err != nil {
			failAgent(w, err)
			return
		}
		v = c.updateSettingsSnapshot()
		if err := c.prepareUpdatePlan(v); err != nil {
			agent.Fail(w, 409, err)
			return
		}
		agent.JSON(w, 202, c.updateSettingsSnapshot())
		return
	}
	type host struct {
		ServerID string `json:"server_id"`
		Name     string `json:"name"`
		Local    bool   `json:"local"`
		Error    string `json:"error,omitempty"`
		agent.UpgradeStatus
	}
	hosts := []host{}
	for _, result := range c.readFleet(r, "/v1/upgrade") {
		h := host{ServerID: result.Server.ID, Name: result.Server.Name, Local: localUpdateServer(result.Server)}
		if result.Err != nil {
			h.Error = "Agent unavailable"
		} else if json.Unmarshal(result.Body, &h.UpgradeStatus) != nil {
			h.Error = "Invalid agent response"
		}
		hosts = append(hosts, h)
	}
	settings := c.updateSettingsSnapshot()
	supported := c.updatesAvailable()
	if !supported {
		settings.Automatic = false
		settings.Latest = "" // never advertise a public release to a signed distribution
	}
	if settings.Bundle != nil {
		settings.Bundle = &UpdateBundle{Version: settings.Bundle.Version, KeyID: settings.Bundle.KeyID} // manifest stays server-side
	}
	agent.JSON(w, 200, map[string]any{"settings": settings, "automatic_updates_supported": supported, "control_version": buildinfo.Version, "servers": hosts, "channel": c.channelView()})
}
func (c *Control) prepareUpdatePlan(v UpdateSettings) error {
	hosts := c.servers()
	if !slices.ContainsFunc(hosts, localUpdateServer) {
		return errors.New("connect the colocated agent on this control-panel host before updating the fleet")
	}
	if len(hosts) == 0 {
		return errors.New("connect a managed agent before updating")
	}
	slices.SortStableFunc(hosts, func(a, b Server) int {
		if localUpdateServer(a) == localUpdateServer(b) {
			return 0
		}
		if localUpdateServer(a) {
			return 1
		}
		return -1
	})
	v.Version = v.Latest
	v.Targets = []UpdateTarget{}
	for _, s := range hosts {
		v.Targets = append(v.Targets, UpdateTarget{ServerID: s.ID, Name: s.Name, State: "waiting", Local: localUpdateServer(s)})
	}
	return c.saveUpdateSettings(v)
}

// The framework's durable minute schedule runs this even when the browser is closed.
func (c *Control) updateTick(ctx context.Context) error {
	// A retained public rollout plan must never dispatch after a signed
	// distribution build takes over the panel, even when its last release
	// check is still fresh.
	if !c.updatesAvailable() {
		return nil
	}
	c.updateMu.Lock()
	defer c.updateMu.Unlock()
	r, _ := http.NewRequestWithContext(ctx, "GET", c.cfg.PublicURL, nil)
	v := c.updateSettingsSnapshot()
	if !updateInProgress(v) && time.Since(v.Checked) >= time.Hour {
		if err := c.checkUpdateRelease(r); err != nil {
			return err
		}
		v = c.updateSettingsSnapshot()
		// A failed release requires an explicit retry or a newer release.
		if v.Automatic && v.Latest != "" && v.Version != v.Latest {
			if err := c.prepareUpdatePlan(v); err != nil {
				return err
			}
			v = c.updateSettingsSnapshot()
		}
	}
	for i := range v.Targets {
		t := &v.Targets[i]
		if t.State == "failed" {
			// A host that reached this release by other means (for example a
			// manual bootstrap) no longer blocks the batch.
			var current agent.UpgradeStatus
			if err := c.agentCall(r, t.ServerID, "GET", "/v1/upgrade", nil, &current); err == nil && (current.Current == v.Version ||
				semver.IsValid(current.Current) && semver.IsValid(v.Version) && semver.Compare(current.Current, v.Version) > 0) {
				t.State, t.Message = "succeeded", "Release installed"
				if err := c.saveUpdateSettings(v); err != nil {
					return err
				}
				continue
			}
			return nil // Do not update the panel after a failed remote host.
		}
		if t.State == "succeeded" {
			continue
		}
		if t.State == "skipped" {
			// Installed by hand since: it counts as updated. Either way it
			// does not hold the rollout.
			var current agent.UpgradeStatus
			if err := c.agentCall(r, t.ServerID, "GET", "/v1/upgrade", nil, &current); err == nil && (current.Current == v.Version ||
				semver.IsValid(current.Current) && semver.IsValid(v.Version) && semver.Compare(current.Current, v.Version) > 0) {
				t.State, t.Message = "succeeded", "Release installed"
				if err := c.saveUpdateSettings(v); err != nil {
					return err
				}
			}
			continue
		}
		var status agent.UpgradeStatus
		if err := c.agentCall(r, t.ServerID, "GET", "/v1/upgrade", nil, &status); err != nil {
			if !t.Local && t.State == "waiting" {
				// An offline server must not hold the others, nor the control
				// panel's host, behind it: nothing was sent to it.
				t.Message = updateUnreachable
				if err := c.saveUpdateSettings(v); err != nil {
					return err
				}
				continue
			}
			t.Message = "Agent unavailable; will retry"
			return c.saveUpdateSettings(v)
		}
		if status.State == "upgrading" || status.State == "queued" {
			if t.Started.IsZero() {
				t.Started = time.Now().UTC()
			}
			if time.Since(t.Started) > 20*time.Minute {
				t.State = "failed"
				t.Message = "Update health checks did not finish; inspect the server updater"
				return c.saveUpdateSettings(v)
			}
			t.State = "updating"
			t.Message = status.Message
			return c.saveUpdateSettings(v)
		}
		if t.State == "updating" && status.State == "failed" {
			t.State = "failed"
			t.Message = status.Message
			return c.saveUpdateSettings(v)
		}
		needsPanel, local := false, false
		for _, host := range c.servers() {
			if host.ID != t.ServerID {
				continue
			}
			local = localUpdateServer(host)
			if local && semver.IsValid(buildinfo.Version) && semver.Compare(buildinfo.Version, v.Version) < 0 {
				needsPanel = true
			}
		}
		if !needsPanel && (status.Current == v.Version || (semver.IsValid(status.Current) && semver.Compare(status.Current, v.Version) > 0)) {
			t.State = "succeeded"
			t.Message = "Release installed"
			if err := c.saveUpdateSettings(v); err != nil {
				return err
			}
			continue
		}
		if !status.Supported {
			t.State = "failed"
			t.Message = "Run the current installer on this server to enable managed updates"
			return c.saveUpdateSettings(v)
		}
		if t.State == "updating" && status.State == "succeeded" {
			t.State = "waiting"
		}
		if t.State == "updating" && status.State == "idle" && time.Since(t.Started) > time.Minute {
			t.State = "waiting"
		}
		if t.State == "updating" {
			if time.Since(t.Started) > 20*time.Minute {
				t.State = "failed"
				t.Message = "Update did not complete; check server upgrade logs"
				return c.saveUpdateSettings(v)
			}
			return nil
		}
		// A running move must not be set back: an upgrade of this host
		// restarts the control panel, which relays every move's streams,
		// and an upgrade of a source or destination agent interrupts its
		// transfers. The target waits until the move reaches a safe point.
		if hold := c.updateMoveHold(t.ServerID, local); hold != "" {
			t.State, t.Message = "waiting", hold
			return c.saveUpdateSettings(v)
		}
		if c.channelConfigured() {
			// Only signed bundles may be dispatched on the signed channel.
			if !updates.ValidVersion(v.Version) || v.Bundle == nil || v.Bundle.Version != v.Version {
				t.State = "failed"
				t.Message = "Release plan is not a verified signed bundle; check for releases again"
				return c.saveUpdateSettings(v)
			}
			t.Message = "Transferring verified bundle"
			if err := c.saveUpdateSettings(v); err != nil {
				return err
			}
			if err := c.transferBundle(r, c.serverByID(t.ServerID), *v.Bundle, agentArch(status)); err != nil {
				if errors.Is(err, errAgentWithoutSignedUpdates) {
					// Nothing about the release failed: this host cannot take
					// any signed bundle until it is installed once by hand.
					// It is left out so the other servers still update.
					t.State, t.Message = "skipped", updateSkippedMessage
					if err := c.saveUpdateSettings(v); err != nil {
						return err
					}
					continue
				}
				t.State = "failed"
				t.Message = err.Error()
				return c.saveUpdateSettings(v)
			}
		}
		// Persist intent before the root helper can restart this process.
		t.State = "updating"
		t.Started = time.Now().UTC()
		t.Message = "Queuing verified release"
		if err := c.saveUpdateSettings(v); err != nil {
			return err
		}
		if err := c.agentCall(r, t.ServerID, "POST", "/v1/upgrade", map[string]string{"version": v.Version}, nil); err != nil {
			t.State = "waiting"
			t.Message = updateRefusal(err)
			return c.saveUpdateSettings(v)
		}
		return nil // Check readiness on the next durable tick before the next server.
	}
	return nil
}

// updatesAvailable reports whether this panel has a release source. Builds
// without pinned signing keys follow the project's published releases; a
// build that pins keys installs only bundles from its configured channel.
func (c *Control) updatesAvailable() bool {
	return c.releaseCheck != nil || c.channelConfigured() || !channelTrust().Configured()
}

// updateMoveHold names the move an update of server must wait for: for the
// control panel's own host (local) any move in a copy, for an agent a move
// whose source or destination it is. A move is in a copy while it runs,
// syncs, finishes or aborts with a step running; one waiting for the
// operator (planned, failed, at cutover or ready for the finish) is idle,
// and an update may proceed. The message is shown with the target on the
// Updates page.
func (c *Control) updateMoveHold(server string, local bool) string {
	c.mu.Lock()
	jobs := []MoveJob{}
	for _, job := range c.data.Moves {
		if moveInCopy(job) && (local || job.SourceServer == server || job.TargetServer == server) {
			jobs = append(jobs, job)
		}
	}
	c.mu.Unlock()
	if len(jobs) == 0 {
		return ""
	}
	// The oldest move names the wait, so the message is stable across ticks.
	slices.SortFunc(jobs, func(a, b MoveJob) int { return a.Created.Compare(b.Created) })
	job := jobs[0]
	target := job.TargetServer
	if s := c.serverByID(job.TargetServer); s.Name != "" {
		target = s.Name
	}
	return fmt.Sprintf("Waiting for the move of %s to %s to reach a safe point", job.AppID, target)
}

// moveInCopy reports whether a move is between checkpoints: its state has
// a runner and a step is running.
func moveInCopy(job MoveJob) bool {
	switch job.State {
	case moveStateRunning, moveStateSyncing, moveStateFinishing, moveStateAborting:
	default:
		return false
	}
	return slices.ContainsFunc(job.Steps, func(s MoveStep) bool { return s.Status == "running" })
}

func (c *Control) latestRelease(r *http.Request) (string, error) {
	if c.channelConfigured() {
		return c.channelLatest(r)
	}
	if c.releaseCheck != nil {
		return c.releaseCheck(r)
	}
	return agent.LatestRelease(r)
}

func (c *Control) serverByID(id string) Server {
	for _, s := range c.servers() {
		if s.ID == id {
			return s
		}
	}
	return Server{}
}

// updateRefusal says why a server did not take the release yet: the agent's
// own reason when it answered, so an operator knows what to look at.
func updateRefusal(err error) string {
	var refused *agentHTTPError
	if errors.As(err, &refused) && refused.message != "" {
		reason := refused.message
		if len(reason) > 240 {
			reason = reason[:240] + "…"
		}
		return "The server is not ready for the update: " + reason + ". Retrying every minute."
	}
	return "The server could not be reached; retrying every minute."
}
