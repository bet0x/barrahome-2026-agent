package limits

import (
	"errors"
	"sync"
	"time"
)

// ErrDailyBudget is returned once an address has spent its tokens for the day.
var ErrDailyBudget = errors.New("daily token budget spent")

// PerIPDailyBudget caps the upstream tokens one address may spend in a UTC
// day. It is checked before a turn and charged after it, so the turn that
// crosses the limit still finishes; the next one is refused. The map starts
// over each UTC day, so it needs no sweeper, and it lives in memory, so a
// restart starts the day over.
type PerIPDailyBudget struct {
	mu    sync.Mutex
	limit int64
	day   string
	used  map[string]int64
}

// NewPerIPDailyBudget returns a budget of limit tokens per address per UTC day.
func NewPerIPDailyBudget(limit int64) *PerIPDailyBudget {
	return &PerIPDailyBudget{limit: limit, used: make(map[string]int64)}
}

func (b *PerIPDailyBudget) roll(now time.Time) {
	if d := now.UTC().Format("2006-01-02"); d != b.day {
		b.day = d
		b.used = make(map[string]int64)
	}
}

// Check returns ErrDailyBudget when ip has spent today's tokens.
func (b *PerIPDailyBudget) Check(ip string, now time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.roll(now)
	if b.used[ip] >= b.limit {
		return ErrDailyBudget
	}
	return nil
}

// Add charges tokens to ip.
func (b *PerIPDailyBudget) Add(ip string, now time.Time, tokens int64) {
	if tokens <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.roll(now)
	b.used[ip] += tokens
}

// Snapshot reports the day, the limit and how many addresses spent anything,
// for /healthz. It names no address.
func (b *PerIPDailyBudget) Snapshot(now time.Time) map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.roll(now)
	return map[string]any{"day": b.day, "per_ip_limit_tokens": b.limit, "addresses_today": len(b.used)}
}
