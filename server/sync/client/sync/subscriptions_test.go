package sync

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"pebble/server/sync/protocol"
)

func TestSubscriptionsPersistAndExtendOnlyActiveHandles(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sync.db")
	db, err := Open(path, "user")
	if err != nil {
		t.Fatal(err)
	}
	priority, higher := 3, 1
	sub := syncproto.Subscription{Stream: "by_project", Priority: &priority,
		Parameters: map[string]json.RawMessage{"p": json.RawMessage(`"mine"`)}}
	id, err := db.Subscribe(ctx, sub, nil)
	if err != nil {
		t.Fatal(err)
	}
	sub.Priority = &higher
	if existing, err := db.Subscribe(ctx, sub, nil); err != nil || existing != id {
		t.Fatalf("same local subscription: %d %v", existing, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path, "user")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	subs, ids, expires, err := db.SubscriptionRequest(ctx, nil)
	if err != nil || len(subs) != 1 || ids[0] != id || *subs[0].Priority != higher ||
		time.Until(expires) < 23*time.Hour {
		t.Fatalf("persisted subscription: %+v %v %v %v", subs, ids, expires, err)
	}

	if _, err := db.sql.Exec("UPDATE pebble_sync_stream_subscriptions SET expires_at=0 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	subs, _, expires, err = db.SubscriptionRequest(ctx, []int64{id})
	if err != nil || len(subs) != 1 || !expires.IsZero() {
		t.Fatalf("active subscription: %+v %v %v", subs, expires, err)
	}
	if _, err := db.sql.Exec("UPDATE pebble_sync_stream_subscriptions SET expires_at=0 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if subs, _, _, err := db.SubscriptionRequest(ctx, nil); err != nil || len(subs) != 0 {
		t.Fatalf("expired subscription: %+v %v", subs, err)
	}
	reopened, err := db.Subscribe(ctx, sub, nil)
	if err != nil || reopened <= id {
		t.Fatalf("fresh subscription ID: %d %v", reopened, err)
	}
	if err := db.Unsubscribe(ctx, reopened); err != nil {
		t.Fatal(err)
	}
	if subs, _, _, err := db.SubscriptionRequest(ctx, []int64{reopened}); err != nil || len(subs) != 0 {
		t.Fatalf("explicit unsubscribe: %+v %v", subs, err)
	}
}

func TestStreamStatusPersistsDefaultAndExplicitSubscriptions(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sync.db")
	db, err := Open(path, "user")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { db.Close() }()
	explicit, err := db.Subscribe(ctx, syncproto.Subscription{Stream: "project"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	first, second := 0, 1
	cp := syncproto.Checkpoint{
		Streams: []syncproto.StreamDescription{{Name: "feed", Default: true}, {Name: "project"}},
		Buckets: []syncproto.Bucket{
			{Name: "feed[]", Priority: 0, Subscriptions: []syncproto.StreamReference{{Default: &first}}},
			{Name: "project[]", Priority: 3, Subscriptions: []syncproto.StreamReference{{Sub: &first}}},
		},
	}
	ids := []int64{explicit}
	if err := db.resolveSubscriptions(ctx, cp, ids); err != nil {
		t.Fatal(err)
	}
	checkpoint, err := db.publishCheckpoint(ctx, cp, nil, ids, nil)
	if !checkpoint || err != nil {
		t.Fatalf("checkpoint: %v %v", checkpoint, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path, "user")
	if err != nil {
		t.Fatal(err)
	}
	status, err := db.Status(ctx)
	if err != nil || len(status.Streams) != 2 {
		t.Fatalf("stream status: %+v %v", status.Streams, err)
	}
	project, feed := status.Streams[0], status.Streams[1]
	if project.Name != "project" || !project.Active || project.IsDefault || !project.HasExplicitSubscription ||
		project.LastSyncedAt == nil || project.Priority == nil || *project.Priority != 3 ||
		feed.Name != "feed" || !feed.Active || !feed.IsDefault || feed.HasExplicitSubscription ||
		feed.LastSyncedAt == nil || feed.Priority == nil || *feed.Priority != 0 {
		t.Fatalf("project=%+v, feed=%+v", project, feed)
	}
	if subs, _, _, err := db.SubscriptionRequest(ctx, nil); err != nil || len(subs) != 1 || subs[0].Stream != "project" {
		t.Fatalf("explicit requests: %+v %v", subs, err)
	}
	cp.Streams = []syncproto.StreamDescription{{Name: "none"}, {Name: "project", Default: true}}
	cp.Buckets = []syncproto.Bucket{{Name: "project[]", Priority: 3, Subscriptions: []syncproto.StreamReference{{Default: &second}}}}
	if err := db.resolveSubscriptions(ctx, cp, ids); err != nil {
		t.Fatal(err)
	}
	status, err = db.Status(ctx)
	if err != nil || len(status.Streams) != 1 || !status.Streams[0].IsDefault || !status.Streams[0].HasExplicitSubscription {
		t.Fatalf("reconciled stream status: %+v %v", status.Streams, err)
	}
}
