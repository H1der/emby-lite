package cache

import (
	"context"
	"testing"
	"time"
)

func TestMemoryStoreExpiredCounterDoesNotLeakBytes(t *testing.T) {
	store := NewMemoryStoreWithLimit(64, 1024)
	defer store.Close()
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		n, err := store.IncrWithTTL(ctx, "counter-key", 5*time.Millisecond)
		if err != nil || n != 1 {
			t.Fatalf("iteration %d: n=%d err=%v", i, n, err)
		}
		time.Sleep(12 * time.Millisecond)
	}
	if err := store.Delete(ctx, "counter-key"); err != nil {
		t.Fatal(err)
	}
	if store.curBytes != 0 {
		t.Fatalf("ghost counter bytes leaked: curBytes=%d", store.curBytes)
	}
	if len(store.entries) != 0 {
		t.Fatalf("expected empty store, entries=%d", len(store.entries))
	}
}

func TestMemoryStoreEmptyKeyAndTypeConflict(t *testing.T) {
	store := NewMemoryStoreWithLimit(8, 1024)
	defer store.Close()
	ctx := context.Background()
	if err := store.Set(ctx, "", []byte("v"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if v, ok := store.Get(ctx, ""); !ok || string(v) != "v" {
		t.Fatalf("empty key roundtrip v=%q ok=%v", v, ok)
	}
	if err := store.Delete(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if store.curBytes != 0 {
		t.Fatalf("curBytes=%d after empty key delete", store.curBytes)
	}
	if err := store.Set(ctx, "k", []byte("value"), time.Minute); err != nil {
		t.Fatal(err)
	}
	n, err := store.IncrWithTTL(ctx, "k", time.Minute)
	if err != nil || n != 1 {
		t.Fatalf("type conflict incr n=%d err=%v", n, err)
	}
	if _, ok := store.Get(ctx, "k"); ok {
		t.Fatal("value entry should have been replaced by counter")
	}
	if err := store.Delete(ctx, "k"); err != nil {
		t.Fatal(err)
	}
	if store.curBytes != 0 {
		t.Fatalf("curBytes=%d after conflict delete", store.curBytes)
	}
}
