// Package ratelimit counts events in memory with one token bucket per key, as
// described in docs/04-api/api-overview.md#rate-limits.
package ratelimit

import (
	"net/netip"
	"sync"
	"time"
)

// maxKeys bounds memory, since callers choose some keys, such as email
// addresses.
const maxKeys = 100_000

// Limiter allows a number of events per period for each key, with a burst of
// the same number.
type Limiter struct {
	burst  float64
	period time.Duration
	rate   float64 // tokens per second
	now    func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
	swept   time.Time
}

type bucket struct {
	tokens float64
	at     time.Time
}

// New returns a Limiter allowing limit events per period for each key.
func New(limit int, period time.Duration, now func() time.Time) *Limiter {
	return &Limiter{
		burst:   float64(limit),
		period:  period,
		rate:    float64(limit) / period.Seconds(),
		now:     now,
		buckets: map[string]*bucket{},
		swept:   now(),
	}
}

// Allow takes a token for key. When none is left it reports how long until one
// is, for a Retry-After header.
func (l *Limiter) Allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.bucket(key)
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	return false, l.wait(b)
}

// Delay takes a token for key and returns how long the caller must wait before
// going on, which slows attempts down instead of locking the key. It returns
// false, without taking a token, when the wait would exceed maxWait.
func (l *Limiter) Delay(key string, maxWait time.Duration) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.bucket(key)
	if b.tokens >= 1 {
		b.tokens--
		return 0, true
	}
	wait := l.wait(b)
	if wait > maxWait {
		return wait, false
	}
	b.tokens--
	return wait, true
}

func (l *Limiter) wait(b *bucket) time.Duration {
	return time.Duration((1 - b.tokens) / l.rate * float64(time.Second))
}

// bucket returns the refilled bucket of key. The caller holds the lock.
func (l *Limiter) bucket(key string) *bucket {
	now := l.now()
	if now.Sub(l.swept) >= l.period || len(l.buckets) >= maxKeys {
		l.sweep(now)
	}
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.burst, at: now}
		l.buckets[key] = b
		return b
	}
	l.refill(b, now)
	return b
}

func (l *Limiter) refill(b *bucket, now time.Time) {
	if elapsed := now.Sub(b.at); elapsed > 0 {
		b.tokens = min(l.burst, b.tokens+elapsed.Seconds()*l.rate)
		b.at = now
	}
}

// sweep forgets full buckets, which behave like new ones. Under a flood of
// keys some others are forgotten too, which only gives them a fresh burst.
func (l *Limiter) sweep(now time.Time) {
	l.swept = now
	for key, b := range l.buckets {
		l.refill(b, now)
		if b.tokens >= l.burst {
			delete(l.buckets, key)
		}
	}
	for key := range l.buckets {
		if len(l.buckets) < maxKeys*9/10 {
			break
		}
		delete(l.buckets, key)
	}
}

// IPKey is the key of a client address. An IPv6 host usually controls a whole
// /64, so that the /64 counts as one client.
func IPKey(addr netip.Addr) string {
	addr = addr.Unmap()
	if addr.Is6() {
		if prefix, err := addr.Prefix(64); err == nil {
			return prefix.String()
		}
	}
	return addr.String()
}
