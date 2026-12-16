package syncserver

import (
	"container/list"
	"context"
	"database/sql"
	"errors"
	"slices"
	"sync"
	"time"

	"pebble/server/sync/protocol"
)

const (
	checksumCacheSize = 100_000
	checksumCacheTTL  = time.Hour
)

type checksumBucket struct {
	version int64
	name    string
}

type checksumKey struct {
	checksumBucket
	checkpoint int64
}

type cachedChecksum struct {
	key     checksumKey
	sum     uint32
	count   int64
	expires time.Time
}

type checksumCache struct {
	mu          sync.Mutex
	lru         list.List
	entries     map[checksumKey]*list.Element
	checkpoints map[checksumBucket][]int64
}

func (c *checksumCache) load(ctx context.Context, tx *sql.Tx, version, checkpoint int64, buckets []syncproto.Bucket) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[checksumKey]*list.Element)
		c.checkpoints = make(map[checksumBucket][]int64)
	}
	now := time.Now()
	for i := range buckets {
		bucket := &buckets[i]
		key := checksumKey{checksumBucket{version, bucket.Name}, checkpoint}
		value, err := c.fetch(ctx, tx, key, now)
		if err != nil {
			return err
		}
		bucket.Checksum, bucket.Count = int32(value.sum), value.count
	}
	return nil
}

func (c *checksumCache) fetch(ctx context.Context, tx *sql.Tx, key checksumKey, now time.Time) (cachedChecksum, error) {
	if entry := c.entries[key]; entry != nil {
		value := entry.Value.(cachedChecksum)
		if now.Before(value.expires) {
			c.lru.MoveToFront(entry)
			return value, nil
		}
		c.remove(entry)
	}

	checkpoints := c.checkpoints[key.checksumBucket]
	index, _ := slices.BinarySearch(checkpoints, key.checkpoint)
	var previous cachedChecksum
	for _, checkpoint := range slices.Backward(checkpoints[:index]) {
		entry := c.entries[checksumKey{key.checksumBucket, checkpoint}]
		candidate := entry.Value.(cachedChecksum)
		if now.Before(candidate.expires) {
			previous = candidate
			break
		}
	}

	value := cachedChecksum{key: key, expires: now.Add(checksumCacheTTL)}
	switch {
	case previous.key.name == "":
		// The bucket metadata is the full checksum at this transaction's head.
		err := tx.QueryRowContext(ctx, "SELECT checksum,count FROM _pebble_sync_buckets WHERE name=?", key.name).Scan(&value.sum, &value.count)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return cachedChecksum{}, err
		}
	default:
		var sum int64
		var hasClear bool
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(checksum),0),COUNT(*),
			COALESCE(MAX(CASE WHEN kind='CLEAR' THEN 1 ELSE 0 END),0)
			FROM _pebble_sync_operations WHERE bucket=? AND op_id>? AND op_id<=?`, key.name, previous.key.checkpoint, key.checkpoint).
			Scan(&sum, &value.count, &hasClear)
		if err != nil {
			return cachedChecksum{}, err
		}
		value.sum = uint32(sum)
		if !hasClear {
			value.sum += previous.sum
			value.count += previous.count
		}
	}

	c.entries[key] = c.lru.PushFront(value)
	c.checkpoints[key.checksumBucket] = slices.Insert(checkpoints, index, key.checkpoint)
	if c.lru.Len() > checksumCacheSize {
		c.remove(c.lru.Back())
	}
	return value, nil
}

func (c *checksumCache) remove(entry *list.Element) {
	key := entry.Value.(cachedChecksum).key
	delete(c.entries, key)
	c.lru.Remove(entry)
	checkpoints := c.checkpoints[key.checksumBucket]
	index, _ := slices.BinarySearch(checkpoints, key.checkpoint)
	checkpoints = slices.Delete(checkpoints, index, index+1)
	if len(checkpoints) == 0 {
		delete(c.checkpoints, key.checksumBucket)
	} else {
		c.checkpoints[key.checksumBucket] = checkpoints
	}
}
