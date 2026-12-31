package stats

import (
	"testing"
	"time"
)

var moreFrom = time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
var moreTo = moreFrom.AddDate(0, 0, 7)

func morePull(pr int, day int, parts map[string]int) Pull {
	p := Pull{PR: pr, Outcome: OutcomeMerged, Ended: moreFrom.AddDate(0, 0, day),
		Seconds: map[string]float64{}, Started: parts}
	return p
}

func moreByKey(ls []MoreLine) map[string]MoreLine {
	m := map[string]MoreLine{}
	for _, l := range ls {
		m[l.Key] = l
	}
	return m
}

func TestMoreUndoneAndPerson(t *testing.T) {
	t.Parallel()
	pulls := []Pull{
		morePull(1, 1, nil),
		morePull(2, 2, map[string]int{PartReviewPeople: 1}),
		morePull(3, 3, nil),
		morePull(4, 3, nil),
		{PR: 5, Outcome: OutcomeClosed, Ended: moreFrom.AddDate(0, 0, 2)},
		morePull(6, -3, nil), // merged before the period
	}
	in := MoreInput{Pulls: pulls, People: map[int]bool{3: true},
		Reverts: []Revert{
			{Undone: 1, At: pulls[0].Ended.Add(6 * 24 * time.Hour)}, // inside 7 days
			{Undone: 2, At: pulls[1].Ended.Add(8 * 24 * time.Hour)}, // too late
			{Undone: 3, At: pulls[2].Ended.Add(-time.Hour)},         // before the merge
			{Undone: 5, At: pulls[4].Ended.Add(time.Hour)},          // closed, not merged
		}}
	m := moreByKey(More(in, moreFrom, moreTo))
	if l := m[MoreUndone]; l.Value != "1" || l.Of != "of 4 merged" {
		t.Errorf("undone = %+v", l)
	}
	if l := m[MorePerson]; l.Value != "50%" || l.Of != "2 of 4 merged" {
		t.Errorf("person = %+v", l)
	}
	// Without a record of other accounts, only review_people counts.
	in.People = nil
	if l := moreByKey(More(in, moreFrom, moreTo))[MorePerson]; l.Value != "25%" {
		t.Errorf("person without accounts = %+v", l)
	}
}

func TestMoreNothingMergedHidesLines(t *testing.T) {
	t.Parallel()
	m := moreByKey(More(MoreInput{}, moreFrom, moreTo))
	if len(m) != 0 {
		t.Errorf("lines = %v", m)
	}
}

func TestMoreBusyMinutesTokens(t *testing.T) {
	t.Parallel()
	p := morePull(1, 1, nil)
	p.Seconds[PartWorking] = 7 * 86400 * 2 // two agents all period
	left := 3
	mins := 90.0
	in := MoreInput{Pulls: []Pull{p}, MostAgents: 4, FreeTasksLeft: &left, TestMinutes: &mins,
		Runs: 10, RunsReported: 7, Tiers: []MoreTier{{"Light", "about 80k"}, {"Strong", "about 300k"}}}
	m := moreByKey(More(in, moreFrom, moreTo))
	if l := m[MoreBusy]; l.Value != "2.0 of 4" || l.Of != "on average, of the most agents at once · 3 free tasks left at the end" {
		t.Errorf("busy = %+v", l)
	}
	if l := m[MoreMinutes]; l.Value != "90.0 min" {
		t.Errorf("minutes = %+v", l)
	}
	if l := m[MoreTokens]; l.Unknown || l.Value != "Light about 80k · Strong about 300k" {
		t.Errorf("tokens at 70%% = %+v", l)
	}
	in.RunsReported = 6
	if l := moreByKey(More(in, moreFrom, moreTo))[MoreTokens]; !l.Unknown || !l.SetupButton || l.Of != "only 6 of 10 runs reported usage" {
		t.Errorf("tokens under 70%% = %+v", l)
	}
	in.TestMinutes, in.MostAgents = nil, 0
	m = moreByKey(More(in, moreFrom, moreTo))
	if _, ok := m[MoreMinutes]; ok {
		t.Error("minutes shown though not known")
	}
	if _, ok := m[MoreBusy]; ok {
		t.Error("busy shown without most agents")
	}
}

// Reverts that couldn't be read are "Not known", never 0 (#1646).
func TestMoreUndoneNotKnownWhenUnread(t *testing.T) {
	t.Parallel()
	in := MoreInput{Pulls: []Pull{morePull(1, 1, nil)}, RevertsUnread: true}
	if l := moreByKey(More(in, moreFrom, moreTo))[MoreUndone]; l.Value != "Not known" || !l.Unknown {
		t.Errorf("undone with unread reverts = %+v", l)
	}
}
