package web

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/settings"
)

// #4367: while acme/app is away, the watcher delivers only the urgent
// alerts (main red here) and holds the rest (a followed pull request closed
// without merging, and away mode's own pause, a hold a person chose). Once
// away mode ends with its choices still on, the admin gets one "You're
// back. Looser: …", once across two server copies, and nothing loosens.
func TestWatcherAway(t *testing.T) {
	t.Parallel()
	_, app, _, st := notifySite(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	app.Now = func() time.Time { return now }
	if err := st.SeeRepo(ctx, notify.Viewer{Person: 1, Login: "octo", Repo: "acme/app", Access: "admin", Seen: now.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddFollow(ctx, notify.Follow{Person: 1, Login: "octo", Repo: "acme/app", PR: 42, Since: now.Add(-time.Hour), Ends: now.Add(notify.FollowFor)}, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	until := now.Add(24 * time.Hour)
	if _, _, err := app.Settings.Update("acme/app", func(s *settings.Settings) {
		if err := settings.SetAway(s, "octo", until, settings.AwayChoices{PauseNewWork: true, OnlyPeopleMerge: true}, now); err != nil {
			t.Error(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	w := newNotifyWatch(now)
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PausedEverything, Agent: "octo", Detail: "until a person resumes", At: now.Add(time.Second)})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRClosed, PR: 42, At: now.Add(2 * time.Second)})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainRed, Detail: "c1", At: now.Add(3 * time.Second)})
	now = now.Add(time.Minute)
	app.notifyTick(ctx, w)
	items, _ := st.Items(ctx, 1, time.Time{}, 10)
	if len(items) != 1 || items[0].Kind != notify.KindMainRed {
		t.Fatalf("while away: %+v, want main red only", items)
	}

	// Away mode ends by its date: the next look gives "You're back", and
	// another server copy's look adds nothing.
	now = until.Add(time.Minute)
	app.notifyTick(ctx, newNotifyWatch(now))
	app.heldSent = heldSent{} // a second server copy remembers nothing
	app.notifyTick(ctx, newNotifyWatch(now))
	items, _ = st.Items(ctx, 1, time.Time{}, 10)
	back := 0
	for _, it := range items {
		if it.Kind == notify.KindAwayBack {
			back++
			if it.Text != "Welcome back. Away mode in acme/app is over. Choose what resumes." {
				t.Errorf("text %q", it.Text)
			}
		}
	}
	if back != 1 {
		t.Fatalf("You're back notices: %d, want 1: %+v", back, items)
	}
	got, _ := app.Settings.Get("acme/app")
	// Its pause ended by itself on the day picked; the mode stays.
	if got.Paused.On(now) || got.ModeNow() != settings.ModeHandOut {
		t.Errorf("pause %+v, mode %s: want the pause over and the mode kept", got.Paused, got.ModeNow())
	}
}

// The "You're back" row's button opens the repository's page, where the
// "Looser:" question waits for the yes button (away.go).
func TestNoteRowsAwayBackButton(t *testing.T) {
	t.Parallel()

	rows := noteRows([]notify.Item{{Repo: "acme/app", Kind: notify.KindAwayBack, Text: "You're back. Looser: resume new work."}}, nil, time.Now())
	if len(rows) != 1 || rows[0].Home != "/r/acme/app#away-back" || rows[0].Label != "See what gets looser" {
		t.Fatalf("rows %+v; want the button to the Looser question on the repository's page", rows)
	}
	ui := noteUIRows(rows)
	if ui[0].Action == nil || ui[0].Action.Href != "/r/acme/app#away-back" {
		t.Fatalf("action %+v", ui[0].Action)
	}
}
