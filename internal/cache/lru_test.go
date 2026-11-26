package cache

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
)

func TestLRUEvictsLeastRecentlyUsed(t *testing.T) {
	c := NewLRU[string, int](2, nil)
	c.Set("a", 1, time.Minute)
	c.Set("b", 2, time.Minute)
	c.Get("a")                 // "a" is now most recently used, "b" is least
	c.Set("c", 3, time.Minute) // over capacity → evict "b"

	if _, ok := c.Get("b"); ok {
		t.Fatal("b should have been evicted")
	}
	if !reflect.DeepEqual(c.Keys(), []string{"c", "a"}) {
		t.Fatalf("order = %v, want [c a]", c.Keys())
	}
}

func TestLRUExpiry(t *testing.T) {
	now := time.Unix(0, 0)
	c := NewLRU[string, int](10, func() time.Time { return now })
	c.Set("k", 1, 5*time.Second)
	now = now.Add(4 * time.Second)
	if _, ok := c.Get("k"); !ok {
		t.Fatal("not yet expired")
	}
	now = now.Add(2 * time.Second)
	if _, ok := c.Get("k"); ok {
		t.Fatal("should have expired")
	}
	if c.Len() != 0 {
		t.Fatal("expired item should be removed on access")
	}
}

func TestLRUUpdateMovesToFront(t *testing.T) {
	c := NewLRU[string, int](2, nil)
	c.Set("a", 1, time.Minute)
	c.Set("b", 2, time.Minute)
	c.Set("a", 10, time.Minute) // update, not insert
	c.Set("c", 3, time.Minute)  // evicts b, not a
	if v, ok := c.Get("a"); !ok || v != 10 {
		t.Fatalf("a = %v,%v want 10,true", v, ok)
	}
}

// The Redis cache is tested against miniredis: a real Redis protocol server
// that runs inside the test process, so no Docker is needed.
func TestRedisOfferCache(t *testing.T) {
	mr := miniredis.RunT(t)
	rc, err := NewRedisOfferCache("redis://" + mr.Addr())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, ok := rc.Get(ctx, "missing"); ok {
		t.Fatal("expected a miss")
	}

	offers := []domain.Offer{{ID: "x", FlightNumber: "AI-101", PricePaise: 499900, DurationMins: 130}}
	rc.Set(ctx, "BOM-DEL", offers, 30*time.Second)
	got, ok := rc.Get(ctx, "BOM-DEL")
	if !ok || len(got) != 1 || got[0].PricePaise != 499900 || got[0].DurationMins != 130 {
		t.Fatalf("round trip failed: %+v %v", got, ok)
	}

	mr.FastForward(31 * time.Second) // let Redis expire the key
	if _, ok := rc.Get(ctx, "BOM-DEL"); ok {
		t.Fatal("entry should have expired in Redis")
	}

	mr.Close() // Redis goes down: the cache must fail OPEN (a miss), not crash
	if _, ok := rc.Get(ctx, "BOM-DEL"); ok {
		t.Fatal("a broken Redis must behave like a miss")
	}
}
