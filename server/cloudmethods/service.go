package cloudmethods

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
)

var rollbackPreview = errors.New("rollback cloud preview")

func reserveWorker(ctx context.Context) (func(), error) {
	select {
	case workerSlots <- struct{}{}:
		return func() { <-workerSlots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func checkScript(ctx context.Context, name, source string) error {
	ctx, cancel := context.WithTimeout(ctx, workerTimeout)
	defer cancel()
	release, err := reserveWorker(ctx)
	if err != nil {
		return err
	}
	defer release()

	var output Execution
	err = runWorker(ctx, workerRequest{Name: name, Source: source, Validate: true}, &output, nil)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if output.Diagnostic == "" {
		return err
	}
	return &clientError{Status: 422, Code: "INVALID_SCRIPT", Message: output.Diagnostic, Location: output.Location}
}

type receipt struct {
	Digest string         `db:"digest"`
	Result sql.NullString `db:"result"`
}

func receiptParams(name, key string, user *core.Record, canonical []byte) dbx.Params {
	return dbx.Params{
		"name": name, "user": user.Id, "key": key,
		"digest": fmt.Sprintf("%x", sha256.Sum256(canonical)),
	}
}

func readReceipt(ctx context.Context, app core.App, params dbx.Params, version string) (json.RawMessage, error) {
	var row receipt
	err := app.DB().NewQuery(`SELECT digest,result FROM _cloud_receipts WHERE name={:name}
		AND user_id={:user} AND request_id={:key}
		AND ({:version}='' OR EXISTS(SELECT 1 FROM _cloud_versions WHERE name={:name} AND id={:version}))`).
		WithContext(ctx).Bind(params).Bind(dbx.Params{"version": version}).One(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if row.Digest != params["digest"] {
		return nil, reject(http.StatusConflict, "REQUEST_ID_REUSED", "同一个 requestId 已用于其他输入")
	}
	if !row.Result.Valid || !json.Valid([]byte(row.Result.String)) {
		return nil, errors.New("云方法收据缺少已提交结果")
	}
	return json.RawMessage(row.Result.String), nil
}

func call(ctx context.Context, app core.App, mode, name string, user *core.Record, input json.RawMessage) (json.RawMessage, error) {
	if !validName(name) {
		return nil, missing()
	}
	release, err := getVersion(ctx, app, name, "")
	if err != nil {
		return nil, err
	}
	if release.Config.Trigger != TriggerClient {
		return nil, missing()
	}
	values, err := parseInput(input)
	if err != nil {
		return nil, err
	}
	// A committed receipt can be replayed across a later client version.
	if key, _ := values["requestId"].(string); requestKey.MatchString(key) {
		canonical, err := json.Marshal(values)
		if err != nil {
			return nil, err
		}
		result, err := readReceipt(ctx, app, receiptParams(name, key, user, canonical), release.ID)
		if err != nil || result != nil {
			return result, err
		}
	}
	output, err := execute(ctx, app, mode, name, release.Config, user, values, invocation{
		receiptName: name,
		begin: func(ctx context.Context, tx core.App) error {
			return requireVersion(ctx, tx, name, release.ID)
		},
	})
	recordRun(app, name, release.ID, user.Id, "client", output, err)
	return output.Result, err
}

type invocation struct {
	preview     bool
	receiptName string
	event       *eventContext
	begin       func(context.Context, core.App) error
	finish      func(core.App, Execution) error
}

func execute(ctx context.Context, app core.App, mode, name string, config Config, user *core.Record, input map[string]any, opts invocation) (output Execution, err error) {
	started := time.Now()
	output = Execution{Logs: []json.RawMessage{}, WriteState: "no_changes"}
	defer func() {
		output.ElapsedMS = time.Since(started).Milliseconds()
		if output.Committed {
			output.WriteState = "committed"
		} else if output.Writes != 0 || errors.Is(err, rollbackPreview) {
			output.WriteState = "rolled_back"
		}
	}()
	if user == nil || user.Collection().Name != "users" || user.GetString("status") != "active" {
		return output, reject(http.StatusForbidden, "USER_UNAVAILABLE", "请选择当前环境的有效用户")
	}
	useReceipt := config.writes() && !opts.preview && opts.receiptName != ""
	if err := config.validateInput(input, useReceipt); err != nil {
		return output, err
	}
	canonical, err := json.Marshal(input)
	if err != nil {
		return output, err
	}

	ctx, cancel := context.WithTimeout(ctx, workerTimeout)
	defer cancel()
	release, err := reserveWorker(ctx)
	if err != nil {
		return output, err
	}
	defer release()

	committed := false
	key, _ := input["requestId"].(string)
	params := receiptParams(opts.receiptName, key, user, canonical)
	err = app.RunInTransactionWithContext(ctx, func(tx core.App) error {
		tx.TxInfo().OnComplete(func(txErr error) error {
			committed = txErr == nil
			return nil
		})
		if opts.begin != nil {
			if err := opts.begin(ctx, tx); err != nil {
				return err
			}
		}
		if useReceipt {
			// Claim before reading user tables so reads and subsequent writes
			// use a single writer transaction, like sync uploads.
			claimed, err := tx.DB().NewQuery(`INSERT INTO _cloud_receipts(name,user_id,request_id,digest)
				VALUES ({:name},{:user},{:key},{:digest}) ON CONFLICT(name,user_id,request_id) DO NOTHING`).
				WithContext(ctx).Bind(params).Execute()
			if err != nil {
				return err
			}
			count, err := claimed.RowsAffected()
			if err != nil {
				return err
			}
			if count == 0 {
				output.Result, err = readReceipt(ctx, tx, params, "")
				output.WriteState = "replayed"
				return err
			}
		}

		db := &database{ctx: ctx, tx: tx, user: user, grants: config.Tables, fields: config.fields}
		err := runWorker(ctx, workerRequest{
			Name: name, Source: config.Source, UserID: user.Id, Environment: mode, Input: canonical, Event: opts.event,
		}, &output, db.execute)
		output.Writes = db.writes
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		if opts.preview {
			output.WriteState = "rolled_back"
			return rollbackPreview
		}
		if useReceipt {
			params["result"] = string(output.Result)
			_, err = tx.DB().NewQuery(`UPDATE _cloud_receipts SET result={:result}
				WHERE name={:name} AND user_id={:user} AND request_id={:key}`).WithContext(ctx).Bind(params).Execute()
		}
		if err == nil && opts.finish != nil {
			output.ElapsedMS = time.Since(started).Milliseconds()
			if output.Writes > 0 {
				output.WriteState = "committed"
			}
			return opts.finish(tx, output)
		}
		return err
	})
	output.Committed = committed && output.Writes > 0
	if committed && err != nil {
		// Transaction completion hooks can report an error after the commit.
		app.Logger().Error("Cloud method post-commit hook failed", "method", name, "error", err)
		return output, nil
	}
	if errors.Is(err, rollbackPreview) {
		return output, nil
	}
	if err != nil && ctx.Err() != nil {
		return output, ctx.Err()
	}
	return output, err
}
