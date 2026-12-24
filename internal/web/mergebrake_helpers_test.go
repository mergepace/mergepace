package web

import (
	"context"
	"html"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// brakeHost is the git host with the default branch's workflow runs set
// (err: they can't be read).
type brakeHost struct {
	*github.Client
	runs []codehost.Run
	err  error
}

func (m brakeHost) CIRuns(context.Context, string, string, string, int) ([]codehost.Run, error) {
	return m.runs, m.err
}

// redMain makes acme/app's main red for app's router: "ci" failed after
// it passed.
func redMain(app *Server) {
	at := time.Now()
	app.Router.Src = brakeHost{Client: app.GitHub, runs: []codehost.Run{
		{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, SHA: "bad0bad0bad0", Created: at.Add(-time.Minute)},
		{Name: "ci", Result: codehost.RunPassed, SHA: "good00good00", Created: at.Add(-time.Hour)},
	}}
	app.Router.Invalidate("acme/app")
}

func greenMain(app *Server) {
	app.Router.Src = brakeHost{Client: app.GitHub, runs: []codehost.Run{{Name: "ci", Result: codehost.RunPassed, Created: time.Now()}}}
	app.Router.Invalidate("acme/app")
}

func lastPosted(h *prHost) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.posted) == 0 {
		return ""
	}
	return h.posted[len(h.posted)-1]
}

// postedSummary is the text of the check run written last.
func postedSummary(h *prHost) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.summaries) == 0 {
		return ""
	}
	return h.summaries[len(h.summaries)-1]
}

// canMergeNow is can_merge's answer for #42 as the API and MCP give it.
func canMergeNow(t *testing.T, app *Server) (mergeAnswer, bool) {
	t.Helper()
	app.forgetMerge("acme/app")
	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil {
		t.Fatal(err)
	}
	held := app.holdChanges(&ans)
	return ans, held
}

// fixMainClaimed has octo/builder-1 claim the fix-main task in app, gives
// the claim back (as a builder does once its pull request is open) and
// puts #42 on the branch Mergepace named for it.
func fixMainClaimed(t *testing.T, app *Server, h *prHost) {
	t.Helper()
	l, err := app.Router.Leases.Grant("acme/app", "octo/builder-1", route.FixMainRef, nil, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Router.Leases.Release(l.ID); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.ref = route.FixMainBranch("claude/", l.ID)
	h.mu.Unlock()
	app.Router.Invalidate("acme/app")
}

// setBrake saves acme/app's rules as the defaults with the brake set.
func setBrake(t *testing.T, app *Server, perHour int, stop string) {
	t.Helper()
	p := mergerule.Default()
	p.MaxPerHour, p.StopAfterBreak = perHour, stop
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Merge = &p }); err != nil {
		t.Fatal(err)
	}
}

// breakAfter records #41 merged (an agent's, or a person's) and main red
// on its commit after, then main green again greenAgo ago (none if 0).
func breakAfter(app *Server, agent bool, mergedBefore, greenAgo time.Duration) time.Time {
	now := time.Now()
	red := now.Add(-time.Hour)
	who := "person fix"
	if agent {
		who = "agent claude/y"
	}
	app.Events.Add(events.Event{At: red.Add(-mergedBefore), Repo: "acme/app", Kind: events.PRMerged, PR: 41, Detail: who})
	app.Events.Add(events.Event{At: red, Repo: "acme/app", Kind: events.MainRed, PR: 41, Detail: "bad0bad0bad0"})
	if greenAgo > 0 {
		app.Events.Add(events.Event{At: now.Add(-greenAgo), Repo: "acme/app", Kind: events.MainGreen, Detail: "good00good00"})
	}
	return red
}

// slowHost is brakeHost whose first read of main's runs waits until
// release is closed, telling entered when it starts.
type slowHost struct {
	brakeHost
	once    *sync.Once
	entered chan struct{}
	release chan struct{}
}

func (m slowHost) CIRuns(ctx context.Context, owner, repo, branch string, n int) ([]codehost.Run, error) {
	m.once.Do(func() {
		close(m.entered)
		<-m.release
	})
	return m.brakeHost.CIRuns(ctx, owner, repo, branch, n)
}

// brakeFields are the brake's fields as a browser sends them from page: each
// select's selected option (or its first; an empty select isn't sent), and,
// under "Looser:", the confirmation with its line breaks as CRLF.
func brakeFields(t *testing.T, page string) url.Values {
	t.Helper()
	v := url.Values{}
	if strings.Contains(page, `id="merge-brake-choices"`) {
		v.Set("brake", "1")
	}
	opt := regexp.MustCompile(`<option value="([^"]*)"( selected)?`)
	for _, name := range []string{"max_per_hour", "stop_after_break"} {
		m := regexp.MustCompile(`(?s)<select name="` + name + `">(.*?)</select>`).FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("no %s select: %s", name, page)
		}
		for i, o := range opt.FindAllStringSubmatch(m[1], -1) {
			if i == 0 || o[2] != "" {
				v.Set(name, html.UnescapeString(o[1]))
			}
		}
	}
	if m := regexp.MustCompile(`name="confirm" value="(Looser:[^"]*)"`).FindStringSubmatch(page); m != nil {
		v.Set("confirm", strings.ReplaceAll(html.UnescapeString(m[1]), "\n", "\r\n"))
	}
	if m := regexp.MustCompile(`name="looser_action" value="([^"]*)"`).FindStringSubmatch(page); m != nil {
		v.Set("looser_action", m[1])
	}
	return v
}

// holdStore is a MergeHoldStore whose reads (readErr) or saves (noteErr)
// fail.
type holdStore struct {
	readErr, noteErr error
	notes            int
}

func (h *holdStore) NoteMergeHold(context.Context, string, time.Time, time.Time) error {
	h.notes++
	return h.noteErr
}

func (h *holdStore) MergeHold(context.Context, string, time.Time) (time.Time, error) {
	return time.Time{}, h.readErr
}

// lostRunnerStop is a dispatch host whose main is red, with a stop saved
// after #41's merge. lost says whether its only failing run lost its CI
// runner (#4232).
func lostRunnerStop(t *testing.T, lost bool) (*dispatchHost, mergerule.Policy) {
	t.Helper()
	h := newDispatchHost(t)
	h.set(func() {
		h.red = true
		if lost {
			h.extra["/repos/acme/app/actions/runs/1/jobs"] = lostJobs
		}
	})
	h.app.Events.Add(events.Event{At: dispatchNow.Add(-70 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 41, Detail: "agent claude/y"})
	h.app.Events.Add(events.Event{At: dispatchNow.Add(-time.Hour), Repo: "acme/app", Kind: events.MainRed, PR: 41, Detail: "bad0bad0bad0"})
	return h, policyOf(t, h.app, "acme/app")
}

// ownRevertOf sets app up as after Mergepace reverted #41 by itself (#5308):
// #41's merge broke main and stopped merging (breakAfter), #42 is the
// revert, recorded as kind (events.AutoReverted, or events.MergeUndone for
// a person's press of Undo this merge), and the saved revert of #41's
// commit is saved (0: none saved). It returns the saved reverts.
func ownRevertOf(t *testing.T, app *Server, kind string, saved int) *memAutoReverts {
	t.Helper()
	app.Router.Events = app.Events // as cmd/mergepace wires them
	red := breakAfter(app, true, 10*time.Minute, 0)
	redMain(app)
	host := &revertHost{}
	app.RevertHost = host
	store := &memAutoReverts{}
	app.AutoReverts = store
	key := autoRevertKey(host, "101")
	if first, err := store.TakeAutoRevert(context.Background(), key, "bad0bad0bad0", 41, red); err != nil || !first {
		t.Fatalf("take: %v %v", first, err)
	}
	if saved > 0 {
		if err := store.SetAutoRevert(context.Background(), key, "bad0bad0bad0", saved); err != nil {
			t.Fatal(err)
		}
	}
	app.Events.Add(events.Event{At: red.Add(time.Minute), Repo: "acme/app", Kind: kind, PR: 41, Detail: "42"})
	return store
}

// holdEvents lists the saved hold events of kind for acme/app: stats-only,
// so read from the events waiting to be written, not from Recent.
func holdEvents(app *Server, kind string) []events.Event {
	pending, _ := app.Events.Pending()
	var out []events.Event
	for _, e := range pending {
		if e.Kind == kind && strings.EqualFold(e.Repo, "acme/app") {
			out = append(out, e)
		}
	}
	return out
}
