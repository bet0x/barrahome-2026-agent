package limits

import (
	"errors"
	"sync"
	"time"
)

// ErrDailyBudget is returned once the day's token budget is spent.
var ErrDailyBudget = errors.New("daily token budget spent")

// DailyBudget caps the tokens the agent may spend upstream in one UTC day,
// across every visitor. The per-IP quota bounds one visitor; this bounds all
// of them together, so many addresses cannot run up the bill.
//
// Check happens before a turn and Add after it, so turns already in flight
// when the budget runs out still finish: the overshoot is at most the
// concurrency cap times one turn. The count lives in memory and starts over
// on restart, which only ever loosens the cap for the rest of that day.
type DailyBudget struct {
	mu    sync.Mutex
	limit int64
	day   string
	used  int64
}

// NewDailyBudget returns a budget of limit tokens per UTC day.
func NewDailyBudget(limit int64) *DailyBudget {
	return &DailyBudget{limit: limit}
}

func (b *DailyBudget) roll(now time.Time) {
	if d := now.UTC().Format("2006-01-02"); d != b.day {
		b.day = d
		b.used = 0
	}
}

// Check returns ErrDailyBudget when today's tokens are spent.
func (b *DailyBudget) Check(now time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.roll(now)
	if b.used >= b.limit {
		return ErrDailyBudget
	}
	return nil
}

// Add records tokens spent by a finished turn.
func (b *DailyBudget) Add(now time.Time, tokens int64) {
	if tokens <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.roll(now)
	b.used += tokens
}

// Snapshot reports today's usage for /healthz.
func (b *DailyBudget) Snapshot(now time.Time) map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.roll(now)
	return map[string]any{"day": b.day, "used_tokens": b.used, "limit_tokens": b.limit}
}
