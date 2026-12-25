package stats

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// Main red after a merge, then green on the same commit: the tests are
// unreliable, the merge broke nothing. It isn't counted, listed or timed as
// a merge that broke main, while main's red time stays; a red that another
// commit ended counts as before.
func TestBreakPassedOnRerunIsNoBreak(t *testing.T) {
	t.Parallel()

	day := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return day.Add(time.Duration(h) * time.Hour) }
	ev := func(h int, kind string, pr int, detail string) Event {
		return Event{Event: events.Event{Repo: "acme/app", At: at(h), Kind: kind, PR: pr, Detail: detail}}
	}
	evs := []Event{
		ev(1, events.MainRed, 7, "aaaaaaaaaaaa"),
		ev(2, events.PRMerged, 8, ""),
		ev(3, events.MainGreen, 0, "aaaaaaaaaaaa"), // the same commit again
		ev(5, events.MainRed, 9, "bbbbbbbbbbbb"),
		ev(9, events.MainGreen, 0, "cccccccccccc"), // the fix
	}
	now := at(12)

	days := AddBreaks(nil, evs, now)
	if len(days) != 1 || days[0].MainBreaks != 1 {
		t.Fatalf("days %+v, want 1 merge that broke main", days)
	}
	if red, after := days[0].MainRedSeconds, days[0].MainRedSecondsAfterMerge; red != 6*3600 || after != 4*3600 {
		t.Errorf("red %v s, after a merge %v s, want 6 h and 4 h", red, after)
	}

	var saved []SavedBreak
	for _, b := range Breaks(evs) {
		if b.Rerun != (b.PR == 7) {
			t.Errorf("#%d: rerun %v", b.PR, b.Rerun)
		}
		saved = append(saved, SavedBreak{Repo: b.Repo, Pull: b.PR, From: b.From, To: b.To})
	}
	if got := BreaksIn(saved, day, now); len(got) != 1 || got[0].Pull != 9 || got[0].Failed != 4*time.Hour {
		t.Errorf("listed %+v, want only #9 for 4 h", got)
	}

	// Still red: counted until the re-run says otherwise.
	if d := AddBreaks(nil, evs[:1], now); d[0].MainBreaks != 1 {
		t.Errorf("while red: %+v", d)
	}
}
