package web

import (
	"testing"
	"time"
)

func TestRateLimiterAllowsUpToLimitThenBlocks(t *testing.T) {
	l := NewRateLimiter(3, time.Minute)
	for i := 0; i < 3; i++ {
		if !l.Allow("a") {
			t.Fatalf("hit %d should be allowed", i+1)
		}
	}
	if l.Allow("a") {
		t.Fatal("fourth hit should be blocked")
	}
	if !l.Allow("b") {
		t.Fatal("a different key should have its own window")
	}
}

func TestRateLimiterBlockedReportsExhaustedWindowWithoutRecording(t *testing.T) {
	l := NewRateLimiter(2, time.Minute)
	if l.Blocked("a") {
		t.Fatal("unknown key must not be blocked")
	}
	l.Allow("a")
	if l.Blocked("a") {
		t.Fatal("key below the limit must not be blocked")
	}
	l.Allow("a")
	if !l.Blocked("a") {
		t.Fatal("key at the limit must be blocked")
	}
	if l.Allow("a") {
		t.Fatal("next hit must still be rejected")
	}
	if !l.Blocked("a") {
		t.Fatal("Blocked must not have reset the window")
	}

	// An expired window is not blocked even though the stale count is at limit.
	l.mu.Lock()
	l.hits["a"] = rateWindow{count: 5, reset: time.Now().Add(-time.Second)}
	l.mu.Unlock()
	if l.Blocked("a") {
		t.Fatal("expired window must not be reported as blocked")
	}
}

func TestRateLimiterSweepEvictsExpiredEntries(t *testing.T) {
	l := NewRateLimiter(1, time.Minute)
	l.Allow("old")

	// Force the stored window to be expired and the sweep to be due.
	l.mu.Lock()
	l.hits["old"] = rateWindow{count: 1, reset: time.Now().Add(-time.Hour)}
	l.lastSweep = time.Now().Add(-time.Hour)
	l.mu.Unlock()

	l.Allow("new")

	l.mu.Lock()
	_, present := l.hits["old"]
	l.mu.Unlock()
	if present {
		t.Fatal("expired entry should have been swept")
	}
}
