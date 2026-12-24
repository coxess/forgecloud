package connection

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

func TestBackoff(t *testing.T) {
	var drawn []time.Duration
	b := backoff{base: time.Second, max: time.Minute, random: func(n int64) int64 {
		drawn = append(drawn, time.Duration(n-1))
		return n - 1
	}}
	for range 9 {
		b.next()
	}
	want := []time.Duration{1, 2, 4, 8, 16, 32, 60, 60, 60}
	for i, w := range want {
		if drawn[i] != w*time.Second {
			t.Errorf("delay %d is drawn from up to %v, want %v", i, drawn[i], w*time.Second)
		}
	}
	b.reset()
	if d := b.next(); d != time.Second {
		t.Errorf("after reset %v", d)
	}
}

// Full jitter draws from zero up to the ceiling.
func TestBackoffIsFullJitter(t *testing.T) {
	low, high := time.Duration(math.MaxInt64), time.Duration(0)
	b := backoff{base: time.Second, max: time.Second, random: rand.Int64N}
	for range 1000 {
		d := b.next()
		low, high = min(low, d), max(high, d)
	}
	if low > 100*time.Millisecond || high < 900*time.Millisecond || high > time.Second {
		t.Errorf("delays from %v to %v", low, high)
	}
}
