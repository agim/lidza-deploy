package control

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/agim/lidza-deploy/internal/agent"
)

func movePlanAction(plan MovePlan, engine, id string) string {
	if engine == moveEngineFiles {
		for _, f := range plan.Files {
			if f.ID == id {
				return f.Action
			}
		}
		return ""
	}
	for _, d := range plan.Databases {
		if d.ID == id && (d.Engine == moveEngineClickHouse) == (engine == moveEngineClickHouse) {
			return d.Action
		}
	}
	return ""
}

// A move planned with data left behind provisions the destination as
// usual and copies nothing of that data, at the bulk copy or at the final
// sync, whatever kind it is: a PostgreSQL database, the ClickHouse
// database and a file set here.
func TestMoveLeavesAnyOfItsDataBehindWhenPlannedSo(t *testing.T) {
	fx := newMoveFixture(t)
	source, destination := fx.clickhouseSource()
	fx.withFiles(false)
	leave := []string{"postgresql/shop", "clickhouse/telemetry", "files/storage"}
	req := httptest.NewRequest("GET", "/api/control/apps/shop/move-plan?target_server=beta&leave="+strings.Join(leave, ","), nil)
	plan, status, err := fx.c.computeMovePlan(req, "shop", moveStartInput{TargetServer: "beta", Leave: leave})
	if err != nil || status != 200 {
		t.Fatal(status, err)
	}
	for _, key := range leave {
		engine, id, _ := strings.Cut(key, "/")
		if got := movePlanAction(plan, engine, id); got != "leave" {
			t.Fatalf("%s is planned as %q: %+v %+v", key, got, plan.Databases, plan.Files)
		}
	}
	if !slices.Equal(plan.Leave, []string{"clickhouse/telemetry", "files/storage", "postgresql/shop"}) {
		t.Fatalf("plan leaves %v", plan.Leave)
	}
	if n := len(slices.DeleteFunc(slices.Clone(plan.Notes), func(note string) bool {
		return !strings.Contains(note, "is not copied: what it holds stays on the source")
	})); n != 3 {
		t.Fatalf("%d notes about data left behind: %v", n, plan.Notes)
	}
	if plan.Estimate != nil {
		for _, e := range plan.Estimate.Engines {
			if e.Kind != moveEngineRedis && !(e.Kind == moveEngineFiles && e.Object == "stack-media") {
				t.Fatalf("data that is not copied has an estimate: %+v", e)
			}
		}
	}
	// The destination still owns the connection variables of what it provisions.
	for _, key := range append([]string{"DATABASE_URL"}, agent.ClickHouseEnvironmentKeys...) {
		if !slices.Contains(plan.DestinationKeys, key) || slices.Contains(plan.CopiedKeys, key) {
			t.Fatalf("%s must come from the destination: copied %v, destination %v", key, plan.CopiedKeys, plan.DestinationKeys)
		}
	}
	// Naming something the move would not copy is refused.
	if _, status, err := fx.c.computeMovePlan(req, "shop", moveStartInput{TargetServer: "beta", Leave: []string{"postgresql/other"}}); err == nil || status != 400 {
		t.Fatalf("an unknown database: %d %v", status, err)
	}

	code, view := startMove(t, fx.c, "shop", map[string]any{"target_server": "beta", "leave": leave})
	if code != 202 {
		t.Fatalf("start: %d %+v", code, view)
	}
	job := waitMove(t, fx.c, view.ID, moveStateCutover)
	if !fx.b.called("POST /v1/move/apps/shop/clickhouse/prepare") {
		t.Fatal("the destination's ClickHouse database was not provisioned")
	}
	for _, key := range leave {
		engine, id, _ := strings.Cut(key, "/")
		if !job.left(engine, id) {
			t.Fatalf("the job does not leave %s: %+v", key, job.Left)
		}
	}
	log := moveStepLog(job, moveStepData) + "\n" + moveStepLog(job, moveStepFiles)
	for _, label := range []string{"PostgreSQL shop", "ClickHouse telemetry", "files in volume lidza-storage-shop"} {
		if !strings.Contains(log, label+" is left on the source by choice") {
			t.Fatalf("the log does not say %s was left:\n%s", label, log)
		}
	}
	copied := func() (dumps, exports, restores, files int) {
		fx.b.with(func() {
			for _, list := range fx.b.restores {
				dumps += len(list)
			}
			files = len(fx.b.fileRestores["storage"])
		})
		source.mu.Lock()
		exports = len(source.frozenExports)
		source.mu.Unlock()
		destination.mu.Lock()
		restores = len(destination.restores)
		destination.mu.Unlock()
		return
	}
	if d, e, r, f := copied(); d+e+r+f != 0 {
		t.Fatalf("data left behind was copied: %d dumps, %d ClickHouse exports, %d ClickHouse restores, %d file sets", d, e, r, f)
	}
	if slices.Contains(moveActions(job), "leave-data") {
		t.Fatalf("actions %v", moveActions(job))
	}
	// The final sync leaves the same data alone.
	if code := moveAction(t, fx.c, view.ID, "final-sync", nil); code != 202 {
		t.Fatal(code)
	}
	job = waitMove(t, fx.c, view.ID, moveStateCutover)
	if !job.FinalSynced {
		t.Fatalf("final sync: %s", job.Error)
	}
	if d, e, r, f := copied(); d+e+r+f != 0 {
		t.Fatalf("the final sync copied data left behind: %d dumps, %d ClickHouse exports, %d ClickHouse restores, %d file sets", d, e, r, f)
	}
}

// A move stopped at a failed copy continues once the operator leaves that
// data behind; data that reached the destination already is not offered.
func TestMoveStoppedAtAFailedCopyContinuesOnceThatDataIsLeftBehind(t *testing.T) {
	fx := newMoveFixture(t)
	source, destination := fx.clickhouseSource()
	fx.withFiles(false)
	source.corrupt = true
	_, view := startMove(t, fx.c, "shop", map[string]any{"target_server": "beta"})
	job := waitMove(t, fx.c, view.ID, moveStateFailed)
	options := moveLeaveOptions(job)
	labels := []string{}
	for _, o := range options {
		labels = append(labels, o.Label)
	}
	// PostgreSQL was copied before ClickHouse failed; the files were not reached.
	if !slices.Equal(labels, []string{"ClickHouse telemetry", "files in volume lidza-storage-shop"}) || !slices.Contains(moveActions(job), "leave-data") {
		t.Fatalf("options %v, actions %v", labels, moveActions(job))
	}
	if code := moveAction(t, fx.c, view.ID, "leave-data", map[string]any{"engine": "postgresql", "object": "shop"}); code != 409 {
		t.Fatalf("a database that is on the destination already: %d", code)
	}
	if code := moveAction(t, fx.c, view.ID, "leave-data", map[string]any{"engine": "clickhouse", "object": "telemetry"}); code != 202 {
		t.Fatal(code)
	}
	job = waitMove(t, fx.c, view.ID, moveStateCutover)
	if !job.left(moveEngineClickHouse, "telemetry") || job.left(moveEngineFiles, "storage") || job.ClickHouse.Copied != "" {
		t.Fatalf("job leaves %+v, ClickHouse %+v", job.Left, job.ClickHouse)
	}
	if log := moveStepLog(job, moveStepData); !strings.Contains(log, "ClickHouse telemetry stays on the source by the operator's choice") {
		t.Fatalf("data log:\n%s", log)
	}
	if got := movePlanAction(job.Plan, moveEngineClickHouse, "telemetry"); got != "leave" {
		t.Fatalf("the job's plan lists ClickHouse as %q", got)
	}
	destination.mu.Lock()
	restores := len(destination.restores)
	destination.mu.Unlock()
	if restores != 0 {
		t.Fatalf("%d ClickHouse restores", restores)
	}
	// Everything else moved as planned.
	fx.b.with(func() {
		if len(fx.b.restores) == 0 || len(fx.b.fileRestores["storage"]) != 1 {
			t.Fatalf("PostgreSQL restores %d, file restores %d", len(fx.b.restores), len(fx.b.fileRestores["storage"]))
		}
	})
	if code := moveAction(t, fx.c, view.ID, "leave-data", map[string]any{"engine": "clickhouse", "object": "telemetry"}); code != 409 {
		t.Fatalf("the choice is offered twice: %d", code)
	}
}

// A job recorded when only ClickHouse could be left behind keeps its choice.
func TestMoveKeepsTheChoiceOfAJobRecordedBeforeItWasGeneric(t *testing.T) {
	job := MoveJob{ClickHouse: &MoveClickHouse{SourceDatabase: "telemetry", Leave: true}}
	if !job.left(moveEngineClickHouse, "telemetry") || job.left(moveEnginePostgres, "telemetry") {
		t.Fatal("the earlier ClickHouse choice is not honoured")
	}
}
