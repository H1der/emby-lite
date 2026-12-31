package cache

import (
	"container/list"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"emby-lite/internal/config"

	"github.com/redis/go-redis/v9"
)

// Store defines the unified cache/rate-limit interface.
// When Redis is not configured, an in-process MemoryStore is used transparently.
type Store interface {
	Get(ctx context.Context, key string) ([]byte, bool)
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
	DeletePrefix(ctx context.Context, prefix string) error
	IncrWithTTL(ctx context.Context, key string, ttl time.Duration) (int64, error)
	BackendName() string
	Ping(ctx context.Context) error
	Close() error
}

// New initializes RedisStore if cfg.Redis.URL is set and reachable, else falls back to MemoryStore.
func New(ctx context.Context, cfg *config.Config) Store {
	if strings.TrimSpace(cfg.Redis.URL) != "" {
		rs, err := NewRedisStore(ctx, cfg.Redis)
		if err == nil {
			slog.Info("cache backend initialized", "backend", "redis")
			return rs
		}
		slog.Warn("redis unavailable, falling back to in-memory cache", "err", err)
	}
	slog.Info("cache backend initialized", "backend", "memory")
	maxBytes := int64(cfg.Storage.MemoryCacheMaxMB) << 20
	if maxBytes <= 0 {
		maxBytes = 64 << 20
	}
	return NewMemoryStoreWithLimit(4096, maxBytes)
}

type memEntry struct {
	key       string
	value     []byte
	counter   int64
	isCounter bool
	expiresAt time.Time
	elem      *list.Element
	size      int64
}

type memLRUItem struct {
	key string
}

type MemoryStore struct {
	mu       sync.Mutex
	entries  map[string]*memEntry
	lru      *list.List
	maxSize  int
	maxBytes int64
	curBytes int64
	stopCh   chan struct{}
}

func NewMemoryStore(maxSize int) *MemoryStore {
	return NewMemoryStoreWithLimit(maxSize, 64<<20)
}

func NewMemoryStoreWithLimit(maxSize int, maxBytes int64) *MemoryStore {
	if maxSize <= 0 {
		maxSize = 4096
	}
	if maxBytes <= 0 {
		maxBytes = 64 << 20
	}
	m := &MemoryStore{
		entries:  make(map[string]*memEntry, 256),
		lru:      list.New(),
		maxSize:  maxSize,
		maxBytes: maxBytes,
		stopCh:   make(chan struct{}),
	}
	go m.evictLoop()
	return m
}

func (m *MemoryStore) removeLocked(key string) {
	if e, ok := m.entries[key]; ok {
		if e.elem != nil {
			m.lru.Remove(e.elem)
		}
		m.curBytes -= e.size
		if m.curBytes < 0 {
			m.curBytes = 0
		}
		delete(m.entries, key)
	}
}

func (m *MemoryStore) evictLocked() {
	for len(m.entries) > m.maxSize || m.curBytes > m.maxBytes {
		front := m.lru.Front()
		if front == nil {
			break
		}
		item, _ := front.Value.(memLRUItem)
		m.removeLocked(item.key)
	}
}

func (m *MemoryStore) purgeExpiredLocked(now time.Time) {
	for _, e := range m.entries {
		if !e.expiresAt.IsZero() && now.After(e.expiresAt) {
			m.removeLocked(e.key)
		}
	}
}

func (m *MemoryStore) evictLoop() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			now := time.Now()
			m.mu.Lock()
			m.purgeExpiredLocked(now)
			m.evictLocked()
			m.mu.Unlock()
		case <-m.stopCh:
			return
		}
	}
}

func (m *MemoryStore) Get(_ context.Context, key string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[key]
	if !ok || e.isCounter {
		return nil, false
	}
	if !e.expiresAt.IsZero() && time.Now().After(e.expiresAt) {
		m.removeLocked(key)
		return nil, false
	}
	if e.elem != nil {
		m.lru.MoveToBack(e.elem)
	}
	out := make([]byte, len(e.value))
	copy(out, e.value)
	return out, true
}

func (m *MemoryStore) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	m.removeLocked(key)
	size := int64(len(value))
	if size > m.maxBytes {
		return nil
	}
	val := make([]byte, len(value))
	copy(val, value)
	var exp time.Time
	if ttl > 0 {
		exp = now.Add(ttl)
	}
	e := &memEntry{key: key, value: val, expiresAt: exp, size: size}
	e.elem = m.lru.PushBack(memLRUItem{key: key})
	m.entries[key] = e
	m.curBytes += size
	if len(m.entries) > m.maxSize || m.curBytes > m.maxBytes {
		m.evictLocked()
	}
	return nil
}

func (m *MemoryStore) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	m.removeLocked(key)
	m.mu.Unlock()
	return nil
}

func (m *MemoryStore) DeletePrefix(_ context.Context, prefix string) error {
	m.mu.Lock()
	for k := range m.entries {
		if strings.HasPrefix(k, prefix) {
			m.removeLocked(k)
		}
	}
	m.mu.Unlock()
	return nil
}

func (m *MemoryStore) IncrWithTTL(_ context.Context, key string, ttl time.Duration) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	e, ok := m.entries[key]
	if ok && !e.isCounter {
		// Explicit type conflict: drop the value entry before creating a counter.
		m.removeLocked(key)
		ok = false
	}
	if ok && !e.expiresAt.IsZero() && now.After(e.expiresAt) {
		m.removeLocked(key)
		ok = false
	}
	if !ok {
		size := int64(len(key))
		if size > m.maxBytes {
			return 1, nil
		}
		ne := &memEntry{
			key:       key,
			counter:   1,
			isCounter: true,
			expiresAt: now.Add(ttl),
			size:      size,
		}
		ne.elem = m.lru.PushBack(memLRUItem{key: key})
		m.entries[key] = ne
		m.curBytes += size
		if len(m.entries) > m.maxSize || m.curBytes > m.maxBytes {
			m.evictLocked()
		}
		return 1, nil
	}
	e.counter++
	if e.elem != nil {
		m.lru.MoveToBack(e.elem)
	}
	return e.counter, nil
}

func (m *MemoryStore) BackendName() string          { return "memory" }
func (m *MemoryStore) Ping(_ context.Context) error { return nil }
func (m *MemoryStore) Close() error {
	select {
	case <-m.stopCh:
	default:
		close(m.stopCh)
	}
	return nil
}

// RedisStore implements Store backed by Redis.
type RedisStore struct {
	client *redis.Client
	prefix string
}

func NewRedisStore(ctx context.Context, cfg config.RedisConfig) (*RedisStore, error) {
	var opts *redis.Options
	var err error
	if strings.HasPrefix(cfg.URL, "redis://") || strings.HasPrefix(cfg.URL, "rediss://") {
		opts, err = redis.ParseURL(cfg.URL)
		if err != nil {
			return nil, fmt.Errorf("parse redis url: %w", err)
		}
	} else {
		opts = &redis.Options{
			Addr:     cfg.URL,
			Password: cfg.Password,
			DB:       cfg.DB,
		}
	}
	if cfg.Password != "" && opts.Password == "" {
		opts.Password = cfg.Password
	}
	client := redis.NewClient(opts)
	pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := client.Ping(pingCtx).Err(); err != nil {
		_ = client.Close()
		return nil, err
	}
	return &RedisStore{client: client, prefix: cfg.Prefix}, nil
}

func (r *RedisStore) k(key string) string { return r.prefix + key }

func (r *RedisStore) Get(ctx context.Context, key string) ([]byte, bool) {
	b, err := r.client.Get(ctx, r.k(key)).Bytes()
	if err != nil {
		return nil, false
	}
	return b, true
}

func (r *RedisStore) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return r.client.Set(ctx, r.k(key), value, ttl).Err()
}

func (r *RedisStore) Delete(ctx context.Context, key string) error {
	return r.client.Del(ctx, r.k(key)).Err()
}

func (r *RedisStore) DeletePrefix(ctx context.Context, prefix string) error {
	iter := r.client.Scan(ctx, 0, r.k(prefix)+"*", 200).Iterator()
	var batch []string
	var delErr error
	flush := func() {
		if len(batch) == 0 {
			return
		}
		// Keep the first DEL failure: swallowing it would report a successful
		// invalidation while stale keys stay reachable in Redis.
		if err := r.client.Del(ctx, batch...).Err(); err != nil && delErr == nil {
			delErr = err
		}
		batch = batch[:0]
	}
	for iter.Next(ctx) {
		batch = append(batch, iter.Val())
		if len(batch) >= 100 {
			flush()
		}
	}
	flush()
	if err := iter.Err(); err != nil {
		return err
	}
	return delErr
}

func (r *RedisStore) IncrWithTTL(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	full := r.k(key)
	val, err := r.client.Incr(ctx, full).Result()
	if err != nil {
		return 0, err
	}
	if val == 1 && ttl > 0 {
		_ = r.client.Expire(ctx, full, ttl).Err()
	}
	return val, nil
}

func (r *RedisStore) BackendName() string { return "redis" }
func (r *RedisStore) Ping(ctx context.Context) error {
	return r.client.Ping(ctx).Err()
}
func (r *RedisStore) Close() error { return r.client.Close() }
