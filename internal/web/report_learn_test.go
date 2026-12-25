package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/learn/runner"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// trialLogLevels is the apply site's levels store that also keeps saved
// trials, as the database does (store.DB.TrialResults, FinishTrial).
type trialLogLevels struct {
	*historyLevels
	mu   sync.Mutex
	list []store.TrialResult // newest first
}

func (l *trialLogLevels) TrialResults(_ context.Context, _ string, limit int) ([]store.TrialResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]store.TrialResult(nil), l.list[:min(limit, len(l.list))]...), nil
}

func (l *trialLogLevels) FinishTrial(_ context.Context, id int64, state string, why learn.Why, now time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.list {
		if l.list[i].ID == id {
			if l.list[i].State == "kept" {
				l.list[i].Undone = now
			} else {
				l.list[i].Why, l.list[i].Finished = why, now
			}
			l.list[i].State = state
		}
	}
	return nil
}

func (l *trialLogLevels) state(id int64) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, t := range l.list {
		if t.ID == id {
			return t.State
		}
	}
	return ""
}

func learnedTrial(id int64, state string, why learn.Why, at time.Time) store.TrialResult {
	return store.TrialResult{Trial: learn.Trial{ID: id, Repo: "acme/app", State: state, Setting: config.TrialReviewParallel,
		Old: json.RawMessage("2"), New: json.RawMessage("3"), Started: at.AddDate(0, 0, -3), Ends: at.AddDate(0, 0, 11)},
		Why: why, Finished: at}
}

// hostDown answers every code host call with an error.
type hostDown struct{}

func (hostDown) RoundTrip(*http.Request) (*http.Response, error) { return nil, http.ErrHandlerTimeout }

func learnedSite(t *testing.T, list ...store.TrialResult) (*applySite, *trialLogLevels) {
	t.Helper()
	x, _ := newLearnSite(t)
	// The rest of the Report may read the code host; its answer is "down", so
	// what shows here can only come from saved rows.
	x.app.GitHub.HTTP = &http.Client{Transport: hostDown{}}
	tl := &trialLogLevels{historyLevels: x.hl, list: list}
	x.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return tl })
	return x, tl
}

func learnedGet(t *testing.T, site, query string) string {
	t.Helper()
	resp, err := http.Get(site + "/r/acme/app/report" + query)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func learnedPost(t *testing.T, site, what string, id int64) (int, string) {
	t.Helper()
	v := url.Values{"id": {strconv.FormatInt(id, 10)}, "days": {"14"}}
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/report/learn/"+what, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	resp, err := noFollowT(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// Nothing learned yet, and try not picked, each say one sentence with what
// to do next; the page reads saved rows only (no code host call).
func TestReportLearnedEmpty(t *testing.T) {
	t.Parallel()
	x, _ := learnedSite(t)
	if body := learnedGet(t, x.site.URL, ""); !strings.Contains(body, "What Mergepace learned") || !strings.Contains(body, "Nothing learned yet.") {
		t.Fatalf("with try picked: %s", body)
	}
	x, _ = learnedSite(t)
	x.app.Config.Suggestions.Apply = config.SuggestionsAsk
	x.app.Settings.Base = x.app.Config
	if body := learnedGet(t, x.site.URL, ""); !strings.Contains(body, "isn&#39;t trying changes") {
		t.Fatalf("without try: %s", body)
	}
}

// Each kind has its sentence, newest first, at most 10 with Show more, and
// Stop and Undo only where they fit.
func TestReportLearnedRows(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	var list []store.TrialResult
	list = append(list, learnedTrial(1, "trying", learn.Why{}, at))
	list = append(list, learnedTrial(2, "kept", learn.Why{NewValue: 18 * 60, OldValue: 41 * 60}, at))
	list = append(list, learnedTrial(3, "dropped", learn.Why{Code: "not_enough_days", Pairs: 4}, at))
	for i := int64(4); i <= 12; i++ {
		list = append(list, learnedTrial(i, "dropped", learn.Why{Code: "luck"}, at))
	}
	x, _ := learnedSite(t, list...)
	body := learnedGet(t, x.site.URL, "")
	for _, want := range []string{"Reviewers at once: 2 or 3.", "3 reviewers at once instead of 2.", "18 min on the days it was on, 41 min on the others.", "It needed 2 more.", "Not tried again before", ">Stop<", ">Undo<", "Show more"} {
		if !strings.Contains(body, want) {
			t.Errorf("lacks %q", want)
		}
	}
	if strings.Count(body, "Not tried again before") != 8 || strings.Contains(body, "learn/stop\" ") && strings.Count(body, "report/learn/stop") != 1 {
		t.Errorf("not 10 lines, or more than one Stop")
	}
	if all := learnedGet(t, x.site.URL, "?learned=all"); strings.Contains(all, "Show more") || strings.Count(all, "Not tried again before") != 10 {
		t.Errorf("show more didn't show all")
	}
}

// Stop ends a running trial; Undo puts the old value back; neither is
// for people who may not change the setting.
func TestReportLearnedStopAndUndo(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	x, tl := learnedSite(t, learnedTrial(1, "trying", learn.Why{}, at), learnedTrial(2, "kept", learn.Why{NewValue: 1080, OldValue: 2460}, at.AddDate(0, 0, -20)))
	src := learnSource{x.app}
	if err := src.SaveKept(context.Background(), "acme/app", runner.Target{Setting: config.TrialReviewParallel}, 3, "kept"); err != nil {
		t.Fatal(err)
	}
	if code, _ := learnedPost(t, x.site.URL, "stop", 1); code != http.StatusSeeOther || tl.state(1) != "stopped" {
		t.Fatalf("stop: %d, state %s", code, tl.state(1))
	}
	if code, _ := learnedPost(t, x.site.URL, "stop", 1); code != http.StatusConflict {
		t.Fatalf("stopping twice: %d", code)
	}
	if code, _ := learnedPost(t, x.site.URL, "undo", 2); code != http.StatusSeeOther || tl.state(2) != "undone" || heldWritten(x.fl)[levels.ReviewParallel] != 2 {
		t.Fatalf("undo: %d, state %s, value %v", code, tl.state(2), heldWritten(x.fl)[levels.ReviewParallel])
	}
	if code, _ := learnedPost(t, x.site.URL, "undo", 2); code != http.StatusConflict {
		t.Fatalf("undoing twice: %d", code)
	}
	if body := learnedGet(t, x.site.URL, ""); !strings.Contains(body, "undone, back to 2 (it was 3)") || !strings.Contains(body, "Stopped by a person") {
		t.Fatalf("the Report doesn't say what happened: %s", body)
	}
}

// An undo after someone changed the setting changes nothing: the value in
// force isn't the kept one.
func TestReportLearnedUndoAfterChange(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	x, tl := learnedSite(t, learnedTrial(2, "kept", learn.Why{}, at))
	// The saved value is the default, not the kept 3.
	if code, _ := learnedPost(t, x.site.URL, "undo", 2); code != http.StatusConflict || tl.state(2) != "kept" || len(x.fl.savesMade()) != 0 {
		t.Fatalf("undo of a changed setting: %d, state %s, %d saves", code, tl.state(2), len(x.fl.savesMade()))
	}
}

// learnedFor reads the saved trial log and nothing else: it takes no host.
func TestLearnedForSavedRowsOnly(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	tl := &trialLogLevels{list: []store.TrialResult{learnedTrial(1, "trying", learn.Why{}, at)}}
	v := learnedFor(context.Background(), tl, "acme/app", 7, false, false, config.SuggestionsTry, at)
	if len(v.Rows) != 1 || v.Rows[0].Action != nil || !strings.Contains(v.Rows[0].Hint, "Only the repository's admins") {
		t.Fatalf("a viewer who may not change it got %+v", v.Rows)
	}
	v = learnedFor(context.Background(), tl, "acme/app", 7, false, true, config.SuggestionsTry, at)
	if v.Rows[0].Action == nil || v.Rows[0].Action.Label != "Stop" {
		t.Fatalf("an admin got %+v", v.Rows)
	}
}

// Stop and Undo by someone who may not change the settings, or from another
// site, are refused and change nothing.
func TestReportLearnedRefused(t *testing.T) {
	t.Parallel()
	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "read"
	h.mu.Unlock()
	at := app.Now()
	tl := &trialLogLevels{historyLevels: &historyLevels{fakeLevels: &fakeLevels{}}, list: []store.TrialResult{learnedTrial(1, "trying", learn.Why{}, at), learnedTrial(2, "kept", learn.Why{}, at)}}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return tl })
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for _, what := range []string{"stop", "undo"} {
		for _, origin := range []string{srv.URL, "https://evil.example"} {
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/report/learn/"+what, strings.NewReader("id=1"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", origin)
			resp, err := c.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Errorf("%s from %s: %d, want 403", what, origin, resp.StatusCode)
			}
		}
	}
	if tl.state(1) != "trying" || tl.state(2) != "kept" {
		t.Errorf("a refused press changed a trial: %s %s", tl.state(1), tl.state(2))
	}
}

// Every kept number shows Undo and puts back the old value, and a kept
// number changed since is left alone.
func TestReportLearnedUndoEachNumber(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	for _, setting := range []string{config.TrialAgents, config.TrialMaxOpenPerFolder} {
		for _, changed := range []bool{false, true} {
			t.Run(setting+"/changed="+strconv.FormatBool(changed), func(t *testing.T) {
				t.Parallel()
				tr := learnedTrial(2, "kept", learn.Why{}, at)
				tr.Setting = setting
				x, tl := learnedSite(t, tr)
				value := 3
				if changed {
					value = 5
				}
				if err := (learnSource{x.app}).SaveKept(context.Background(), "acme/app", runner.Target{Setting: setting}, value, "kept"); err != nil {
					t.Fatal(err)
				}
				if body := learnedGet(t, x.site.URL, ""); !strings.Contains(body, ">Undo<") {
					t.Fatalf("no Undo for %s: %s", setting, body)
				}
				saves := len(x.fl.savesMade())
				code, msg := learnedPost(t, x.site.URL, "undo", 2)
				if changed {
					if code != http.StatusConflict || tl.state(2) != "kept" || len(x.fl.savesMade()) != saves || !strings.Contains(msg, "changed since") {
						t.Fatalf("undo after a change: %d %q, state %s", code, msg, tl.state(2))
					}
					return
				}
				if code != http.StatusSeeOther || tl.state(2) != "undone" || len(x.fl.savesMade()) != saves+1 {
					t.Fatalf("undo: %d %q, state %s", code, msg, tl.state(2))
				}
			})
		}
	}
}

// A kept text trial shows Undo, takes out only what it added and leaves
// the admins' words; if the block was changed since, nothing changes.
func TestReportLearnedUndoText(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	was, added := "Run the tests.", "Name the files you changed."
	oldV, _ := json.Marshal(was)
	newV, _ := json.Marshal(added)
	tr := store.TrialResult{Trial: learn.Trial{ID: 4, Repo: "acme/app", State: "kept", Role: runner.RoleBuilder, Source: "proposal:1", Old: oldV, New: newV,
		Started: at.AddDate(0, 0, -60), Ends: at}, Finished: at}
	for _, changed := range []bool{false, true} {
		x, tl := learnedSite(t, tr)
		x.app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentRules = nil })
		src := learnSource{x.app}
		ctx := context.Background()
		x.app.Settings.Update("acme/app", func(st *settings.Settings) {
			st.AgentRules = setRoleBlock(nil, -1, runner.RoleBuilder, was)
		})
		if err := src.SaveKeptText(ctx, "acme/app", runner.RoleBuilder, added, "kept"); err != nil {
			t.Fatal(err)
		}
		if body := learnedGet(t, x.site.URL, ""); !strings.Contains(body, ">Undo<") {
			t.Fatalf("no Undo for kept text: %s", body)
		}
		if changed {
			x.app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentRules[0].Text += "\n\nAn admin's later line." })
		}
		code, msg := learnedPost(t, x.site.URL, "undo", 4)
		st, _ := x.app.Settings.Get("acme/app")
		got := st.AgentRules[0].Text
		if changed {
			if code != http.StatusConflict || tl.state(4) != "kept" || !strings.Contains(got, "later line") || !strings.Contains(msg, "changed since") {
				t.Fatalf("undo after a change: %d %q, %q, %s", code, msg, got, tl.state(4))
			}
			continue
		}
		if code != http.StatusSeeOther || tl.state(4) != "undone" || got != was {
			t.Fatalf("undo: %d %q, text %q, state %s", code, msg, got, tl.state(4))
		}
	}
}
