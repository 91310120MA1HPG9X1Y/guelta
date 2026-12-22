package server

import (
	"net/netip"
	"sync"
	"time"
)

// limiter is a set of token buckets.
type limiter[K comparable] struct {
	rate, burst float64
	now         func() time.Time

	mu      sync.Mutex
	buckets map[K]bucket
	swept   time.Time
}

type bucket struct {
	tokens float64
	at     time.Time
}

func newLimiter[K comparable](rate, burst float64) *limiter[K] {
	return &limiter[K]{rate: rate, burst: burst, now: time.Now, buckets: map[K]bucket{}}
}

func (l *limiter[K]) allow(k K) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	// A bucket that has had time to refill completely carries no information.
	refill := time.Duration(l.burst / l.rate * float64(time.Second))
	if now.Sub(l.swept) > max(refill, time.Minute) {
		for k, b := range l.buckets {
			if now.Sub(b.at) > refill {
				delete(l.buckets, k)
			}
		}
		l.swept = now
	}
	b, ok := l.buckets[k]
	if !ok {
		b.tokens = l.burst
	} else {
		b.tokens = min(l.burst, b.tokens+now.Sub(b.at).Seconds()*l.rate)
	}
	b.at = now
	allowed := b.tokens >= 1
	if allowed {
		b.tokens--
	}
	l.buckets[k] = b
	return allowed
}

// limitKey groups IPv6 clients by /64, the usual allocation for one subscriber.
func limitKey(ip netip.Addr) netip.Addr {
	if ip.Is6() {
		if p, err := ip.Prefix(64); err == nil {
			return p.Addr()
		}
	}
	return ip
}
