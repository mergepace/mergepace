package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
)

// A pause with an "until" ends by itself then, once, with an event.
func TestPauseEndsByItself(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	var mu sync.Mutex
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	if _, err := app.setPause("acme/app", "octo", now.Add(time.Hour), mayPause); err != nil {
		t.Fatal(err)
	}
	if p, _ := app.pauseOf("acme/app"); p == nil {
		t.Fatal("not paused")
	}
	mu.Lock()
	now = now.Add(time.Hour)
	mu.Unlock()
	if p, _ := app.pauseOf("acme/app"); p != nil || app.StartsPaused("acme/app") {
		t.Fatal("still paused after its until")
	}
	waitUntil(t, "the ended pause to be cleared", func() bool { return app.Settings.For("acme/app").Paused == nil })
	app.pauseOf("acme/app")
	// The resumed event is added just after the setting clears.
	waitUntil(t, "the resumed event", func() bool { return len(pauseEvents(app)) >= 2 })
	evs := pauseEvents(app)
	if len(evs) != 2 || evs[1].Kind != eventResumed || evs[1].Agent != "" || eventText(evs[1]) == "" {
		t.Fatalf("events %+v", evs)
	}
}

func TestUntilFrom(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 8, 23, 30, 0, 0, time.UTC) // 18:30 at -300
	for _, c := range []struct {
		choice, date, tz string
		want             string // RFC 3339, "" for none, "bad"
	}{
		{"", "", "", ""},
		{"1h", "", "", "2026-11-09T00:30:00Z"},
		{"tonight", "", "-300", "2026-11-09T03:00:00Z"}, // 22:00 at UTC-5
		{"tonight", "", "", "bad"},                      // 22:00 UTC has passed: never tomorrow's (#1575)
		{"morning", "", "-300", "2026-11-09T14:00:00Z"},
		{"morning", "", "60", "2026-11-09T08:00:00Z"}, // 00:30 on the 9th at UTC+1: this morning, not a day later (#1787)
		{"date", "2026-11-10T09:15", "120", "2026-11-10T07:15:00Z"},
		{"date", "soon", "", "bad"},
		{"later", "", "", "bad"},
		{"1h", "", "abc", "bad"},
		{"1h", "", "5000", "bad"},
	} {
		zone, ok := pickedZone(httptest.NewRequest(http.MethodPost, "/", nil), c.tz)
		var got time.Time
		if ok {
			got, ok = untilFrom(c.choice, c.date, zone, now)
		}
		switch {
		case c.want == "bad":
			if ok {
				t.Errorf("%+v: read as %v", c, got)
			}
		case c.want == "":
			if !ok || !got.IsZero() {
				t.Errorf("%+v: %v %v", c, got, ok)
			}
		default:
			if !ok || got.UTC().Format(time.RFC3339) != c.want {
				t.Errorf("%+v: %v %v, want %s", c, got.UTC(), ok, c.want)
			}
		}
	}
}

// #1687: a pause made with a key made for agents always ends by itself
// within an hour, and another agent key call never changes it; a person's
// key and the server's own key still pause until someone resumes.
func TestPauseAgentKeyEndsWithinAnHour(t *testing.T) {
	t.Parallel()

	app, u, _ := launcherServer(t)
	api := strings.TrimSuffix(u, "/launchers")
	var mu sync.Mutex
	now := time.Now().UTC().Truncate(time.Minute)
	app.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	at := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	_, wc, err := app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleBuilder, "octo", 1, at())
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(wc, at())
	start, sc, err := app.Tokens.MakeStart(wc, "acme/app", "s-00000000a1", at())
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(sc, at())
	resume := func() {
		t.Helper()
		if code, body := call(t, "POST", api+"/resume", sharedToken, `{"repo":"acme/app"}`); code != http.StatusOK {
			t.Fatalf("resume: %d %s", code, body)
		}
	}
	// pauseFor pauses with start and until (zero: none) and checks the
	// pause ends by itself after want, not a minute sooner.
	pauseFor := func(name string, until time.Time, want time.Duration) {
		t.Helper()
		body := `{"repo":"acme/app"}`
		if !until.IsZero() {
			body = `{"repo":"acme/app","until":"` + until.Format(time.RFC3339) + `"}`
		}
		code, got := call(t, "POST", api+"/pause", start, body)
		end := at().Add(want)
		if code != http.StatusOK || !strings.Contains(got, `"paused": true`) ||
			!strings.Contains(got, `"until": "`+end.Format(time.RFC3339)+`"`) ||
			!strings.Contains(got, "Paused until "+whenText(end)+": pauses made by an agent's key end by themselves within an hour.") {
			t.Fatalf("%s: %d %s", name, code, got)
		}
		advance(want - time.Minute)
		if p, _ := app.pauseOf("acme/app"); p == nil {
			t.Fatalf("%s: the pause ended a minute early", name)
		}
		advance(time.Minute)
		if p, _ := app.pauseOf("acme/app"); p != nil || app.StartsPaused("acme/app") {
			t.Fatalf("%s: still paused after %v", name, want)
		}
		resume() // clears the ended pause now, not on a later read
	}
	pauseFor("no until", time.Time{}, time.Hour)
	pauseFor("until in 3 hours", at().Add(3*time.Hour), time.Hour)
	pauseFor("until in 20 minutes", at().Add(20*time.Minute), 20*time.Minute)

	// An "until" in the past is refused with words for an agent's key.
	if code, body := call(t, "POST", api+"/pause", start, `{"repo":"acme/app","until":"2001-01-01T00:00:00Z"}`); code != http.StatusUnprocessableEntity || !strings.Contains(body, "end by themselves within an hour") {
		t.Fatalf("an until in the past: %d %s", code, body)
	}
	if p, _ := app.pauseOf("acme/app"); p != nil {
		t.Fatal("a refused pause paused")
	}

	// A pause in force stays as it is: another call can't make it last
	// longer, nor end it sooner.
	if code, body := call(t, "POST", api+"/pause", start, `{"repo":"acme/app"}`); code != http.StatusOK {
		t.Fatalf("pause: %d %s", code, body)
	}
	first := app.Settings.For("acme/app").Paused.Until
	advance(30 * time.Minute)
	for _, body := range []string{`{"repo":"acme/app"}`, `{"repo":"acme/app","until":"` + at().Add(5*time.Minute).Format(time.RFC3339) + `"}`} {
		if code, got := call(t, "POST", api+"/pause", start, body); code != http.StatusOK || !strings.Contains(got, `"until": "`+first.Format(time.RFC3339)+`"`) {
			t.Fatalf("again with %s: %d %s", body, code, got)
		}
	}
	if p := app.Settings.For("acme/app").Paused; p == nil || !p.Until.Equal(first) {
		t.Fatalf("another agent key call changed the pause: %+v", p)
	}
	resume()
	// A person's paused-forever repository stays so.
	key := agentToken(t, app, "acme/app")
	if code, body := call(t, "POST", api+"/pause", key, `{"repo":"acme/app"}`); code != http.StatusOK || strings.Contains(body, `"until"`) {
		t.Fatalf("a person's key: %d %s", code, body)
	}
	if code, body := call(t, "POST", api+"/pause", start, `{"repo":"acme/app"}`); code != http.StatusOK || strings.Contains(body, `"until"`) {
		t.Fatalf("an agent key on a person's pause: %d %s", code, body)
	}
	advance(48 * time.Hour)
	if p, _ := app.pauseOf("acme/app"); p == nil {
		t.Fatal("a person's key's pause ended by itself")
	}
	resume()
	if code, body := call(t, "POST", api+"/pause", sharedToken, `{"repo":"acme/app"}`); code != http.StatusOK || strings.Contains(body, `"until"`) {
		t.Fatalf("the server's own key: %d %s", code, body)
	}
	advance(48 * time.Hour)
	if p, _ := app.pauseOf("acme/app"); p == nil {
		t.Fatal("the server's own key's pause ended by itself")
	}
	resume()
}
