package cloudmethods

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/tools/security"
	"github.com/pocketbase/dbx"

	"pebble/server/modules"
)

const runSchema = `CREATE TABLE IF NOT EXISTS _cloud_runs (
	id TEXT PRIMARY KEY, name TEXT NOT NULL, version TEXT NOT NULL, user_id TEXT NOT NULL,
	source TEXT NOT NULL, event_id TEXT, created INTEGER NOT NULL, updated INTEGER NOT NULL,
	status TEXT NOT NULL, attempts INTEGER NOT NULL DEFAULT 0, due INTEGER NOT NULL DEFAULT 0,
	lease TEXT NOT NULL DEFAULT '', detail TEXT NOT NULL DEFAULT '{}', UNIQUE(name,event_id))`

const runHistoryIndex = `CREATE INDEX IF NOT EXISTS _cloud_runs_history ON _cloud_runs(name, created DESC, id DESC)`
const runQueueIndex = `CREATE INDEX IF NOT EXISTS _cloud_runs_queue ON _cloud_runs(status, due) WHERE event_id IS NOT NULL`
const maxEventAttempts = 4

type eventContext struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	OccurredAt string `json:"occurredAt"`
}

type runDetail struct {
	ElapsedMS  int64            `json:"elapsedMs"`
	Writes     int              `json:"writes"`
	WriteState string           `json:"writeState"`
	Diagnostic string           `json:"diagnostic,omitempty"`
	Error      *clientError     `json:"error,omitempty"`
	Location   *sourceLocation  `json:"location,omitempty"`
	Database   *databaseFailure `json:"database,omitempty"`
}

type runRecord struct {
	ID      string         `db:"id" json:"id"`
	Version string         `db:"version" json:"version"`
	UserID  string         `db:"user_id" json:"userId"`
	Source  string         `db:"source" json:"source"`
	EventID sql.NullString `db:"event_id" json:"-"`
	Event   string         `db:"-" json:"eventId,omitempty"`
	Created int64          `db:"created" json:"createdAt"`
	Updated int64          `db:"updated" json:"updatedAt"`
	Due     int64          `db:"due" json:"nextAttemptAt,omitempty"`
	Status  string         `db:"status" json:"status"`
	Try     int            `db:"attempts" json:"attempts,omitempty"`
	Raw     string         `db:"detail" json:"-"`
	Detail  runDetail      `db:"-" json:"detail"`
}

func describeRun(output Execution, err error) runDetail {
	detail := runDetail{ElapsedMS: output.ElapsedMS, Writes: output.Writes,
		WriteState: output.WriteState, Diagnostic: output.Diagnostic, Location: output.Location, Database: output.Database}
	if err != nil {
		detail.Error = fault(err)
	}
	return detail
}

func recordRun(app core.App, name, version, userID, source string, output Execution, runErr error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	status := "succeeded"
	if runErr != nil {
		status = "failed"
	}
	detail, err := json.Marshal(describeRun(output, runErr))
	if err == nil {
		now := time.Now().UnixMilli()
		_, err = app.DB().NewQuery(`INSERT INTO _cloud_runs(id,name,version,user_id,source,created,updated,status,detail)
			SELECT {:id},{:name},{:version},{:user},{:source},{:now},{:now},{:status},{:detail}
			WHERE EXISTS(SELECT 1 FROM _cloud_versions WHERE name={:name} AND id={:version}
			) OR ({:source}='trial' AND EXISTS(SELECT 1 FROM _cloud_drafts WHERE name={:name} AND revision={:version}))`).
			WithContext(ctx).Bind(dbx.Params{"id": security.RandomString(24), "name": name, "version": version,
			"user": userID, "source": source, "now": now, "status": status, "detail": string(detail)}).Execute()
	}
	if err != nil {
		app.Logger().Error("Unable to record cloud method run", "method", name, "error", err)
	}
}

func runHistory(ctx context.Context, app core.App, name string) ([]runRecord, error) {
	rows := []runRecord{}
	if !validName(name) {
		return rows, missing()
	}
	err := app.DB().NewQuery(`SELECT id,version,user_id,source,event_id,created,updated,due,status,attempts,detail
		FROM _cloud_runs WHERE name={:name} ORDER BY created DESC,id DESC LIMIT 100`).
		WithContext(ctx).Bind(dbx.Params{"name": name}).All(&rows)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i].Event = rows[i].EventID.String
		if rows[i].Status != "retrying" {
			rows[i].Due = 0
		}
		if err := json.Unmarshal([]byte(rows[i].Raw), &rows[i].Detail); err != nil {
			return nil, err
		}
	}
	return rows, nil
}

// BindEvents consumes durable, per-method deliveries of the registration lifecycle event.
func BindEvents(app core.App, mode string) func(core.App, modules.Event) error {
	ctx, cancel := context.WithCancel(context.Background())
	wake := make(chan struct{}, 1)
	ready := make(chan struct{})
	var start, stop sync.Once
	var lifecycle sync.Mutex
	started := false
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		lifecycle.Lock()
		start.Do(func() {
			started = true
			go func() {
				defer close(ready)
				runEventQueue(ctx, app, mode, wake)
			}()
		})
		lifecycle.Unlock()
		return e.Next()
	})
	app.OnTerminate().BindFunc(func(e *core.TerminateEvent) error {
		lifecycle.Lock()
		stop.Do(cancel)
		wait := started
		lifecycle.Unlock()
		if wait {
			<-ready
		}
		return e.Next()
	})
	return func(tx core.App, event modules.Event) error {
		now := time.Now()
		affected, err := tx.DB().NewQuery(`INSERT INTO _cloud_runs(id,name,version,user_id,source,event_id,created,updated,status,due)
			SELECT a.name || ':' || {:event},a.name,a.version,{:user},'event',{:event},{:now},{:now},'pending',{:due}
			FROM _cloud_active a JOIN _cloud_versions v ON v.name=a.name AND v.id=a.version
			WHERE json_extract(v.config,'$.trigger') = {:trigger}
			ON CONFLICT(name,event_id) DO NOTHING`).
			Bind(dbx.Params{"event": event.ID, "user": event.User.ID, "now": now.UnixMilli(), "due": now.Unix(), "trigger": event.Name}).Execute()
		if err != nil {
			return err
		}
		n, err := affected.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		notify := func(err error) error {
			if err == nil {
				select {
				case wake <- struct{}{}:
				default:
				}
			}
			return nil
		}
		if tx.TxInfo() != nil {
			tx.TxInfo().OnComplete(notify)
		} else {
			return notify(nil)
		}
		return nil
	}
}

func runEventQueue(ctx context.Context, app core.App, mode string, wake <-chan struct{}) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	for ctx.Err() == nil {
		claimed, err := dispatchEvent(ctx, app, mode)
		if err != nil && ctx.Err() == nil {
			app.Logger().Error("Cloud event delivery failed", "error", err)
		}
		if err == nil && claimed {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-ticker.C:
		case <-prune.C:
			if _, err := app.DB().NewQuery(`DELETE FROM _cloud_runs WHERE status IN ('succeeded','failed','canceled')
				AND updated < {:cutoff}`).WithContext(ctx).Bind(dbx.Params{"cutoff": time.Now().AddDate(0, 0, -30).UnixMilli()}).Execute(); err != nil && ctx.Err() == nil {
				app.Logger().Error("Cloud run history cleanup failed", "error", err)
			}
		}
	}
}

type queuedRun struct {
	ID      string `db:"id"`
	Name    string `db:"name"`
	Version string `db:"version"`
	UserID  string `db:"user_id"`
	EventID string `db:"event_id"`
	Created int64  `db:"created"`
	Try     int    `db:"attempts"`
}

var errLeaseLost = errors.New("cloud event delivery lease expired")
var errEventStopped = errors.New("cloud event delivery stopped")

func dispatchEvent(ctx context.Context, app core.App, mode string) (bool, error) {
	var run queuedRun
	now := time.Now()
	lease := security.RandomString(24)
	var id string
	err := app.DB().NewQuery(`SELECT id FROM _cloud_runs WHERE event_id IS NOT NULL
		AND status IN ('pending','retrying','running') AND due<={:now} ORDER BY due,created,id LIMIT 1`).
		WithContext(ctx).Bind(dbx.Params{"now": now.Unix()}).Row(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	params := dbx.Params{"id": id, "now": now.Unix(), "updated": now.UnixMilli(), "lease": lease, "until": now.Unix() + 45}
	err = app.DB().NewQuery(`UPDATE _cloud_runs SET status='running',lease={:lease},due={:until},
		attempts=attempts+1,updated={:updated} WHERE id={:id} AND status IN ('pending','retrying','running')
			AND due <= {:now} RETURNING id,name,version,user_id,event_id,created,attempts`).
		WithContext(ctx).Bind(params).One(&run)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	finishDelivery := func(status string, due int64, detail runDetail) error {
		err := finishRun(ctx, app, run.ID, lease, status, due, detail)
		// Deletion or a new claim can remove this worker's lease.
		if errors.Is(err, errLeaseLost) {
			return nil
		}
		return err
	}
	if run.Try > maxEventAttempts {
		return true, finishDelivery("failed", 0,
			describeRun(Execution{}, reject(503, "DELIVERY_INTERRUPTED", "事件执行多次中断")))
	}

	checkLease := func(ctx context.Context, tx core.App) error {
		result, err := tx.DB().NewQuery(`UPDATE _cloud_runs SET updated={:now}
			WHERE id={:id} AND lease={:lease} AND status='running'`).
			WithContext(ctx).Bind(dbx.Params{"id": run.ID, "lease": lease, "now": time.Now().UnixMilli()}).Execute()
		if err := requireRunLease(result, err); err != nil {
			return err
		}
		var enabled int
		err = tx.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM _cloud_active a JOIN _cloud_versions v
			ON v.name=a.name AND v.id=a.version WHERE a.name={:name}
			AND json_extract(v.config,'$.trigger')={:trigger})`).WithContext(ctx).
			Bind(dbx.Params{"name": run.Name, "trigger": TriggerRegistered}).Row(&enabled)
		if err == nil && enabled == 0 {
			return errEventStopped
		}
		return err
	}
	finish := func(tx core.App, output Execution) error {
		return finishRun(ctx, tx, run.ID, lease, "succeeded", 0, describeRun(output, nil))
	}

	release, err := getVersion(ctx, app, run.Name, run.Version)
	var output Execution
	if err == nil {
		var user *core.Record
		user, err = app.FindRecordById("users", run.UserID)
		if errors.Is(err, sql.ErrNoRows) {
			err = reject(403, "USER_UNAVAILABLE", "触发事件的用户已不可用")
		}
		if err == nil {
			output, err = execute(ctx, app, mode, run.Name, release.Config, user, map[string]any{}, invocation{
				event: &eventContext{ID: run.EventID, Type: release.Config.Trigger, OccurredAt: time.UnixMilli(run.Created).UTC().Format(time.RFC3339)},
				begin: checkLease, finish: finish,
			})
		}
	}
	if err == nil || errors.Is(err, errLeaseLost) {
		return true, nil
	}
	if errors.Is(err, errEventStopped) {
		return true, finishDelivery("canceled", 0, runDetail{})
	}
	if ctx.Err() != nil {
		// The lease expires after process shutdown.
		return true, ctx.Err()
	}
	status := "failed"
	var due int64
	if fault(err).Status >= 500 && run.Try < maxEventAttempts {
		status = "retrying"
		due = time.Now().Add(15 * time.Second * time.Duration(1<<(run.Try-1))).Unix()
	}
	return true, finishDelivery(status, due, describeRun(output, err))
}

func finishRun(ctx context.Context, app core.App, id, lease, status string, due int64, detail runDetail) error {
	raw, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	result, err := app.DB().NewQuery(`UPDATE _cloud_runs SET status={:status}, lease='', due={:due}, detail={:detail},
		updated={:now} WHERE id={:id} AND status='running' AND lease={:lease}`).WithContext(ctx).
		Bind(dbx.Params{"id": id, "lease": lease, "status": status, "due": due, "detail": string(raw), "now": time.Now().UnixMilli()}).Execute()
	return requireRunLease(result, err)
}

func requireRunLease(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return errLeaseLost
	}
	return err
}
