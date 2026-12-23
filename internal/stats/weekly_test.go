package stats

import (
	"strings"
	"testing"
	"time"
)

func TestWeekRowsCompares(t *testing.T) {
	t.Parallel()
	this := Week{Ended: 8, Merged: 6, MergeMedian: 90 * time.Minute, Reviewed: 4, ChangesAsked: 1, MainRed: 3 * time.Hour, RedEpisodes: 3, RedFlakyShare: 0.5, RedToGreen: 40 * time.Minute, RunsIdle: 2, TasksDropped: 0}
	last := Week{Ended: 6, Merged: 4, MergeMedian: 30 * time.Minute, Reviewed: 4, ChangesAsked: 2, MainRed: 3 * time.Hour, RedEpisodes: 1, RedFlakyShare: 1, RedToGreen: 100 * time.Minute, RunsIdle: 5, TasksDropped: 1}
	rows := WeekRows(this, last)
	want := []WeekRow{
		{"Pull requests merged", "6", "4", "up 2"},
		{"Time to merge (usual)", "1 h 30 min", "30 min", "up 1 h"},
		{"Pull requests that needed changes after review", "25%", "50%", "down 25 points"},
		{"Tests failing on main", "3 h", "3 h", "same"},
		{"Times main went red", "3", "1", "up 2"},
		{"Of those, passed on re-run (flaky)", "50%", "100%", "down 50 points"},
		{"Median time to green", "40 min", "1 h 40 min", "down 1 h"},
		{"Runs that did nothing", "2", "5", "down 3"},
		{"Tasks dropped", "0", "1", "down 1"},
	}
	if len(rows) != len(want) {
		t.Fatalf("got %d rows, want %d: %+v", len(rows), len(want), rows)
	}
	for i := range want {
		if rows[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, rows[i], want[i])
		}
	}
}

func TestWeekRowsUnknownIsDashNotZero(t *testing.T) {
	t.Parallel()
	rows := WeekRows(Week{Merged: 2, MergeMedian: time.Hour}, Week{})
	if r := rows[1]; r.This != "1 h" || r.Last != "–" || r.Change != "" {
		t.Errorf("time to merge with nothing merged last week = %+v, want a dash and no change", r)
	}
	if r := rows[2]; r.This != "–" || r.Last != "–" || r.Change != "" {
		t.Errorf("share with nothing reviewed = %+v, want dashes", r)
	}
}

func TestWeekWords(t *testing.T) {
	t.Parallel()
	if (Week{}).HasData() {
		t.Error("an empty week has data")
	}
	if !(Week{RunsIdle: 1}).HasData() {
		t.Error("a week with an idle run has no data")
	}
	if s := WeekNotEnough(3); !strings.Contains(s, "at least 5 pull requests from agents") || !strings.Contains(s, "So far: 3") {
		t.Errorf("WeekNotEnough = %q", s)
	}
}

// A week that wasn't counted fully shows no number and never a change.
func TestWeekRowsPartial(t *testing.T) {
	t.Parallel()
	full := Week{Merged: 4, RunsIdle: 1}
	for name, c := range map[string]struct{ this, last Week }{
		"last": {full, Week{Merged: 6, Partial: true}},
		"this": {Week{Merged: 622, Partial: true}, full},
		"both": {Week{Partial: true}, Week{Partial: true}},
	} {
		for _, r := range WeekRows(c.this, c.last) {
			if r.Change != "" {
				t.Errorf("%s: %s shows a change %q", name, r.Label, r.Change)
			}
			if c.this.Partial && r.This != WeekNotCounted || c.last.Partial && r.Last != WeekNotCounted {
				t.Errorf("%s: %s = %q / %q", name, r.Label, r.This, r.Last)
			}
		}
	}
	if rows := WeekRows(full, full); rows[0].Change != "same" {
		t.Errorf("complete weeks: %+v", rows[0])
	}
}

// A week with a day that lost events keeps its numbers and its change, each
// marked; only a week counted late shows "not counted fully".
func TestWeekRowsLostDay(t *testing.T) {
	t.Parallel()
	rows := WeekRows(Week{Merged: 4, Lost: true}, Week{Merged: 6})
	if r := rows[0]; r.This != "4"+WeekMayBeLow || r.Last != "6" || r.Change != "down 2" {
		t.Errorf("merged row = %+v", r)
	}
	if r := WeekRows(Week{Lost: true}, Week{})[1]; r.This != weekDash {
		t.Errorf("an unknown number is marked: %+v", r)
	}
	rows = WeekRows(Week{Merged: 4, Lost: true, Partial: true}, Week{Merged: 6})
	if rows[0].This != WeekNotCounted || rows[0].Change != "" {
		t.Errorf("late counting wins: %+v", rows[0])
	}
}

func TestWeekRowsTokensPerMerged(t *testing.T) {
	t.Parallel()
	row := func(this, last Week) WeekRow {
		for _, r := range WeekRows(this, last) {
			if r.Label == WeekTokensLabel {
				return r
			}
		}
		t.Fatalf("no %q row", WeekTokensLabel)
		return WeekRow{}
	}
	// A number: 12.6M over 60 merged is 210k, from 52 of 60 runs.
	this := Week{Merged: 60, Usage: &WeekUsage{Tokens: 12.6e6, Ran: 52, Unknown: 8}}
	last := Week{Merged: 50, Usage: &WeekUsage{Tokens: 12.5e6, Ran: 50}}
	r := row(this, last)
	if r.This != "about 210k (from 52 of 60 runs)" || r.Last != "about 250k (from 50 of 50 runs)" || r.Change != "down about 40k" {
		t.Errorf("row = %+v", r)
	}
	// Under 70% of the runs reporting: not known, and no change.
	r = row(Week{Merged: 4, Usage: &WeekUsage{Tokens: 1e6, Ran: 8, Unknown: 12}}, last)
	if r.This != "not known (8 of 20 runs report)" || r.Change != "" {
		t.Errorf("row = %+v, want not known with the runs", r)
	}
	// No run reported, or nothing merged.
	if r = row(Week{Merged: 4, Usage: &WeekUsage{Unknown: 3}}, Week{Usage: &WeekUsage{}}); r.This != "not known" || r.Last != "–" {
		t.Errorf("row = %+v", r)
	}
	// Without usage (not read, or not shown) there is no row.
	for _, r := range WeekRows(Week{Merged: 3}, Week{Merged: 2}) {
		if r.Label == WeekTokensLabel {
			t.Errorf("row without usage: %+v", r)
		}
	}
}

// A week without episodes shows 0 and dashes; a partial week shows no number.
func TestWeekRowsMainRed(t *testing.T) {
	t.Parallel()
	row := func(this, last Week, label string) WeekRow {
		for _, r := range WeekRows(this, last) {
			if r.Label == label {
				return r
			}
		}
		t.Fatalf("no row %q", label)
		return WeekRow{}
	}
	const times, flaky, green = "Times main went red", "Of those, passed on re-run (flaky)", "Median time to green"
	none, some := Week{Merged: 1}, Week{Merged: 1, RedEpisodes: 2, RedFlakyShare: 0.5, RedToGreen: time.Hour}
	if r := row(none, some, times); r.This != "0" || r.Last != "2" || r.Change != "down 2" {
		t.Errorf("times = %+v", r)
	}
	for _, l := range []string{flaky, green} {
		if r := row(none, some, l); r.This != weekDash || r.Change != "" {
			t.Errorf("%s with no episodes = %+v, want a dash", l, r)
		}
	}
	if r := row(some, some, green); r.This != "1 h" || r.Change != "same" {
		t.Errorf("green = %+v", r)
	}
	for _, l := range []string{times, flaky, green} {
		if r := row(Week{Partial: true}, some, l); r.This != WeekNotCounted || r.Change != "" {
			t.Errorf("partial %s = %+v", l, r)
		}
	}
}
