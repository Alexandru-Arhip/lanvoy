package api

import (
	"sync"
	"time"
)

// limiter allows each key a number of events per period, refilling evenly.
type limiter struct {
	mu      sync.Mutex
	rate    float64 // Events per second.
	burst   float64
	buckets map[string]*bucket
	now     func() time.Time
}

type bucket struct {
	tokens float64
	at     time.Time
}

func newLimiter(events int, period time.Duration) *limiter {
	return &limiter{
		rate:    float64(events) / period.Seconds(),
		burst:   float64(events),
		buckets: map[string]*bucket{},
		now:     time.Now,
	}
}

// allow reports whether key may have one more event now, and otherwise how
// long until it may.
func (l *limiter) allow(key string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.burst, at: now}
		l.buckets[key] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.at).Seconds()*l.rate)
	b.at = now
	if b.tokens >= 1 {
		b.tokens--
		return 0, true
	}
	// Full buckets hold nothing worth keeping.
	for k, other := range l.buckets {
		if min(l.burst, other.tokens+now.Sub(other.at).Seconds()*l.rate) >= l.burst {
			delete(l.buckets, k)
		}
	}
	return time.Duration((1 - b.tokens) / l.rate * float64(time.Second)), false
}
