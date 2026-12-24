package connection

import "time"

// backoff is full-jitter exponential backoff: the n-th delay, from zero, is
// uniform between zero and min(max, base doubled n times).
type backoff struct {
	base, max time.Duration
	// random returns a uniform value in [0, n).
	random  func(n int64) int64
	ceiling time.Duration
}

func (b *backoff) next() time.Duration {
	if b.ceiling == 0 {
		b.ceiling = b.base
	} else {
		b.ceiling *= 2
	}
	b.ceiling = min(b.ceiling, b.max)
	return time.Duration(b.random(int64(b.ceiling) + 1))
}

func (b *backoff) reset() { b.ceiling = 0 }
