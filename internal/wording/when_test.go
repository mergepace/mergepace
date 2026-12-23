package wording

import (
	"testing"
	"time"
)

func TestDuration(t *testing.T) {
	t.Parallel()
	for d, want := range map[time.Duration]string{
		-time.Minute:                     "0 min",
		0:                                "0 min",
		59*time.Minute + 59*time.Second:  "59 min",
		time.Hour:                        "1 h",
		3*time.Hour + 20*time.Minute:     "3 h 20 min",
		47*time.Hour + 59*time.Minute:    "47 h 59 min",
		48 * time.Hour:                   "2 days",
		4*24*time.Hour + 5*time.Hour:     "4 days",
		1025 * time.Hour:                 "42 days",
		119*time.Minute + 36*time.Second: "1 h 59 min",
	} {
		if got := Duration(d); got != want {
			t.Errorf("Duration(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestAgoAndTime(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 15, 4, 0, 0, time.UTC)
	if got := Ago(now, now.Add(-4*time.Minute)); got != "4 min ago" {
		t.Errorf("Ago = %q", got)
	}
	if got := Ago(now, now.Add(-2*24*time.Hour)); got != "2 days ago" {
		t.Errorf("Ago = %q", got)
	}
	if got := Ago(now, now.Add(-10*time.Second)); got != "under 1 min ago" {
		t.Errorf("Ago = %q", got)
	}
	if got := Time(now, now.Add(-time.Hour)); got != "14:04 UTC" {
		t.Errorf("Time today = %q", got)
	}
	if got := Time(now, time.Date(2026, 12, 22, 15, 4, 0, 0, time.UTC)); got != "Tue 22 Dec, 15:04 UTC" {
		t.Errorf("Time other day = %q", got)
	}
}
