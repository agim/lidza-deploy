package control

import (
	"context"
	"errors"
	"slices"
	"strings"
)

// Leaving data behind. A move normally copies everything an application
// holds. The operator can leave any of it on the source instead: a
// PostgreSQL database, the ClickHouse database, a file set or a plugin's
// service. The destination still provisions it (and sets the application's
// connection variables), so the application starts there with an empty
// one; nothing of it is copied, at the bulk copy or at the final sync, and
// what it holds stays on the source as retained data once the move
// finishes.
//
// The choice is made in the plan (Leave, "<engine>/<object>" as the plan
// lists the data), or on a move that stopped at a failed step, for data of
// which nothing reached the destination yet (the leave-data action). It
// cannot be undone within the move. The move framework honours it in one
// place for every engine (runMoveEngines, the estimates).

// moveLeftNote is a left entry's note in the plan.
const moveLeftNote = "left on the source; starts empty on the destination"

// moveLeftReason is recorded with the data a job leaves.
const moveLeftReason = "left on the source"

func moveLeaveKey(engine, object string) string { return engine + "/" + object }

// moveLeaveList parses the plan route's comma-separated leave parameter.
func moveLeaveList(raw string) []string {
	var out []string
	for _, key := range strings.Split(raw, ",") {
		if key = strings.TrimSpace(key); key != "" {
			out = append(out, key)
		}
	}
	return out
}

func moveLeaveNormalize(keys []string) []string {
	out := []string{}
	for _, key := range keys {
		if key = strings.TrimSpace(key); key != "" && !slices.Contains(out, key) {
			out = append(out, key)
		}
	}
	slices.Sort(out)
	if len(out) == 0 {
		return nil
	}
	return out
}

// leaves reports whether the plan was asked to leave the data behind.
func (plan *MovePlan) leaves(engine, object string) bool {
	return slices.Contains(plan.Leave, moveLeaveKey(engine, object))
}

// left records that the plan honours a request and says what follows.
func (plan *MovePlan) left(engine, object, label string) {
	plan.leaveHonoured = append(plan.leaveHonoured, moveLeaveKey(engine, object))
	plan.Notes = append(plan.Notes, label+" is not copied: what it holds stays on the source, as retained data once the move finishes, and the application starts with an empty one on the destination. Bringing the data over later is a separate, manual step.")
}

// leaveUnknown lists requests that name nothing this move would copy.
func (plan *MovePlan) leaveUnknown() []string {
	var out []string
	for _, key := range plan.Leave {
		if !slices.Contains(plan.leaveHonoured, key) {
			out = append(out, key)
		}
	}
	return out
}

// left reports whether the job leaves the data on the source.
func (job MoveJob) left(engine, object string) bool {
	if _, ok := job.Left[moveLeaveKey(engine, object)]; ok {
		return true
	}
	// Jobs recorded before the choice was generic.
	return engine == moveEngineClickHouse && job.ClickHouse != nil && job.ClickHouse.Leave && job.ClickHouse.SourceDatabase == object
}

// leave records the choice on the job: the data is not copied, and a
// PostgreSQL database neither replicates nor copies tables separately.
func (job *MoveJob) leave(key string) {
	if job.Left == nil {
		job.Left = map[string]string{}
	}
	job.Left[key] = moveLeftReason
	engine, object, _ := strings.Cut(key, "/")
	switch engine {
	case moveEnginePostgres:
		for i := range job.Databases {
			if d := &job.Databases[i]; d.SourceID == object {
				d.Excluded, d.Replication, d.ReplicationReason, d.ReplicationRestart, d.ReplicationVia, d.ReplicationExcluded = nil, "", "", false, "", nil
				d.Skipped = moveLeftReason
			}
		}
	case moveEngineClickHouse:
		if job.ClickHouse != nil && job.ClickHouse.SourceDatabase == object {
			ch := *job.ClickHouse
			ch.Skipped = moveLeftReason
			job.ClickHouse = &ch
		}
	case moveEngineFiles:
		for i := range job.Files {
			if job.Files[i].ID == object {
				job.Files[i].Skipped = moveLeftReason
			}
		}
	}
	for _, phase := range []string{movePhaseBulk, movePhaseFinal} {
		delete(job.Checkpoints, moveCheckpointKey(phase, engine, object))
	}
	for i := range job.Plan.Databases {
		p := &job.Plan.Databases[i]
		kind := moveEnginePostgres
		switch {
		case p.Engine == moveEngineClickHouse:
			kind = moveEngineClickHouse
		case p.Mode == "plugin":
			kind = moveEnginePlugin
		}
		if kind == engine && p.ID == object && p.Action == "copy" {
			p.Action, p.Note, p.ExcludedTables, p.Replication = "leave", moveLeftNote, nil, ""
		}
	}
	if engine == moveEngineFiles {
		for i := range job.Plan.Files {
			if p := &job.Plan.Files[i]; p.ID == object && p.Action == "copy" {
				p.Action, p.Note = "leave", moveLeftNote
			}
		}
	}
	if !slices.Contains(job.Plan.Leave, key) {
		job.Plan.Leave = append(job.Plan.Leave, key)
		slices.Sort(job.Plan.Leave)
	}
}

// MoveLeaveOption is data a stopped move can still leave on the source.
type MoveLeaveOption struct {
	Engine string `json:"engine"`
	Object string `json:"object"`
	Label  string `json:"label"`
}

// moveLeaveOptions lists what a move stopped at a failed step can leave
// behind: data of which nothing reached the destination. A running copy is
// not interrupted, a database that replicates already writes into the
// destination's, and a plugin restores into place by its own rules, so
// those are chosen in the plan only.
func moveLeaveOptions(job MoveJob) []MoveLeaveOption {
	if job.State != moveStateFailed || job.Switched {
		return nil
	}
	copied := func(engine, object string) bool {
		point, ok := job.Checkpoints[moveCheckpointKey(movePhaseBulk, engine, object)]
		return ok && point.Done != nil
	}
	var out []MoveLeaveOption
	for _, d := range job.Databases {
		if d.Copyable && d.Replication != moveReplicationContinuous && d.Copied == "" && !job.left(moveEnginePostgres, d.SourceID) && !copied(moveEnginePostgres, d.SourceID) {
			out = append(out, MoveLeaveOption{Engine: moveEnginePostgres, Object: d.SourceID, Label: "PostgreSQL " + d.SourceID})
		}
	}
	if ch := job.ClickHouse; ch != nil && ch.Copied == "" && !job.left(moveEngineClickHouse, ch.SourceDatabase) && !copied(moveEngineClickHouse, ch.SourceDatabase) {
		out = append(out, MoveLeaveOption{Engine: moveEngineClickHouse, Object: ch.SourceDatabase, Label: "ClickHouse " + ch.SourceDatabase})
	}
	for _, f := range job.Files {
		planned := slices.ContainsFunc(job.Plan.Files, func(p MovePlanFileSet) bool { return p.ID == f.ID && p.Action == "copy" })
		if planned && f.Transfer && f.Copied == "" && !job.left(moveEngineFiles, f.ID) && !copied(moveEngineFiles, f.ID) {
			out = append(out, MoveLeaveOption{Engine: moveEngineFiles, Object: f.ID, Label: "files in " + f.Source})
		}
	}
	return out
}

// moveLeaveData records the operator's choice to leave one of a stopped
// move's data behind, removes what its copy staged and continues the move.
func (c *Control) moveLeaveData(ctx context.Context, id, engine, object string) (MoveJob, error) {
	label := ""
	job, err := c.updateMove(id, func(job *MoveJob) error {
		options := moveLeaveOptions(*job)
		i := slices.IndexFunc(options, func(o MoveLeaveOption) bool { return o.Engine == engine && o.Object == object })
		if i < 0 {
			if job.State != moveStateFailed || job.Switched {
				return errors.New("choose when planning the move, or once it has stopped at a failed step")
			}
			return errors.New("this data cannot be left behind any more: it is on the destination already, it replicates, or the move does not copy it; abort the move and plan it again to leave it behind")
		}
		label = options[i].Label
		job.leave(moveLeaveKey(engine, object))
		step := moveStepData
		for _, s := range job.Steps {
			if s.Status == "failed" {
				step = s.Key
				break
			}
		}
		job.logf(step, "%s stays on the source by the operator's choice: nothing of it is copied and it starts empty on the destination.", label)
		job.Error, job.Failure = "", nil
		for i := range job.Steps {
			if job.Steps[i].Status == "failed" && job.Steps[i].Key != moveStepFinalSync {
				job.Steps[i].Status = "pending"
			}
		}
		job.State = moveStateRunning
		return nil
	})
	if err != nil {
		return job, err
	}
	if engine == moveEngineClickHouse {
		c.moveCleanupClickHouse(ctx, job, true)
	}
	c.startMoveRunner(ctx, id)
	return job, nil
}
