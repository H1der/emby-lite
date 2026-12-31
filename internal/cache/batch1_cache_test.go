package cache

import (
	"context"
	"testing"
	"time"
)

func TestMemoryStoreByteLimitLRUAndDelete(t *testing.T) {
	store := NewMemoryStoreWithLimit(10, 12)
	defer store.Close()
	ctx := context.Background()
	if err := store.Set(ctx, "a", []byte("1234"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "b", []byte("1234"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "c", []byte("1234"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if store.curBytes > 12 {
		t.Fatalf("curBytes=%d exceeds maxBytes=12", store.curBytes)
	}
	// Touch "a" so "b" becomes the least recently used entry.
	if _, ok := store.Get(ctx, "a"); !ok {
		t.Fatal("expected a to still exist")
	}
	if err := store.Set(ctx, "d", []byte("1234"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.Get(ctx, "b"); ok {
		t.Fatal("expected least recently used key b to be evicted")
	}
	if _, ok := store.Get(ctx, "a"); !ok {
		t.Fatal("expected recently used key a to survive")
	}
	if _, ok := store.Get(ctx, "c"); !ok {
		t.Fatal("expected key c to survive")
	}
	if _, ok := store.Get(ctx, "d"); !ok {
		t.Fatal("expected key d to survive")
	}
	if store.curBytes > 12 {
		t.Fatalf("curBytes=%d exceeds maxBytes=12 after eviction", store.curBytes)
	}

	// Overwrite must not leak byte accounting.
	if err := store.Set(ctx, "a", []byte("123456"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if store.curBytes > 12 {
		t.Fatalf("curBytes=%d exceeds maxBytes after overwrite", store.curBytes)
	}
	// Oversized payloads are simply not cached.
	if err := store.Set(ctx, "huge", make([]byte, 100), time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.Get(ctx, "huge"); ok {
		t.Fatal("expected oversized value not to be cached")
	}
	// DeletePrefix and Delete restore byte accounting.
	if err := store.DeletePrefix(ctx, "c"); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.Get(ctx, "c"); ok {
		t.Fatal("expected DeletePrefix to remove c")
	}
	if err := store.Delete(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if store.curBytes < 0 || store.curBytes > 12 {
		t.Fatalf("unexpected curBytes=%d", store.curBytes)
	}
}

func TestMemoryStoreDefaultByteLimitAndExpiry(t *testing.T) {
	store := NewMemoryStore(4)
	defer store.Close()
	if store.maxBytes != 64<<20 {
		t.Fatalf("default maxBytes=%d, want 64MB", store.maxBytes)
	}
	ctx := context.Background()
	if err := store.Set(ctx, "short", []byte("x"), 5*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	time.Sleep(12 * time.Millisecond)
	if _, ok := store.Get(ctx, "short"); ok {
		t.Fatal("expected expired entry to miss")
	}
	if store.curBytes != 0 {
		t.Fatalf("expected expired entry bytes released, got %d", store.curBytes)
	}
	// Counters still work and can be invalidated.
	n, err := store.IncrWithTTL(ctx, "rl", time.Second)
	if err != nil || n != 1 {
		t.Fatalf("IncrWithTTL n=%d err=%v", n, err)
	}
	n, _ = store.IncrWithTTL(ctx, "rl", time.Second)
	if n != 2 {
		t.Fatalf("IncrWithTTL expected 2, got %d", n)
	}
}
