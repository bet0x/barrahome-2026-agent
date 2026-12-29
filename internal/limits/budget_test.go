package limits

import (
	"errors"
	"testing"
	"time"
)

func TestPerIPDailyBudgetStopsAtLimit(t *testing.T) {
	b := NewPerIPDailyBudget(1000)
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	b.Add("a", now, 600)
	if err := b.Check("a", now); err != nil {
		t.Fatalf("600 of 1000 used: %v", err)
	}
	b.Add("a", now, 400)
	if err := b.Check("a", now); !errors.Is(err, ErrDailyBudget) {
		t.Fatalf("1000 of 1000 used: got %v, want ErrDailyBudget", err)
	}
	if err := b.Check("b", now); err != nil {
		t.Fatalf("another address is untouched: %v", err)
	}
}

func TestPerIPDailyBudgetResetsAtUTCMidnight(t *testing.T) {
	b := NewPerIPDailyBudget(100)
	day1 := time.Date(2026, 12, 29, 23, 59, 0, 0, time.UTC)
	b.Add("a", day1, 100)
	if err := b.Check("a", day1); !errors.Is(err, ErrDailyBudget) {
		t.Fatalf("spent budget: got %v", err)
	}
	// 18:00 in UTC-6 on the 29th is already the 30th in UTC.
	day2 := time.Date(2026, 12, 29, 18, 0, 0, 0, time.FixedZone("UTC-6", -6*3600))
	if err := b.Check("a", day2); err != nil {
		t.Fatalf("next UTC day must start empty: %v", err)
	}
	if n := b.Snapshot(day2)["addresses_today"]; n != 0 {
		t.Errorf("addresses_today = %v, want 0", n)
	}
}

func TestPerIPDailyBudgetIgnoresNonPositive(t *testing.T) {
	b := NewPerIPDailyBudget(10)
	now := time.Now()
	b.Add("a", now, 0)
	b.Add("a", now, -5)
	if n := b.Snapshot(now)["addresses_today"]; n != 0 {
		t.Errorf("addresses_today = %v, want 0", n)
	}
}
