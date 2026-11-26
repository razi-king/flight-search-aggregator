package ratelimit

import (
	"testing"
	"time"
)

func TestTokenBucket(t *testing.T) {
	now := time.Unix(0, 0)
	l := New(60, 3, func() time.Time { return now }) // 1 token per second, burst 3

	// The burst: 3 quick requests pass, the 4th is rejected.
	for i := 0; i < 3; i++ {
		if ok, _ := l.Allow("ip1"); !ok {
			t.Fatalf("request %d of the burst should pass", i+1)
		}
	}
	ok, retry := l.Allow("ip1")
	if ok || retry <= 0 || retry > time.Second {
		t.Fatalf("4th request: ok=%v retry=%v, want rejected with retry ≤ 1s", ok, retry)
	}

	// Another client has its own bucket.
	if ok, _ := l.Allow("ip2"); !ok {
		t.Fatal("limits are per client")
	}

	// One second later exactly one token has dripped back in.
	now = now.Add(time.Second)
	if ok, _ := l.Allow("ip1"); !ok {
		t.Fatal("a token should have refilled")
	}
	if ok, _ := l.Allow("ip1"); ok {
		t.Fatal("only one token refilled")
	}
}

func TestCleanupForgetsIdleClients(t *testing.T) {
	now := time.Unix(0, 0)
	l := New(60, 3, func() time.Time { return now })
	l.Allow("a")
	now = now.Add(time.Hour)
	if n := l.Cleanup(10 * time.Minute); n != 1 {
		t.Fatalf("removed %d, want 1", n)
	}
}
