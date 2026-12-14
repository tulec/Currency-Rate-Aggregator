package cache

import (
	"sync"
	"time"

	"currency-rate-aggregator/internal/domain"
)

// Cache is a concurrency-safe, typed TTL cache. Values are copied by assignment;
// callers that store reference-bearing values should provide their own copy
// policy around the cache.
type Cache[T any] struct {
	mu        sync.RWMutex
	ttl       time.Duration
	now       func() time.Time
	entries   map[string]cacheEntry[T]
	copyValue func(T) T
}

type cacheEntry[T any] struct {
	value     T
	expiresAt time.Time
}

// RateResultCache is the typed cache used by the aggregator.
type RateResultCache = Cache[domain.RateResult]

// TTLCache is retained as the legacy name for RateResultCache.
type TTLCache = RateResultCache

// NewTTLCache preserves the original constructor API for cached rate results.
func NewTTLCache(ttl time.Duration) *TTLCache {
	return NewCache[domain.RateResult](ttl, cloneRateResult)
}

// NewCache constructs a typed TTL cache. copyValue may be nil for immutable
// value types; it is applied on both writes and reads to isolate mutable data.
func NewCache[T any](ttl time.Duration, copyValue func(T) T) *Cache[T] {
	cache := &Cache[T]{
		ttl:     ttl,
		now:     func() time.Time { return time.Now().UTC() },
		entries: make(map[string]cacheEntry[T]),
	}
	if copyValue != nil {
		cache.copyValue = copyValue
	}
	return cache
}

func (c *Cache[T]) Get(key string) (T, bool) {
	var zero T
	if c == nil || c.ttl <= 0 {
		return zero, false
	}

	now := c.now()
	c.mu.RLock()
	item, ok := c.entries[key]
	c.mu.RUnlock()

	if !ok || !now.Before(item.expiresAt) {
		if ok {
			c.mu.Lock()
			if current, exists := c.entries[key]; exists && !now.Before(current.expiresAt) {
				delete(c.entries, key)
			}
			c.mu.Unlock()
		}
		return zero, false
	}
	return c.copy(item.value), true
}

func (c *Cache[T]) Set(key string, value T) {
	if c == nil || c.ttl <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[key] = cacheEntry[T]{
		value:     c.copy(value),
		expiresAt: c.now().Add(c.ttl),
	}
}

// copyValue is intentionally separate from the exposed clock so tests in
// this package can continue to control cache.now.
func (c *Cache[T]) copy(value T) T {
	if c.copyValue == nil {
		return value
	}
	return c.copyValue(value)
}

func cloneRateResult(value domain.RateResult) domain.RateResult {
	value.Sources = append([]domain.CurrencyRate(nil), value.Sources...)
	return value
}
