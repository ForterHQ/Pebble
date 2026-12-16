package auth

import (
	"sync"
	"time"
)

type bucket struct {
	count int
	until time.Time
}

var limits = struct {
	sync.Mutex
	items map[string]bucket
}{items: map[string]bucket{}}

func (s *Service) limit(actor, operation string, max int, window time.Duration) bool {
	limits.Lock()
	defer limits.Unlock()
	now := time.Now()
	key := s.App.DataDir() + ":" + operation + ":" + actor
	if len(limits.items) > 10000 {
		for k, b := range limits.items {
			if b.until.Before(now) {
				delete(limits.items, k)
			}
		}
		if len(limits.items) > 10000 {
			return false
		}
	}
	b := limits.items[key]
	if b.until.Before(now) {
		b = bucket{until: now.Add(window)}
	}
	b.count++
	limits.items[key] = b
	return b.count <= max
}
