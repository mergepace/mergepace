package web

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stuck"
)

// Today's stop line says what is true now and how the stop ends: once main
// is green again it gives the time and never says that tests fail.
func TestStopLineSaysHowItEnds(t *testing.T) {
	t.Parallel()
	_, app, _, _ := signedInMergeSite(t)
	now := time.Date(2026, 12, 22, 22, 40, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	person := mergerule.Default()
	person.StopAfterBreak = mergerule.StopUntilPerson
	for _, c := range []struct {
		name   string
		policy mergerule.Policy
		green  time.Time
		want   string
	}{
		{"green, 17 minutes in", mergerule.Default(), now.Add(-17 * time.Minute),
			"Merging is paused until about 22:53 UTC. Tests failed on main right after #41 merged, and pass again (since 22:23 UTC). Merging starts again by itself if they keep passing."},
		{"green for long, yet not ended", mergerule.Default(), now.Add(-time.Hour),
			"Merging is paused until Mergepace can read main's tests again. They failed right after #41 merged."},
		{"not green", mergerule.Default(), time.Time{},
			"Mergepace stopped merging here: tests started failing on main (since 22:18 UTC) right after #41 merged. Merging starts again by itself once tests have passed on main for 30 minutes."},
		{"until a person, green", person, now.Add(-17 * time.Minute),
			"Mergepace stopped merging here: tests started failing on main (since 22:18 UTC) right after #41 merged. It stays stopped until an admin resumes it."},
	} {
		stop := &settings.MergeStop{PR: 41, Since: now.Add(-22 * time.Minute), GreenSince: c.green}
		l := app.stopLine("acme/app", stop, c.policy)
		if got := l.Before + "#41" + l.After; got != c.want || !l.Rules || l.PR != 41 {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

// The Rules card gives the same end time.
func TestStopCardSaysWhenItEnds(t *testing.T) {
	t.Parallel()
	_, app, _, _ := signedInMergeSite(t)
	now := app.Now()
	green := now.Add(-10 * time.Minute)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.MergeStop = &settings.MergeStop{PR: 41, Since: now.Add(-20 * time.Minute), GreenSince: green}
	}); err != nil {
		t.Fatal(err)
	}
	v := app.stopViewFor("acme/app", mergerule.Default(), true)
	want := "again by itself at about " + sinceText(green.Add(mergerule.BreakGreenFor), now)
	if v == nil || !strings.Contains(v.Ends, want) {
		t.Errorf("Rules says %+v, want %q", v, want)
	}
}

// Each flaky test's row names the test, so several never read the same; one
// with no name keeps the plain title.
func TestFlakyRowsNameTheTest(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "acme/app", Stuck: stuckLines(changeLinks{}, "acme/app", []stuck.Item{
		{Kind: stuck.FlakyTest, Ref: "TestLogin", Why: "why", Copy: "task"},
		{Kind: stuck.FlakyTest, Ref: "test (web-1)", Why: "why", Copy: "task"},
		{Kind: stuck.FlakyTest, Why: "why"},
	})}
	var got []string
	for i, l := range d.Stuck {
		got = append(got, d.stuckRow(i, l).Title)
	}
	if want := "Fix a random test failure: TestLogin|Fix a random test failure: test (web-1)|Fix a random test failure"; strings.Join(got, "|") != want {
		t.Errorf("titles %q, want %q", strings.Join(got, "|"), want)
	}
}
