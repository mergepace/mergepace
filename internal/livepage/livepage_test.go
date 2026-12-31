package livepage

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

// fieldNames lists every JSON field name of a type, recursively.
func fieldNames(t reflect.Type, prefix string, out *[]string) {
	for t.Kind() == reflect.Slice || t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || t.String() == "time.Time" {
		return
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name := strings.Split(f.Tag.Get("json"), ",")[0]
		*out = append(*out, prefix+name)
		fieldNames(f.Type, prefix+name+".", out)
	}
}

func TestViewHasOnlyTheDesignsFields(t *testing.T) {
	t.Parallel()
	var got []string
	fieldNames(reflect.TypeOf(View{}), "", &got)
	want := []string{
		"changes", "changes.title", "changes.place", "changes.words",
		"more_changes",
		"main", "main.passing", "main.words", "main.failing_since", "main.merges_7_days",
		"merges", "merges.title", "merges.url", "merges.at",
		"waiting", "waiting.for", "waiting.count",
		"followed", "followed.title", "followed.steps", "followed.steps.words", "followed.steps.at",
		"quiet", "updated", "behind",
		"week", "week.first_day", "week.last_day", "week.merged", "week.main_green_pct", "week.main_breaks",
		"week.first_time_pct", "week.runs_wasted", "week.runs", "week.events_lost",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("the public view's fields changed; the design must allow a new one first.\ngot  %v\nwant %v", got, want)
	}
}

func TestNoPrivateNameComesOut(t *testing.T) {
	t.Parallel()
	const m = "MARKERWORD"
	f := Facts{TestsPass: true, Updated: t0, FollowedTitle: "t"}
	for i := 0; i < 8; i++ {
		f.Changes = append(f.Changes, Change{Title: "a", Place: "Review", Words: "w",
			Account: m, Agent: m, Connection: m, StartID: m, Machine: m})
	}
	for i := 0; i < 5; i++ {
		f.Merges = append(f.Merges, Merge{Title: "m", URL: "u", At: t0, Account: m})
		f.Followed = append(f.Followed, Step{Words: "s", At: t0, Account: m, Agent: m})
	}
	b, err := json.Marshal(Build(f, t0))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), m) {
		t.Fatalf("a private field came out: %s", b)
	}
}

func TestNeedsYouIsWaitsForAPerson(t *testing.T) {
	t.Parallel()
	v := Build(Facts{Updated: t0, Changes: []Change{{Title: "x", Words: "Needs you: a review"}, {Title: "y", Words: "needs you"}},
		Waiting: []Wait{{For: "Needs you", Count: 2}}}, t0)
	for _, c := range v.Changes {
		if strings.Contains(strings.ToLower(c.Words), "needs you") || !strings.Contains(c.Words, WaitsForPerson) {
			t.Fatalf("words = %q", c.Words)
		}
	}
	if v.Waiting[0].For != WaitsForPerson {
		t.Fatalf("waiting = %q", v.Waiting[0].For)
	}
}

func TestMergepaceIsOnItIsNotShown(t *testing.T) {
	t.Parallel()
	v := Build(Facts{Updated: t0, Changes: []Change{{Words: "Mergepace is on it"}}}, t0)
	if v.Changes[0].Words != "" {
		t.Fatalf("words = %q", v.Changes[0].Words)
	}
}

func TestLimits(t *testing.T) {
	t.Parallel()
	f := Facts{Updated: t0, TestsPass: true}
	for i := 0; i < 10; i++ {
		f.Changes = append(f.Changes, Change{Title: fmt.Sprint(i)})
		f.Merges = append(f.Merges, Merge{Title: fmt.Sprint(i)})
		f.Followed = append(f.Followed, Step{Words: fmt.Sprint(i)})
	}
	v := Build(f, t0)
	if len(v.Changes) != 6 || v.MoreChanges != 4 {
		t.Fatalf("changes %d more %d", len(v.Changes), v.MoreChanges)
	}
	if len(v.Merges) != 3 || len(v.Followed.Steps) != 5 {
		t.Fatalf("merges %d steps %d", len(v.Merges), len(v.Followed.Steps))
	}
	if Build(Facts{Updated: t0, Changes: f.Changes[:6]}, t0).MoreChanges != 0 {
		t.Fatal("six changes need no count")
	}
}

func TestHonestWords(t *testing.T) {
	t.Parallel()
	if v := Build(Facts{Updated: t0, TestsPass: true}, t0); v.Quiet != QuietWords || v.Behind != "" {
		t.Fatalf("quiet view: %+v", v)
	}
	since := t0.Add(-3 * time.Hour)
	v := Build(Facts{Updated: t0, TestsFailSince: since}, t0)
	if v.Main.Passing || v.Main.Words != FailingWords || !v.Main.FailingSince.Equal(since) {
		t.Fatalf("failing main: %+v", v.Main)
	}
	if v := Build(Facts{Updated: t0, TestsPass: true}, t0.Add(BehindAfter+time.Second)); v.Behind != BehindWords {
		t.Fatalf("old page: %q", v.Behind)
	}
	if v := Build(Facts{Updated: t0, TestsPass: true}, t0.Add(BehindAfter)); v.Behind != "" {
		t.Fatalf("exactly an hour is not behind: %q", v.Behind)
	}
	if v := Build(Facts{TestsPass: true}, t0); v.Behind != BehindWords {
		t.Fatal("unknown age must count as behind")
	}
}

func TestWeekShownWithItsBadNumbers(t *testing.T) {
	t.Parallel()
	w := &WeekFacts{First: t0.AddDate(0, 0, -6), Last: t0, Merged: 9, MainGreen: 0.5, MainBreaks: 3, FirstTime: 0.333, RunsWasted: 4, Runs: 10, EventsLost: true}
	got := Build(Facts{Updated: t0, WeekNumbers: w}, t0).Week
	want := WeekView{FirstDay: "2026-12-19", LastDay: "2026-12-25", Merged: 9, MainGreenPct: 50, MainBreaks: 3, FirstTimePct: 33, RunsWasted: 4, Runs: 10, EventsLost: true}
	if got == nil || *got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestWeekLeftOutWithoutNumbers(t *testing.T) {
	t.Parallel()
	v := Build(Facts{Updated: t0}, t0)
	b, _ := json.Marshal(v)
	if v.Week != nil || strings.Contains(string(b), "week") {
		t.Errorf("week shown: %s", b)
	}
}
