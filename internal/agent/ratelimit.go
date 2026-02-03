package agent

import (
	"sync"
	"time"
)

// RateLimiter implements rate limiting for queries
type RateLimiter struct {
	maxPerMinute int
	maxPerHour   int

	minuteCount int
	hourCount   int
	lastMinute  time.Time
	lastHour    time.Time

	mu sync.Mutex
}

// NewRateLimiter creates a new rate limiter
func NewRateLimiter(perMinute, perHour int) *RateLimiter {
	now := time.Now()
	return &RateLimiter{
		maxPerMinute: perMinute,
		maxPerHour:   perHour,
		lastMinute:   now,
		lastHour:     now,
	}
}

// Allow checks if a request is allowed under the rate limit
func (r *RateLimiter) Allow() bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := time.Now()

	// Reset minute counter if a minute has passed
	if now.Sub(r.lastMinute) > time.Minute {
		r.minuteCount = 0
		r.lastMinute = now
	}

	// Reset hour counter if an hour has passed
	if now.Sub(r.lastHour) > time.Hour {
		r.hourCount = 0
		r.lastHour = now
	}

	// Check limits
	if r.minuteCount >= r.maxPerMinute {
		return false
	}
	if r.hourCount >= r.maxPerHour {
		return false
	}

	// Increment counters
	r.minuteCount++
	r.hourCount++

	return true
}

// Stats returns current rate limit statistics
func (r *RateLimiter) Stats() (minuteRemaining, hourRemaining int) {
	r.mu.Lock()
	defer r.mu.Unlock()

	minuteRemaining = r.maxPerMinute - r.minuteCount
	if minuteRemaining < 0 {
		minuteRemaining = 0
	}

	hourRemaining = r.maxPerHour - r.hourCount
	if hourRemaining < 0 {
		hourRemaining = 0
	}

	return
}
