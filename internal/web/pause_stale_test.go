package web

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/quiethours"
)

// staleSite is a site where octo is an admin, with post answering as a page
// press (htmx, or a panel's with panel set) and its body.
func staleSite(t *testing.T) (app *Server, post func(path string, v url.Values, panel bool) (int, http.Header, string)) {
	t.Helper()
	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	return app, func(path string, v url.Values, panel bool) (int, http.Header, string) {
		t.Helper()
		if panel {
			v.Set("panel", "/r/acme/app/panel/pause")
		}
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/"+path, strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Current-URL", srv.URL+"/r/acme/app/today")
		if panel {
			req.Header.Set("HX-Target", "panel")
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(b)
	}
}

// A tab that was opened before the pause ended can't pause again: nothing is
// saved, and it asks, with the button that pauses again (#1787).
func TestStaleTabCannotPauseAgain(t *testing.T) {
	t.Parallel()
	app, post := staleSite(t)
	if code, _, _ := post("pause", url.Values{"until": {"1h"}, "was": {""}}, false); code != http.StatusOK {
		t.Fatalf("pause: %d", code)
	}
	was := pauseWas(app.Settings.For("acme/app").Paused)
	if code, _, _ := post("resume", url.Values{}, false); code != http.StatusOK || app.Settings.For("acme/app").Paused != nil {
		t.Fatalf("resume: %d", code)
	}
	// "Change when it ends" in the first tab, which still holds the pause.
	code, _, body := post("pause", url.Values{"until": {"1h"}, "was": {was}}, false)
	if code != http.StatusOK || app.Settings.For("acme/app").Paused != nil {
		t.Fatalf("a stale change paused again: %d", code)
	}
	wantIn(t, "ended", body, "Nothing was changed: the pause already ended. Pause again?", ">Pause again</button>", `name="was" value=""`)
	// The button pauses again, asked by a person.
	if code, _, _ := post("pause", url.Values{"until": {"1h"}, "was": {""}}, false); code != http.StatusOK || app.Settings.For("acme/app").Paused == nil {
		t.Fatalf("pause again: %d", code)
	}
}

// Another tab that still says "Pause" can't shorten or move a colleague's
// pause: it asks, and the yes names the pause in force (#1787).
func TestStaleTabCannotMoveAPause(t *testing.T) {
	t.Parallel()
	app, post := staleSite(t)
	now := app.Now()
	if _, err := app.setPause("acme/app", "colleague", now.Add(10*time.Hour), mayPause); err != nil {
		t.Fatal(err)
	}
	before := app.Settings.For("acme/app").Paused
	code, _, body := post("pause", url.Values{"until": {"1h"}, "was": {""}}, false)
	got := app.Settings.For("acme/app").Paused
	if code != http.StatusOK || got == nil || !got.Until.Equal(before.Until) {
		t.Fatalf("a stale tab moved the pause: %d %+v", code, got)
	}
	wantIn(t, "asked", body, "Already paused until ", "by colleague. End it at ", " instead?", `name="was" value="`+pauseWas(before)+`"`)
	// The same in the panel: the question and its yes, nothing saved.
	_, head, body := post("pause", url.Values{"until": {"1h"}, "was": {""}}, true)
	wantIn(t, "panel", body, "Already paused until ", "by colleague. End it at ", `data-panel="pause"`, `name="was" value="`+pauseWas(before)+`"`)
	if head.Get(pauseAskFields) != "" || !app.Settings.For("acme/app").Paused.Until.Equal(before.Until) {
		t.Fatalf("panel: header %q, saved %+v", head.Get(pauseAskFields), app.Settings.For("acme/app").Paused)
	}
	// Yes: the form now names the pause in force, so the end moves.
	if code, _, _ := post("pause", url.Values{"until": {"1h"}, "was": {pauseWas(before)}}, false); code != http.StatusOK || !app.Settings.For("acme/app").Paused.Until.Before(before.Until) {
		t.Fatalf("yes: %d %+v", code, app.Settings.For("acme/app").Paused)
	}
}

// Choices of a morning or 22:00 are worked out on the day in the person's zone,
// also on the nights the clocks change, and a time that has passed is refused
// in plain words (#1787).
func TestPauseEndsAcrossClockChanges(t *testing.T) {
	t.Parallel()
	zone, ok := quiethours.ZoneNamed("America/Toronto")
	if !ok {
		t.Fatal("no such zone")
	}
	// The clocks go back at 2:00 on Sun Nov 1, 2026.
	for _, c := range []struct {
		name, choice string
		now          time.Time
		want         time.Time
	}{
		{"morning, the night before", untilMorning, time.Date(2026, 10, 31, 23, 0, 0, 0, zone), time.Date(2026, 11, 1, 14, 0, 0, 0, time.UTC)},
		{"morning, after midnight", untilMorning, time.Date(2026, 11, 1, 0, 30, 0, 0, zone), time.Date(2026, 11, 1, 14, 0, 0, 0, time.UTC)},
		{"morning, after 9:00", untilMorning, time.Date(2026, 11, 1, 10, 0, 0, 0, zone), time.Date(2026, 11, 2, 14, 0, 0, 0, time.UTC)},
		{"22:00 the night before", untilTonight, time.Date(2026, 10, 31, 20, 0, 0, 0, zone), time.Date(2026, 11, 1, 2, 0, 0, 0, time.UTC)},
	} {
		got, ok := untilFrom(c.choice, "", zone, c.now)
		if !ok || !got.Equal(c.want) {
			t.Errorf("%s: %v %v, want %v", c.name, got.UTC(), ok, c.want)
		}
	}
	// A spring night: 9:00 the next morning is 13:00 UTC once the clocks are forward.
	if got, _ := untilFrom(untilMorning, "", zone, time.Date(2026, 3, 7, 23, 0, 0, 0, zone)); !got.Equal(time.Date(2026, 3, 8, 13, 0, 0, 0, time.UTC)) {
		t.Errorf("spring: %v", got.UTC())
	}
}

func TestPausePastTimeSaysSo(t *testing.T) {
	t.Parallel()
	app, post := staleSite(t)
	_, _, body := post("pause", url.Values{"until": {"date"}, "date": {"2001-01-01T09:00"}, "was": {""}}, false)
	wantIn(t, "past", body, "Pick a time in the future.")
	if app.Settings.For("acme/app").Paused != nil {
		t.Fatal("a past time paused")
	}
}
