package ratelimit

import (
	"fmt"
	"net/netip"
	"testing"
	"time"
)

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func TestAllowRefillsOverTime(t *testing.T) {
	c := &clock{now: time.Unix(1000, 0)}
	l := New(10, time.Minute, c.Now)
	for i := range 10 {
		if ok, _ := l.Allow("a"); !ok {
			t.Fatalf("request %d of the burst was refused", i+1)
		}
	}
	ok, wait := l.Allow("a")
	if ok || wait != 6*time.Second {
		t.Fatalf("after the burst: ok = %v, wait = %v", ok, wait)
	}
	if ok, _ := l.Allow("b"); !ok {
		t.Error("another key shares the bucket")
	}
	c.now = c.now.Add(6 * time.Second)
	if ok, _ := l.Allow("a"); !ok {
		t.Error("no token after the wait")
	}
	if ok, _ := l.Allow("a"); ok {
		t.Error("more than one token refilled")
	}
}

func TestDelaySlowsInsteadOfLocking(t *testing.T) {
	c := &clock{now: time.Unix(1000, 0)}
	l := New(5, time.Minute, c.Now)
	for range 5 {
		if wait, ok := l.Delay("a", time.Minute); !ok || wait != 0 {
			t.Fatalf("burst: wait = %v, ok = %v", wait, ok)
		}
	}
	for _, want := range []time.Duration{12 * time.Second, 24 * time.Second} {
		if wait, ok := l.Delay("a", 30*time.Second); !ok || wait != want {
			t.Errorf("wait = %v, ok = %v, want %v", wait, ok, want)
		}
	}
	if wait, ok := l.Delay("a", 30*time.Second); ok || wait != 36*time.Second {
		t.Errorf("over the longest wait: wait = %v, ok = %v", wait, ok)
	}
	// The refused attempt took nothing.
	c.now = c.now.Add(36 * time.Second)
	if wait, ok := l.Delay("a", time.Minute); !ok || wait != 0 {
		t.Errorf("after waiting: wait = %v, ok = %v", wait, ok)
	}
}

func TestMemoryIsBounded(t *testing.T) {
	c := &clock{now: time.Unix(1000, 0)}
	l := New(5, time.Minute, c.Now)
	for i := range maxKeys + 10 {
		l.Allow(fmt.Sprint(i))
	}
	if n := len(l.buckets); n > maxKeys {
		t.Errorf("%d buckets", n)
	}
	// Idle keys are forgotten once full again.
	c.now = c.now.Add(time.Hour)
	l.Allow("new")
	if n := len(l.buckets); n != 1 {
		t.Errorf("%d buckets after an idle hour", n)
	}
}

func TestIPKey(t *testing.T) {
	for address, want := range map[string]string{
		"203.0.113.9":          "203.0.113.9",
		"::ffff:203.0.113.9":   "203.0.113.9",
		"2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64",
		"2001:db8:1:2::1%eth0": "2001:db8:1:2::/64",
	} {
		if got := IPKey(netip.MustParseAddr(address)); got != want {
			t.Errorf("IPKey(%s) = %s, want %s", address, got, want)
		}
	}
}
