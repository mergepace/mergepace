package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// While the repository's settings can't be read, a call is still news
// (#1193): the claim lasts the length it was last given, never the
// server's, and a claim whose length can't be told is left as it is.
func TestAPICallsAreNewsWhileSettingsUnknown(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	gh := fakeHost(t)
	defer gh.Close()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	// A claim whose length can't be told (no grant, renewal or news time,
	// as an old or damaged saved claim may have) is kept in the file the
	// store opens.
	noLengthExpires := now.Add(time.Hour).UTC().Truncate(time.Second)
	file := filepath.Join(t.TempDir(), "leases.json")
	saved := fmt.Sprintf(`[{"id":"nolength","repo":"acme/app","agent":"builder-1","task":"#8","paths":["y/**"],"granted":"0001-01-01T00:00:00Z","expires":%q,"holder":"shared"}]`, noLengthExpires.Format(time.RFC3339))
	if err := os.WriteFile(file, []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := lease.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: func() time.Time { return now },
		ConfigFor: func(string) (config.Config, error) { return config.Config{}, settings.ErrRepoIDUnknown }}
	app.Now = func() time.Time { return now }
	app.APIToken = "secret"
	srv := serveApp(t, app)

	start := now.Add(-10 * time.Minute)
	own := 45 * time.Minute // not the server's claim length
	if own == app.Router.TTL() {
		t.Fatal("pick a length other than the server's")
	}
	l, _ := store.GrantBy("acme/app", "builder-1", "shared", "#9", []string{"x/**"}, own, start)
	call(t, "GET", srv.URL+"/api/v1/status?repo=acme/app&agent=builder-1", "secret", "")
	got, _ := store.Get(l.ID, now)
	if !got.LastSeen.Equal(now) || got.Expires.Sub(got.LastSeen) != own {
		t.Fatalf("after status: seen %v, lasting %v; want seen now and lasting %v", got.LastSeen, got.Expires.Sub(got.LastSeen), own)
	}
	// The claim with no length is left as it is: never the server's length.
	nl, ok := store.Get("nolength", now)
	if !ok || !nl.LastSeen.IsZero() || !nl.Expires.Equal(noLengthExpires) {
		t.Fatalf("claim with no length after status: found %v, seen %v, expires %v; want it unchanged (expires %v)", ok, nl.LastSeen, nl.Expires, noLengthExpires)
	}
}

// The settings page and the merge rules form show and compare with the
// settings in force for the repository with its current ID: its own when
// the ID matches; the defaults, not marked as its own and with a note, when
// it was replaced; while the ID can't be read, the defaults with why, and a
// save answers 503 and keeps what is saved. "Looser:" on save and on reset
// is worked out against the settings in force (fail closed).
func TestSettingsFormsCheckTheRepoID(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	h := &repoIDHost{}
	withRepoIDs(app, h)
	c := noFollow()
	people, _ := mergerule.Preset("people_only")
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.QuestionLabel, st.ClaimMinutes, st.Host, st.RepoID = &people, "on-hold", 30, app.GitHub.Host(), "42"
	saveWithID(t, app, h, st)
	req := func() *http.Request { return httptest.NewRequest(http.MethodGet, "/r/acme/app/rules", nil) }
	def := app.Settings.Base.Leases.TTLMinutes
	saved := func() settings.Settings { got, _ := app.Settings.Get("acme/app"); return got }

	// ID unknown: the defaults, with why; not the repository's own.
	f := app.formFor(req(), "acme/app")
	if f.Custom || f.Problem != settings.ErrRepoIDUnknown.Error() || f.Settings.ClaimMinutes != def || f.Settings.QuestionLabel != "" {
		t.Fatalf("settings form, ID unknown: custom=%v problem=%q claim=%d question=%q", f.Custom, f.Problem, f.Settings.ClaimMinutes, f.Settings.QuestionLabel)
	}
	mf := app.mergeFormFor(req(), "acme/app", true)
	if mf.Custom || mf.Problem != settings.ErrRepoIDUnknown.Error() || !reflect.DeepEqual(mf.Policy, app.Settings.Base.Merge) {
		t.Fatalf("merge form, ID unknown: custom=%v problem=%q", mf.Custom, mf.Problem)
	}
	// ... and a save answers 503 with Retry-After and saves nothing.
	resp, body := sendForm(t, c, site.URL, goodForm())
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" || !strings.Contains(body, "can&#39;t read this repository&#39;s ID") {
		t.Fatalf("save, ID unknown: %d Retry-After=%q\n%s", resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
	if got := saved(); got.ClaimMinutes != 30 || got.Label != st.Label {
		t.Fatalf("saved while the ID was unknown: %+v", got)
	}
	reset := url.Values{"repo": {"acme/app"}, "action": {"reset"}}
	if resp, _ := sendForm(t, c, site.URL, reset); resp.StatusCode != http.StatusServiceUnavailable || saved().QuestionLabel != "on-hold" {
		t.Fatalf("reset, ID unknown: %d, question label %q", resp.StatusCode, saved().QuestionLabel)
	}

	// Its own ID: its own saved settings and rules.
	h.set("acme/app", "42")
	if f := app.formFor(req(), "acme/app"); !f.Custom || f.Problem != "" || f.Settings.ClaimMinutes != 30 || f.Settings.QuestionLabel != "on-hold" {
		t.Fatalf("settings form, own: custom=%v problem=%q claim=%d", f.Custom, f.Problem, f.Settings.ClaimMinutes)
	}
	if mf := app.mergeFormFor(req(), "acme/app", true); !mf.Custom || mf.Problem != "" || !reflect.DeepEqual(mf.Policy, people) {
		t.Fatalf("merge form, own: custom=%v problem=%q", mf.Custom, mf.Problem)
	}

	// Replaced: the defaults, not marked as its own, with the note.
	h.set("acme/app", "43")
	f = app.formFor(req(), "acme/app")
	if f.Custom || !strings.HasPrefix(f.Problem, settings.ErrReplaced.Error()) || f.Settings.ClaimMinutes != def || f.Settings.QuestionLabel != "" {
		t.Fatalf("settings form, replaced: custom=%v problem=%q claim=%d question=%q", f.Custom, f.Problem, f.Settings.ClaimMinutes, f.Settings.QuestionLabel)
	}
	if mf := app.mergeFormFor(req(), "acme/app", true); mf.Custom || mf.Problem != "" || !reflect.DeepEqual(mf.Policy, app.Settings.Base.Merge) {
		t.Fatalf("merge form, replaced: custom=%v problem=%q; want the defaults, not its own", mf.Custom, mf.Problem)
	}
	// Save: compared with the defaults in force, not the old "on-hold"
	// saved under the name. Keeping "on-hold" renames the label in force
	// (looser), so nothing is saved until confirmed.
	form := goodForm()
	form.Set("question_label", "on-hold")
	resp, body = sendForm(t, c, site.URL, form)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Looser: the question label was &#34;needs-answer&#34;, now &#34;on-hold&#34;") {
		t.Fatalf("save, replaced: %d; want the Looser line against the defaults\n%s", resp.StatusCode, body)
	}
	if got := saved(); got.ClaimMinutes != 30 {
		t.Fatalf("saved before confirming: claim %d", got.ClaimMinutes)
	}
	// Reset: the old "on-hold" isn't in force, so going back to the
	// server's label loosens nothing: reset at once.
	if resp, body := sendForm(t, c, site.URL, reset); resp.StatusCode != http.StatusSeeOther || strings.Contains(body, "Looser:") {
		t.Fatalf("reset, replaced: %d\n%s", resp.StatusCode, body)
	}
	// The defaults stay in force; the old repository's settings under the
	// name aren't its own, so the reset leaves them as they are.
	if f := app.formFor(req(), "acme/app"); f.Custom || f.Settings.QuestionLabel != "" || f.Settings.ClaimMinutes != def {
		t.Fatalf("after reset: custom=%v question %q claim %d; want the defaults", f.Custom, f.Settings.QuestionLabel, f.Settings.ClaimMinutes)
	}
	if got := saved(); got.RepoID != "42" || got.QuestionLabel != "on-hold" {
		t.Fatalf("after reset: the old repository's settings changed: ID %q question %q", got.RepoID, got.QuestionLabel)
	}
}

// Settings saved before repository IDs were kept (settings.ErrNoRepoID)
// are what a save changes, so both forms show them (not the defaults,
// which may be looser) with why they aren't in force, "Looser:" is worked
// out against them, and the save records the ID.
func TestSettingsFormsBeforeTheRepoIDIsFilledIn(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	h := &repoIDHost{}
	withRepoIDs(app, h)
	c := noFollow()
	people, _ := mergerule.Preset("people_only")
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.QuestionLabel, st.ClaimMinutes = &people, "on-hold", 30
	// Saved before repository IDs were kept: no ID recorded.
	app.Settings.CurrentID = nil
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	app.Settings.CurrentID = app.CurrentRepoID
	h.set("acme/app", "42")
	req := func() *http.Request { return httptest.NewRequest(http.MethodGet, "/r/acme/app/rules", nil) }
	saved := func() settings.Settings { got, _ := app.Settings.Get("acme/app"); return got }

	f := app.formFor(req(), "acme/app")
	if !f.Custom || f.Problem != settings.ErrNoRepoID.Error() || f.Settings.ClaimMinutes != 30 || f.Settings.QuestionLabel != "on-hold" {
		t.Fatalf("settings form: custom=%v problem=%q claim=%d question=%q; want the saved ones, with why", f.Custom, f.Problem, f.Settings.ClaimMinutes, f.Settings.QuestionLabel)
	}
	mf := app.mergeFormFor(req(), "acme/app", true)
	if !mf.Custom || mf.Problem != settings.ErrNoRepoID.Error() || !reflect.DeepEqual(mf.Policy, people) {
		t.Fatalf("merge form: custom=%v problem=%q policy=%+v; want the saved rules, with why", mf.Custom, mf.Problem, mf.Policy)
	}
	// They still decide nothing until the ID is recorded.
	if _, err := app.policyChecked(context.Background(), "acme/app"); !errors.Is(err, settings.ErrNoRepoID) {
		t.Fatalf("policy before the ID is filled in: %v", err)
	}

	// Save: dropping the saved "on-hold" label is looser, so it asks first.
	form := goodForm()
	resp, body := sendForm(t, c, site.URL, form)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Looser: the question label was &#34;on-hold&#34;") {
		t.Fatalf("save: %d; want the Looser line against the saved settings\n%s", resp.StatusCode, body)
	}
	if got := saved(); got.ClaimMinutes != 30 || got.RepoID != "" {
		t.Fatalf("saved before confirming: claim %d, ID %q", got.ClaimMinutes, got.RepoID)
	}
	form.Set("confirm", looserKey(questionLooserLines("on-hold", app.Settings.Base.Tasks.QuestionLabel)))
	if resp, body := sendForm(t, c, site.URL, form); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("confirmed save: %d\n%s", resp.StatusCode, body)
	}
	got := saved()
	if got.ClaimMinutes != 45 || got.RepoID != "42" || got.Merge == nil || !reflect.DeepEqual(*got.Merge, people) {
		t.Fatalf("after save: claim %d, ID %q, rules %+v; want the ID recorded and the rules kept", got.ClaimMinutes, got.RepoID, got.Merge)
	}
	if p, err := app.policyChecked(context.Background(), "acme/app"); err != nil || !reflect.DeepEqual(p, people) {
		t.Fatalf("policy after save: %v %+v", err, p)
	}
}
