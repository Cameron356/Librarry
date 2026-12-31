package auth

import (
	"sync"
	"time"
)

// Limiter is an in-memory sliding-window rate limiter (5 attempts / 5 min).
type Limiter struct {
	mu      sync.Mutex
	window  time.Duration
	limit   int
	entries map[string][]time.Time
	now     func() time.Time
}

func NewLimiter(limit int, window time.Duration) *Limiter {
	if limit <= 0 {
		limit = 5
	}
	if window <= 0 {
		window = 5 * time.Minute
	}
	return &Limiter{window: window, limit: limit, entries: map[string][]time.Time{}, now: time.Now}
}

// SetClock overrides the clock (tests).
func (l *Limiter) SetClock(fn func() time.Time) { l.now = fn }

func (l *Limiter) prune(key string, now time.Time) {
	list := l.entries[key]
	cut := now.Add(-l.window)
	i := 0
	for i < len(list) && !list[i].After(cut) {
		i++
	}
	if i > 0 {
		l.entries[key] = list[i:]
	}
	if len(l.entries[key]) == 0 {
		delete(l.entries, key)
	}
}

// Allow reports whether key is under the limit and, if not, seconds to wait.
func (l *Limiter) Allow(key string) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.prune(key, now)
	list := l.entries[key]
	if len(list) >= l.limit {
		wait := int(l.window.Seconds() - now.Sub(list[0]).Seconds())
		if wait < 1 {
			wait = 1
		}
		return false, wait
	}
	return true, 0
}

// Record registers one attempt (typically a failed login).
func (l *Limiter) Record(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.prune(key, now)
	l.entries[key] = append(l.entries[key], now)
}

// Reset clears a key's attempts (successful login).
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, key)
}
