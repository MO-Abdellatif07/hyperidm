package engine

import (
	"context"
	"sync"
	"time"
)

// TokenBucketLimiter provides thread-safe, live-adjustable byte-rate throttling.
// A rate <= 0 means unlimited.
type TokenBucketLimiter struct {
	mu       sync.Mutex
	rate     int64   // bytes per second
	tokens   float64 // available bytes
	maxBurst float64
	lastTime time.Time
}

// NewLimiter constructs a TokenBucketLimiter with the given bytes/sec limit.
func NewLimiter(bytesPerSec int64) *TokenBucketLimiter {
	l := &TokenBucketLimiter{
		lastTime: time.Now(),
	}
	l.SetRate(bytesPerSec)
	return l
}

// SetRate dynamically updates the rate limit without dropping active waiters.
func (l *TokenBucketLimiter) SetRate(bytesPerSec int64) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.rate = bytesPerSec
	if bytesPerSec <= 0 {
		l.tokens = 0
		l.maxBurst = 0
		return
	}
	// Keep burst responsive for 32KB read chunks while still pacing accurately over ~1-2s.
	burst := float64(bytesPerSec) / 4.0
	if burst < 32*1024 {
		burst = 32 * 1024
	}
	if burst > float64(bytesPerSec) {
		burst = float64(bytesPerSec)
	}
	l.maxBurst = burst
	if l.tokens > l.maxBurst {
		l.tokens = l.maxBurst
	}
	l.lastTime = time.Now()
}

// Rate returns the currently configured bytes/sec limit (<=0 means unlimited).
func (l *TokenBucketLimiter) Rate() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rate
}

// WaitN blocks until n bytes are permitted under the current rate or ctx is canceled.
func (l *TokenBucketLimiter) WaitN(ctx context.Context, n int) error {
	if l == nil || n <= 0 {
		return nil
	}

	remaining := float64(n)
	for remaining > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}

		l.mu.Lock()
		rate := l.rate
		if rate <= 0 {
			l.mu.Unlock()
			return nil
		}

		now := time.Now()
		elapsed := now.Sub(l.lastTime).Seconds()
		if elapsed > 0 {
			l.tokens += elapsed * float64(rate)
			if l.tokens > l.maxBurst {
				l.tokens = l.maxBurst
			}
			l.lastTime = now
		}

		take := remaining
		if take > l.maxBurst {
			take = l.maxBurst
		}
		if l.tokens >= take {
			l.tokens -= take
			remaining -= take
			l.mu.Unlock()
			continue
		}

		// Consume whatever tokens are available if positive, wait for deficit
		if l.tokens > 0 {
			remaining -= l.tokens
			l.tokens = 0
		}
		need := remaining
		if need > l.maxBurst {
			need = l.maxBurst
		}
		waitSec := need / float64(rate)
		if waitSec < 0.005 {
			waitSec = 0.005
		}
		if waitSec > 0.1 {
			waitSec = 0.1
		}
		l.mu.Unlock()

		timer := time.NewTimer(time.Duration(waitSec * float64(time.Second)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return nil
}
