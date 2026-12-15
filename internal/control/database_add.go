package control

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/agim/lidza-deploy/internal/agent"
)

// Adding a database to an existing application from the Databases page: a
// new PostgreSQL database on the application's server, whose URL the
// application reads from a variable the operator names. The hosting agent
// creates it, writes the variable and restarts or redeploys the application;
// no credential passes through the panel.

var addedDatabaseKey = regexp.MustCompile(`^[A-Z][A-Z0-9]*(_[A-Z0-9]+)*_DATABASE_URL$`)

var addedDatabaseSuffix = regexp.MustCompile(`[^a-z0-9]+`)

// addedDatabaseID names a container application's additional database:
// the application and the variable's own part, within the 48-character id.
func addedDatabaseID(app, key string) string {
	suffix := strings.Trim(addedDatabaseSuffix.ReplaceAllString(strings.ToLower(strings.TrimSuffix(key, "_DATABASE_URL")), "-"), "-")
	suffix = strings.TrimRight(suffix[:min(len(suffix), 12)], "-")
	return strings.TrimRight(app[:min(len(app), 47-len(suffix))], "-") + "-" + suffix
}

func (c *Control) addAppDatabase(w http.ResponseWriter, r *http.Request) {
	a, ok := c.app(r.PathValue("id"))
	if !ok || a.Retiring {
		http.NotFound(w, r)
		return
	}
	var in struct {
		EnvKey string `json:"env_key"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&in); err != nil {
		agent.Fail(w, 400, errors.New("invalid request"))
		return
	}
	key := strings.TrimSpace(in.EnvKey)
	if !addedDatabaseKey.MatchString(key) || len(key) > 64 {
		agent.Fail(w, 400, errors.New("name the variable for the new database in capitals, ending in _DATABASE_URL (for example QUEUE_DATABASE_URL)"))
		return
	}
	if a.Native != nil {
		var out agent.NativeDatabaseAdded
		if err := c.agentCall(r, a.ServerID, "POST", "/v1/native/apps/"+url.PathEscape(a.ID)+"/databases", map[string]string{"env_key": key}, &out); err != nil {
			failAgent(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		agent.JSON(w, 200, out)
		return
	}
	// A container application's database follows the daily schedule; it is
	// changed on the database's own page.
	request := agent.DatabaseRequest{ID: addedDatabaseID(a.ID, key), EnvKey: key, Mode: "local", Backup: agent.BackupPolicy{Hours: 24, Keep: 1}}
	if err := request.Validate(); err != nil {
		agent.Fail(w, 400, err)
		return
	}
	if err := c.agentCall(r, a.ServerID, "POST", "/v1/apps/"+url.PathEscape(a.ID)+"/database", request, nil); err != nil {
		failAgent(w, err)
		return
	}
	agent.JSON(w, 202, map[string]string{"resource": request.ID, "env_key": key, "status": "provisioning"})
}
