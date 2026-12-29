package limits

import (
	"errors"
	"testing"
	"time"
)

func TestDailyBudgetStopsAtLimit(t *testing.T) {
	b := NewDailyBudget(1000)
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	if err := b.Check(now); err != nil {
		t.Fatalf("fresh budget: %v", err)
	}
	b.Add(now, 600)
	if err := b.Check(now); err != nil {
		t.Fatalf("600 of 1000 used: %v", err)
	}
	b.Add(now, 400)
	if err := b.Check(now); !errors.Is(err, ErrDailyBudget) {
		t.Fatalf("1000 of 1000 used: got %v, want ErrDailyBudget", err)
	}
}

func TestDailyBudgetResetsAtUTCMidnight(t *testing.T) {
	b := NewDailyBudget(100)
	day1 := time.Date(2026, 12, 29, 23, 59, 0, 0, time.UTC)
	b.Add(day1, 100)
	if err := b.Check(day1); !errors.Is(err, ErrDailyBudget) {
		t.Fatalf("spent budget: got %v", err)
	}
	// 18:00 in UTC-6 on the 29th is already the 30th in UTC.
	day2 := time.Date(2026, 12, 29, 18, 0, 0, 0, time.FixedZone("UTC-6", -6*3600))
	if err := b.Check(day2); err != nil {
		t.Fatalf("next UTC day must start empty: %v", err)
	}
	if got := b.Snapshot(day2)["used_tokens"]; got != int64(0) {
		t.Errorf("used_tokens = %v, want 0", got)
	}
}

func TestDailyBudgetIgnoresNonPositive(t *testing.T) {
	b := NewDailyBudget(10)
	now := time.Now()
	b.Add(now, 0)
	b.Add(now, -5)
	if got := b.Snapshot(now)["used_tokens"]; got != int64(0) {
		t.Errorf("used_tokens = %v, want 0", got)
	}
}
