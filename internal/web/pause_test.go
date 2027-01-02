package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/settings"
)

// pauseEvents is acme/app's pause events, oldest first.
func pauseEvents(app *Server) []events.Event {
	var out []events.Event
	for _, e := range app.Events.Recent("acme/app", events.KeepPerRepo) { // newest first
		switch e.Kind {
		case eventPaused, eventResumed, eventPauseUntil:
			out = append([]events.Event{e}, out...)
		}
	}
	return out
}

// Pausing through the API stops hand-outs, starts and merges; a key may
// pause but never resume or change "until"; the server-wide access key resumes.
func TestPauseEverythingAPI(t *testing.T) {
	t.Parallel()

	app, u, _ := launcherServer(t)
	api := strings.TrimSuffix(u, "/launchers")
	key := agentToken(t, app, "acme/app")

	code, body := call(t, "POST", api+"/pause", key, `{"repo":"acme/app"}`)
	if code != http.StatusOK || !strings.Contains(body, `"paused": true`) || !strings.Contains(body, `"by": "octo (access key)"`) {
		t.Fatalf("pause: %d %s", code, body)
	}
	if !app.StartsPaused("acme/app") {
		t.Fatal("starts aren't held while paused")
	}
	for _, path := range []string{"/next", "/claim"} {
		code, body := call(t, "POST", api+path, key, `{"repo":"acme/app","agent":"b1","task":"#5","paths":["a.go"]}`)
		if code != http.StatusOK || !strings.Contains(body, `"status": "wait"`) || !strings.Contains(body, `"why": "paused"`) || !strings.Contains(body, "claims are kept") {
			t.Fatalf("%s while paused: %d %s", path, code, body)
		}
	}
	// Pausing again with the same "until" changes nothing; another needs
	// an admin.
	if code, _ := call(t, "POST", api+"/pause", key, `{"repo":"acme/app"}`); code != http.StatusOK {
		t.Fatalf("again: %d", code)
	}
	later := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	if code, body := call(t, "POST", api+"/pause", key, `{"repo":"acme/app","until":"`+later+`"}`); code != http.StatusForbidden || !strings.Contains(body, "Only an admin") {
		t.Fatalf("key changing until: %d %s", code, body)
	}
	if code, body := call(t, "POST", api+"/resume", key, `{"repo":"acme/app"}`); code != http.StatusForbidden || !strings.Contains(body, "Only a person can resume, not an access key") {
		t.Fatalf("key resuming: %d %s", code, body)
	}
	if code, body := call(t, "POST", api+"/pause", sharedToken, `{"repo":"acme/app","until":"`+later+`"}`); code != http.StatusOK || !strings.Contains(body, `"until"`) {
		t.Fatalf("server-wide access key changing until: %d %s", code, body)
	}
	if code, body := call(t, "POST", api+"/resume", sharedToken, `{"repo":"acme/app"}`); code != http.StatusOK || !strings.Contains(body, `"paused": false`) {
		t.Fatalf("resume: %d %s", code, body)
	}
	if app.StartsPaused("acme/app") {
		t.Fatal("still paused after resuming")
	}
	if code, body := call(t, "POST", api+"/next", key, `{"repo":"acme/app","agent":"b1"}`); code != http.StatusOK || strings.Contains(body, `"why": "paused"`) {
		t.Fatalf("next after resuming: %d %s", code, body)
	}
	evs := pauseEvents(app)
	if len(evs) != 3 || evs[0].Kind != eventPaused || evs[1].Kind != eventPauseUntil || evs[2].Kind != eventResumed ||
		evs[0].Agent != "octo (access key)" || evs[2].Agent != launcherBy {
		t.Fatalf("events %+v", evs)
	}
	for _, body := range []string{`{"repo":"bad"}`, `{"repo":"acme/app","until":"tomorrow"}`, `{"repo":"acme/app","until":"2001-01-01T00:00:00Z"}`} {
		if code, _ := call(t, "POST", api+"/pause", sharedToken, body); code != http.StatusUnprocessableEntity {
			t.Fatalf("%s: %d, want 422", body, code)
		}
	}
	if code, _ := call(t, "POST", api+"/pause", agentToken(t, app, "other/x"), `{"repo":"acme/app"}`); code != http.StatusForbidden {
		t.Fatalf("a key for another repository: %d", code)
	}
}

// pause_everything needs repo: it never falls back to the repository used
// last (#1081).
func TestPauseEverythingNeedsRepo(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	// The repository used last is acme/app: still not used.
	app.lastMCP = map[string]string{"1/": "acme/app", "1/builder-1": "acme/app"}
	var tool mcp.Tool
	for _, tl := range app.mcpTools(httptest.NewRequest(http.MethodPost, "/mcp", nil)) {
		if tl.Name == "pause_everything" {
			tool = tl
		}
	}
	if tool.Call == nil {
		t.Fatal("no pause_everything tool")
	}
	if req, _ := tool.InputSchema["required"].([]string); len(req) != 1 || req[0] != "repo" {
		t.Fatalf("required %v, want [repo]", tool.InputSchema)
	}
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	for _, args := range []string{`{}`, `{"repo":" "}`, `{"until":"2099-01-01T00:00:00Z"}`} {
		_, err := tool.Call(octo, json.RawMessage(args))
		var ue *mcp.UserError
		if !errors.As(err, &ue) || !strings.Contains(ue.Msg, "Say which repository to pause") {
			t.Fatalf("%s: %v", args, err)
		}
	}
	if app.StartsPaused("acme/app") {
		t.Fatal("paused without a repo")
	}
}

// #1687: apiPauseBy gives start and worker keys the brief pause only, a
// person's key a pause, and the server's own key resuming.
func TestAPIPauseByKind(t *testing.T) {
	t.Parallel()

	for kind, want := range map[string]int{agenttoken.KindStart: mayPauseBriefly, agenttoken.KindWorker: mayPauseBriefly, "": mayPause} {
		r := httptest.NewRequest("POST", "/api/v1/pause", nil)
		ctx := context.WithValue(r.Context(), keyClaimsKey{}, agenttoken.Claims{Kind: kind, Repo: "acme/app"})
		ctx = context.WithValue(ctx, scopeKey{}, "acme/app")
		if _, got := apiPauseBy(r.WithContext(ctx)); got != want {
			t.Errorf("kind %q: access %d, want %d", kind, got, want)
		}
	}
	if _, got := apiPauseBy(httptest.NewRequest("POST", "/api/v1/pause", nil)); got != mayResume {
		t.Errorf("the server's own key: access %d, want %d", got, mayResume)
	}
}

// pauseAllSite is a server with no sign-in (everyone may pause and resume)
// that lists three repositories on Home.
func pauseAllSite(t *testing.T) (*Server, string) {
	t.Helper()
	w := newWebTest(t, withServer(func(s *Server) {
		s.Settings = &settings.Store{Base: s.Config}
		s.listReposFn = func(context.Context, *http.Request) ([]string, error) {
			return []string{"acme/one", "acme/two", "acme/three"}, nil
		}
	}))
	return w.App, w.Srv.URL
}

func pauseAllPost(t *testing.T, base, path string, v url.Values) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, base+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", base)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestPauseAllPausesEveryRepositoryAsOnePress(t *testing.T) {
	t.Parallel()
	app, base := pauseAllSite(t)
	// One is paused already, until a person resumes: it keeps that end.
	if _, err := app.setPause("acme/two", "someone else", time.Time{}, mayPause); err != nil {
		t.Fatal(err)
	}
	code, body := pauseAllPost(t, base, "/pause-all", url.Values{"until": {untilHour}})
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, body)
	}
	one, two, three := app.Settings.For("acme/one").Paused, app.Settings.For("acme/two").Paused, app.Settings.For("acme/three").Paused
	if one == nil || three == nil || one.Until.IsZero() || !one.Since.Equal(three.Since) {
		t.Fatalf("paused = %+v, %+v: want both for an hour, with the same start", one, three)
	}
	if two == nil || two.By != "someone else" || !two.Until.IsZero() {
		t.Fatalf("acme/two = %+v, want its own pause kept", two)
	}
	for _, want := range []string{"Paused 2 repositories.", "acme/two", "keeps its own end"} {
		if !strings.Contains(body, want) {
			t.Errorf("answer lacks %q:\n%s", want, body)
		}
	}
	got := 0
	for _, repo := range []string{"acme/one", "acme/three"} {
		for _, e := range app.Events.Recent(repo, 50) {
			if e.Kind == eventPaused {
				got++
			}
		}
	}
	if got != 2 {
		t.Errorf("%d history lines, want one for each repository paused", got)
	}
}

func TestResumeAllEndsOnlyThePausesOfThePress(t *testing.T) {
	t.Parallel()
	app, base := pauseAllSite(t)
	if _, err := app.setPause("acme/two", "someone else", time.Time{}, mayPause); err != nil {
		t.Fatal(err)
	}
	if code, body := pauseAllPost(t, base, "/pause-all", url.Values{"until": {untilNone}}); code != http.StatusOK {
		t.Fatalf("pause all: %d %s", code, body)
	}
	code, body := pauseAllPost(t, base, "/resume-all", nil)
	if code != http.StatusOK {
		t.Fatalf("resume all: %d %s", code, body)
	}
	if app.Settings.For("acme/one").Paused != nil || app.Settings.For("acme/three").Paused != nil {
		t.Error("a pause of the press is still on")
	}
	if p := app.Settings.For("acme/two").Paused; p == nil || p.By != "someone else" {
		t.Errorf("acme/two = %+v: another person's pause must stay", p)
	}
	if !strings.Contains(body, "Resumed 2 repositories.") {
		t.Errorf("answer lacks the count:\n%s", body)
	}
}

func TestPauseAllRefusesAKeyAndABadEnd(t *testing.T) {
	t.Parallel()
	_, base := pauseAllSite(t)
	req, _ := http.NewRequest(http.MethodPost, base+"/pause-all", strings.NewReader("until=1h"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", base)
	req.Header.Set("Authorization", "Bearer key")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a key pausing all: status %d, want refused", resp.StatusCode)
	}
	if code, _ := pauseAllPost(t, base, "/pause-all", url.Values{"until": {"nonsense"}}); code != http.StatusUnprocessableEntity {
		t.Errorf("a bad end: status %d, want 422", code)
	}
}

func TestPausedHeadlineComesBeforeTasks(t *testing.T) {
	t.Parallel()
	until := time.Date(2027, 1, 3, 7, 0, 0, 0, time.UTC)
	c := overviewStatus(overviewIn{NoTasks: true, Repo: "acme/app", Paused: &settings.Pause{By: "a", Until: until}})
	if want := "Paused until " + whenText(until) + ". Nothing starts and nothing merges."; c.Title != want || strings.Contains(c.Text, "task") {
		t.Errorf("card = %+v, want title %q and nothing about tasks", c, want)
	}
	if c := overviewStatus(overviewIn{NoTasks: true, Repo: "acme/app", Paused: &settings.Pause{By: "a"}}); !strings.HasPrefix(c.Title, "Paused until you resume.") {
		t.Errorf("no end: title %q", c.Title)
	}
	if c := overviewStatus(overviewIn{NoTasks: true, Repo: "acme/app"}); c.Title != "No tasks yet" {
		t.Errorf("not paused: title %q", c.Title)
	}
}

func TestPauseAllPageNamesTheRepositoriesAndOffersResume(t *testing.T) {
	t.Parallel()
	_, base := pauseAllSite(t)
	read := func() string {
		t.Helper()
		resp, err := http.Get(base + "/pause-all")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	first := read()
	for _, want := range []string{"acme/one", "acme/two", "acme/three", "Pause all"} {
		if !strings.Contains(first, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(first, "Resume all") {
		t.Error("Resume all shows with nothing paused by a press")
	}
	pauseAllPost(t, base, "/pause-all", url.Values{"until": {untilNone}})
	if !strings.Contains(read(), "Resume all") {
		t.Error("Resume all is missing while the press's pauses are on")
	}
}
