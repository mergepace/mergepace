package web

import (
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/settings"
)

// awaySite is a signed-in site where octo is permission perm on acme/app.
func awaySite(t *testing.T, perm string) (site string, app *Server, c *http.Client, setPerm func(string)) {
	t.Helper()
	srv, app, h, c := signedInMergeSite(t)
	setPerm = func(p string) {
		h.mu.Lock()
		h.octo = p
		h.mu.Unlock()
		forgetPerms(app)
	}
	setPerm(perm)
	return srv.URL, app, c, setPerm
}

func awaySaved(app *Server) settings.Settings {
	st, _ := app.Settings.Get("acme/app")
	return st
}

// An admin sets away mode in one sheet with the date a week ahead already
// filled in; people who aren't admins don't see it and can't post it.
func TestAwaySheetForAdminsOnly(t *testing.T) {
	t.Parallel()

	site, app, c, setPerm := awaySite(t, "admin")
	_, b := get(t, c, site+"/r/acme/app/today?away=1")
	week := app.Now().UTC().AddDate(0, 0, 7).Format(awayDay)
	for _, want := range []string{">Go away</h2>", `name="date" value="` + week + `"`, `name="pause"`, `name="merge"`, `class="primary">Go away<`} {
		if !strings.Contains(b, want) {
			t.Fatalf("admin's page lacks %q:\n%s", want, b)
		}
	}

	// Both controls sit in one group on Today, Pause first; the other
	// tabs leave them out (docs/design/app: Today and Settings).
	if _, rb := get(t, c, site+"/r/acme/app/rules"); strings.Contains(rb, `id="away-open"`) {
		t.Fatal("Rules shows the Go away link")
	}
	for _, path := range []string{"/today"} {
		_, pb := get(t, c, site+"/r/acme/app"+path)
		grp := pb[strings.Index(pb, `class="head-folds"`):]
		pause, away := strings.Index(grp, `id="pause-block"`), strings.Index(grp, ">Go away</a>")
		if pause < 0 || away < pause {
			t.Fatalf("%s: Pause and Go away aren't one group in that order:\n%.600s", path, grp)
		}
	}

	setPerm("write")
	_, b = get(t, c, site+"/r/acme/app/rules")
	if strings.Contains(b, `id="away-open"`) || strings.Contains(b, `id="pause-open"`) {
		t.Fatal("someone without admin access sees Go away or Pause")
	}
	if st, b := postPage(t, c, site, "/r/acme/app/away", url.Values{"date": {week}}); st != http.StatusForbidden || !strings.Contains(b, "Only the repository's admins") {
		t.Fatalf("write access posts away: %d %q; want 403 saying only admins", st, b)
	}
	if awaySaved(app).Away != nil {
		t.Fatal("a refused post set away mode")
	}
}

// The notice shows on every page while away mode is on, to anyone; "I'm
// back" (admins) ends it and loosens nothing; a date past 60 days or none
// is refused in words.
func TestAwayNoticeAndImBack(t *testing.T) {
	t.Parallel()

	site, app, c, setPerm := awaySite(t, "admin")
	for _, bad := range []string{"", "tomorrow", app.Now().UTC().AddDate(0, 0, -1).Format(awayDay), app.Now().UTC().AddDate(0, 0, 61).Format(awayDay)} {
		if st, _ := postPage(t, c, site, "/r/acme/app/away", url.Values{"date": {bad}}); st != http.StatusUnprocessableEntity || awaySaved(app).Away != nil {
			t.Fatalf("date %q: %d, away %+v; want refused", bad, st, awaySaved(app).Away)
		}
	}
	day := app.Now().UTC().AddDate(0, 0, 7)
	if st, _ := postPage(t, c, site, "/r/acme/app/away", url.Values{"date": {day.Format(awayDay)}}); st != http.StatusSeeOther {
		t.Fatalf("save: %d, want a redirect", st)
	}
	st := awaySaved(app)
	if st.AwayOn(app.Now()) == nil || st.Paused != nil || st.ModeNow() != settings.ModeFull {
		t.Fatalf("saved %+v; want away on and nothing stricter", st)
	}
	// One audit event, after the save; the refused dates added none (#5085).
	if got := kindEvents(app, events.AwayStarted); len(got) != 1 || got[0].Agent != "octo" || got[0].Detail != "until "+st.Away.Until.UTC().Format(time.RFC3339) {
		t.Fatalf("away events: %+v", got)
	}
	want := "Away until " + day.Format("Mon Jan 2") + ". Only urgent alerts are sent."
	for _, path := range []string{"/r/acme/app/today", "/r/acme/app/merging", "/r/acme/app/agents"} {
		if _, b := get(t, c, site+path); !strings.Contains(b, want) || !strings.Contains(b, "I'm back") || strings.Contains(b, `id="away-open"`) {
			t.Fatalf("%s while away: want the notice with I'm back and no sheet", path)
		}
	}
	setPerm("write")
	_, b := get(t, c, site+"/r/acme/app/merging")
	if !strings.Contains(b, want) || strings.Contains(b, "I'm back") {
		t.Fatal("someone without admin access: want the notice and no I'm back")
	}
	if st, _ := postPage(t, c, site, "/r/acme/app/away/end", url.Values{}); st != http.StatusForbidden || awaySaved(app).AwayOn(app.Now()) == nil {
		t.Fatalf("write access ends away mode: %d", st)
	}

	if n := len(kindEvents(app, events.AwayEnded)); n != 0 {
		t.Fatalf("a refused end added %d events", n)
	}
	setPerm("admin")
	if st, _ := postPage(t, c, site, "/r/acme/app/away/end", url.Values{}); st != http.StatusSeeOther {
		t.Fatalf("I'm back: %d", st)
	}
	if got := kindEvents(app, events.AwayEnded); len(got) != 1 || got[0].Agent != "octo" {
		t.Fatalf("I'm back events: %+v", got)
	}
	// Pressed again with nothing on: nothing ended, so nothing recorded.
	postPage(t, c, site, "/r/acme/app/away/end", url.Values{})
	if n := len(kindEvents(app, events.AwayEnded)); n != 1 {
		t.Fatalf("a second I'm back added an event: %d", n)
	}
	if awaySaved(app).AwayOn(app.Now()) != nil {
		t.Fatal("away mode still on after I'm back")
	}
	if _, b := get(t, c, site+"/r/acme/app/today"); strings.Contains(b, "Away until") || !strings.Contains(b, `id="away-open"`) {
		t.Fatal("after I'm back: want no notice and the sheet again")
	}
}

// Away mode's two choices stay when it ends; the way back lists what gets
// looser first and loosens only when an admin presses the yes button.
func TestAwayWayBackLoosensOnUseIt(t *testing.T) {
	t.Parallel()

	site, app, c, setPerm := awaySite(t, "admin")
	day := app.Now().UTC().AddDate(0, 0, 3).Format(awayDay)
	if st, _ := postPage(t, c, site, "/r/acme/app/away", url.Values{"date": {day}, "pause": {"1"}, "merge": {"1"}}); st != http.StatusSeeOther {
		t.Fatalf("save: %d", st)
	}
	if st := awaySaved(app); !st.Paused.On(app.Now()) || st.ModeNow() != settings.ModeHandOut {
		t.Fatalf("saved %+v; want paused and Hand out work", st)
	}
	if st, _ := postPage(t, c, site, "/r/acme/app/away/end", url.Values{}); st != http.StatusSeeOther {
		t.Fatalf("I'm back: %d", st)
	}
	if st := awaySaved(app); !st.Paused.On(app.Now()) || st.ModeNow() != settings.ModeHandOut {
		t.Fatalf("after I'm back %+v; want both still stricter", st)
	}
	_, b := get(t, c, site+"/r/acme/app/today")
	for _, want := range []string{`id="away-back"`, "Looser: merging and starting agents come back.", "Looser: Mergepace merges the pull requests your rules allow", `action="/r/acme/app/away/use"`, ">Go back to before<"} {
		if !strings.Contains(b, want) {
			t.Fatalf("way back lacks %q", want)
		}
	}

	setPerm("write")
	if _, b := get(t, c, site+"/r/acme/app/rules"); strings.Contains(b, "away-back") {
		t.Fatal("someone without admin access sees the way back")
	}
	if st, _ := postPage(t, c, site, "/r/acme/app/away/use", url.Values{}); st != http.StatusForbidden || !awaySaved(app).Paused.On(app.Now()) {
		t.Fatalf("write access presses the yes button: %d", st)
	}

	setPerm("admin")
	if st, _ := postPage(t, c, site, "/r/acme/app/away/use", url.Values{}); st != http.StatusSeeOther {
		t.Fatalf("the yes button: %d", st)
	}
	st := awaySaved(app)
	if st.Paused != nil || st.ModeNow() != settings.ModeFull {
		t.Fatalf("after the yes button %+v; want resumed and Full", st)
	}
	if _, b := get(t, c, site+"/r/acme/app/rules"); strings.Contains(b, "away-back") {
		t.Fatal("the way back still shows after the yes button")
	}
	if got := awaySaved(app).AwayLooser(app.Now()); len(got) != 0 {
		t.Fatalf("AwayLooser after the yes button: %v; want none", got)
	}
}

// The end of the day picked is the end of that day on the clock of the
// person who left, also when the clocks change between now and then.
func TestAwayUntilIsTheEndOfTheirDay(t *testing.T) {
	t.Parallel()

	toronto, err := time.LoadLocation("America/Toronto")
	if err != nil {
		t.Skip("no zone data")
	}
	now := time.Date(2027, 3, 10, 15, 0, 0, 0, time.UTC) // before the clocks go forward on 14 March
	for _, c := range []struct {
		day  string
		zone *time.Location
		want time.Time
	}{
		{"2027-03-12", toronto, time.Date(2027, 3, 13, 4, 59, 0, 0, time.UTC)},   // UTC-5
		{"2027-03-20", toronto, time.Date(2027, 3, 21, 3, 59, 0, 0, time.UTC)},   // UTC-4 by then
		{"2027-03-20", time.UTC, time.Date(2027, 3, 20, 23, 59, 0, 0, time.UTC)}, // no zone: universal time
		{"2027-03-20", time.FixedZone("", 10*3600), time.Date(2027, 3, 20, 13, 59, 0, 0, time.UTC)},
	} {
		got, ok := awayUntil(c.day, c.zone, now)
		if !ok || !got.Equal(c.want) {
			t.Errorf("awayUntil(%s, %v) = %v, %v; want %v", c.day, c.zone, got, ok, c.want)
		}
	}
	// The last day allowed is cut to the latest moment allowed.
	if got, _ := awayUntil(now.Add(settings.MaxAwayFor).Format(awayDay), time.UTC, now); !got.Equal(now.Add(settings.MaxAwayFor)) {
		t.Errorf("last day = %v", got)
	}
}

// Saving from a zone keeps it, says the day on that clock, pauses until
// that day (not until somebody resumes) and the pause ends by itself.
func TestAwayKeepsZoneAndPausesUntilTheDay(t *testing.T) {
	t.Parallel()

	site, app, c, _ := awaySite(t, "admin")
	day := app.Now().UTC().AddDate(0, 0, 3).Format(awayDay)
	if st, _ := postPage(t, c, site, "/r/acme/app/away", url.Values{"date": {day}, "pause": {"1"}, "tz": {"-300"}}); st != http.StatusSeeOther {
		t.Fatalf("save: %d", st)
	}
	st := awaySaved(app)
	end := st.Away.Ends()
	if st.Away.Zone != "UTC-05:00" || end.UTC().Format("15:04") != "04:59" || end.Format(time.DateOnly) != app.Now().UTC().AddDate(0, 0, 4).Format(time.DateOnly) {
		t.Fatalf("away %+v ends %v; want the end of %s at UTC-05:00", st.Away, end, day)
	}
	if !st.Paused.On(app.Now()) || !st.Paused.Until.Equal(end) {
		t.Fatalf("pause %+v; want paused until %v", st.Paused, end)
	}
	if st.PausedAt(end) != nil {
		t.Fatal("the pause outlived the day")
	}
	_, b := get(t, c, site+"/r/acme/app/today")
	if !strings.Contains(b, "Away until "+end.In(st.Away.Location()).Format("Mon Jan 2")) {
		t.Fatalf("the notice doesn't name the day on their clock:\n%.800s", b)
	}
}

// The form says what the choice does and what stays, and the date it sends
// comes with the browser's zone.
func TestAwayFormWords(t *testing.T) {
	t.Parallel()

	site, _, c, _ := awaySite(t, "admin")
	_, b := get(t, c, site+"/r/acme/app/today?away=1")
	for _, want := range []string{"Pause everything while I&#39;m away: nothing starts or merges until you&#39;re back.", "These stay on until you press Go back to before.", `name="tz"`} {
		if !strings.Contains(b, want) && !strings.Contains(strings.ReplaceAll(b, "&#39;", "'"), strings.ReplaceAll(want, "&#39;", "'")) {
			t.Errorf("the form lacks %q", want)
		}
	}
}

// After every press in Go away's panel the page behind shows Pause, Resume
// and the away lines as they are now, without a reload.
func TestAwayPressesRefreshThePageBehind(t *testing.T) {
	t.Parallel()

	p := newPanelSite(t)
	press := func(at string, form url.Values) string {
		t.Helper()
		form.Set("panel", "/r/acme/app/panel/away")
		req, _ := http.NewRequest(http.MethodPost, p.srv.URL+"/r/acme/app/away"+at, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", p.srv.URL)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", "panel")
		req.Header.Set("HX-Current-URL", p.srv.URL+"/r/acme/app/today?open=away")
		resp, err := p.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return html.UnescapeString(string(b))
	}
	day := p.app.Now().UTC().AddDate(0, 0, 3).Format(awayDay)
	wantIn(t, "away", press("", url.Values{"date": {day}, "pause": {"1"}, "merge": {"1"}}), `id="pause-block" hx-swap-oob="true"`, "Resume", ">I'm back<")
	wantIn(t, "back", press("/end", url.Values{}), "What you ticked before you left is still on:", "Resume", ">Go back to before<")
	wantIn(t, "the yes button", press("/use", url.Values{}), `id="pause-open"`, `id="away-open"`)
}
