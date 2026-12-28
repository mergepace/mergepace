package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/livepage"
	"github.com/mergepace/mergepace/internal/web/livepublic"
)

// reusedNameSite is a live page of acme/app, made two hours ago under the name
// of an older repository whose pull request #42 merged weeks ago and whose #41
// merged this week; its own #42 merged an hour ago.
func reusedNameSite(t *testing.T) (w *webTest, publish func(at time.Time) livepage.View, made time.Time) {
	t.Helper()
	w, _, _ = livePageSite(t, true)
	now := w.App.Now()
	made = now.Add(-2 * time.Hour)
	ev := func(kind string, pr int, at time.Time) events.Event {
		return events.Event{Repo: "acme/app", Kind: kind, PR: pr, At: at, Agent: "octo/builder-1"}
	}
	old := now.Add(-45 * 24 * time.Hour)
	w.App.Why = fakeWhy{evs: []events.Event{
		ev(events.PROpened, 42, old), ev(events.PRMerged, 42, old.Add(time.Hour)),
		ev(events.PROpened, 42, now.Add(-100*time.Minute)), ev(events.CIPassed, 42, now.Add(-80*time.Minute)), ev(events.PRMerged, 42, now.Add(-time.Hour)),
	}}
	for _, e := range []events.Event{ev(events.PRMerged, 41, now.Add(-3*24*time.Hour)), ev(events.PRMerged, 42, now.Add(-time.Hour))} {
		w.App.Events.Add(e)
	}
	d := lineCards()
	d.Merges = []mergeSeen{{PR: 42, At: now.Add(-time.Hour), Title: "Export"}, {PR: 41, At: now.Add(-3 * 24 * time.Hour), Title: "The older one"}}
	return w, func(at time.Time) livepage.View {
		t.Helper()
		publishLive(context.Background(), w.App, "acme/app", at, d)
		b, _, found, err := w.App.live.Store.PageSnap(context.Background(), "acme/app", "live_public")
		var row livepublic.Row
		if err != nil || !found || json.Unmarshal(b, &row) != nil || !row.Public {
			t.Fatalf("no page saved: %v, %v\n%s", found, err, b)
		}
		return row.View
	}, made
}

func ownStepWords(v livepage.View) (out []string) {
	for _, s := range v.Followed.Steps {
		out = append(out, s.Words)
	}
	return out
}

// A repository made again under the same name (#1573): the one change to
// follow, the merges and their count are its own, never the older one's.
func TestLivePageShowsOnlyItsOwnChanges(t *testing.T) {
	t.Parallel()
	w, publish, made := reusedNameSite(t)
	w.App.RepoIDs = &github.RepoIDs{FetchCreated: func(context.Context, string, string) (string, time.Time, error) { return "42", made, nil }}
	v := publish(w.App.Now())
	if want := []string{"An agent opened it", "Its tests passed", "It merged"}; !slices.Equal(ownStepWords(v), want) {
		t.Errorf("steps %q, want %q", ownStepWords(v), want)
	}
	for _, s := range v.Followed.Steps {
		if s.At.Before(made) {
			t.Errorf("%q is from %s, before the repository was made", s.Words, s.At)
		}
	}
	if v.Main.Merges7Days != 1 || len(v.Merges) != 1 || v.Merges[0].Title != "Export" {
		t.Errorf("%d merged this week, %+v", v.Main.Merges7Days, v.Merges)
	}
}

// While it isn't known when the repository was made, the page shows no
// change instead of another one's; what it showed as its own stays.
func TestLivePageWhileItsStartIsNotKnown(t *testing.T) {
	t.Parallel()
	w, publish, made := reusedNameSite(t)
	unknown := &github.RepoIDs{FetchCreated: func(context.Context, string, string) (string, time.Time, error) {
		return "", time.Time{}, errors.New("unreachable")
	}}
	unknown.Set("acme/app", "42") // as a webhook says, without its creation time
	w.App.RepoIDs = unknown
	at := w.App.Now()
	v := publish(at)
	if len(v.Followed.Steps)+len(v.Merges)+v.Main.Merges7Days != 0 {
		t.Fatalf("shows changes that may be another repository's: %+v, %+v, %+v", v.Followed, v.Merges, v.Main)
	}
	if code, _, _ := liveGet(t, w, "/live/acme/app"); code != http.StatusOK {
		t.Errorf("the page itself: %d", code)
	}
	w.App.RepoIDs = createdAt(t, made)
	if v = publish(at.Add(time.Second)); len(v.Followed.Steps) != 3 || v.Main.Merges7Days != 1 {
		t.Fatalf("known now: %+v, %+v", v.Followed, v.Main)
	}
	w.App.RepoIDs = unknown
	if again := publish(at.Add(2 * time.Second)); len(again.Followed.Steps) != 3 || again.Followed.Title != "Export" || len(again.Merges) != 1 || again.Main.Merges7Days != 1 {
		t.Errorf("its own changes went away: %+v, %+v, %+v", again.Followed, again.Merges, again.Main)
	}
}
