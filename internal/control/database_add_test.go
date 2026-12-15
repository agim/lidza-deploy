package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/agim/lidza-deploy/internal/agent"
)

func TestAddedDatabaseNames(t *testing.T) {
	for key, want := range map[string]string{"QUEUE_DATABASE_URL": "shop-queue", "REPORTS_2_DATABASE_URL": "shop-reports-2", "BACKGROUND_JOBS_QUEUE_DATABASE_URL": "shop-background-j"} {
		if got := addedDatabaseID("shop", key); got != want {
			t.Errorf("%s: %s, want %s", key, got, want)
		}
	}
	long := strings.Repeat("a", 48)
	if got := addedDatabaseID(long, "QUEUE_DATABASE_URL"); len(got) > 48 || !strings.HasSuffix(got, "-queue") {
		t.Errorf("long application id: %s (%d)", got, len(got))
	}
	for _, key := range []string{"DATABASE_URL", "queue_DATABASE_URL", "QUEUE_URL", "QUEUE__DATABASE_URL", "_DATABASE_URL", "QUEUE DATABASE_URL"} {
		if addedDatabaseKey.MatchString(key) {
			t.Errorf("%q accepted", key)
		}
	}
}

// The route reaches the agent for both runtimes through every guard the
// panel puts in front of an application's routes.
func TestAddingADatabasePassesTheGuardsForBothRuntimes(t *testing.T) {
	const pattern = "POST /api/control/apps/{id}/databases"
	c := &Control{data: saved{Apps: map[string]Application{
		"rails": {ID: "rails", ServerID: "host", Native: &agent.NativeApplication{ID: "rails", Name: "rails", Runtime: "rails"}},
		"go":    {ID: "go", ServerID: "host"},
	}}}
	for _, id := range []string{"rails", "go"} {
		called := false
		handler := c.nativeContainerGuard(pattern, func(w http.ResponseWriter, r *http.Request) { called = true; w.WriteHeader(200) })
		r := httptest.NewRequest("POST", "/", nil)
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		handler(w, r)
		if !called || w.Code != 200 {
			t.Errorf("%s application blocked: %d %s", id, w.Code, w.Body.String())
		}
	}
	if moveLockRoute(pattern) != moveLockApp {
		t.Error("adding a database must wait for an application's move")
	}
	if got := routePermission(pattern); got != "infrastructure.manage" {
		t.Errorf("permission: %s", got)
	}
	// A bad variable name is refused before any server is asked.
	for _, body := range []string{`{"env_key":"DATABASE_URL"}`, `{"env_key":"queue"}`, `not json`} {
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.SetPathValue("id", "go")
		w := httptest.NewRecorder()
		c.addAppDatabase(w, r)
		var reply struct{ Error string }
		_ = json.Unmarshal(w.Body.Bytes(), &reply)
		if w.Code != 400 || reply.Error == "" {
			t.Errorf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
}
