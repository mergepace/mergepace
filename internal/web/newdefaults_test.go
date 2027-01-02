package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/newdefaults"
	"github.com/mergepace/mergepace/internal/settings"
)

// toldPushes is a BranchPushes store that keeps what repositories were
// told too, as the database's does.
type toldPushes struct {
	*fakeBranchPushes
	*toldMem
}

// keepTold makes app keep what repositories are told in a new toldMem.
func keepTold(app *Server) *toldMem {
	mem := newToldMem()
	app.BranchPushes = toldPushes{&fakeBranchPushes{}, mem}
	return mem
}

// toldMem is a newdefaults.Store in memory, as store.DB keeps it: one entry
// per repository and setting, the first tell kept, an answer given once.
type toldMem struct {
	mu   sync.Mutex
	told map[string]newdefaults.Told // "repo|setting"
	err  error                       // every call fails with it when set
}

func newToldMem() *toldMem { return &toldMem{told: map[string]newdefaults.Told{}} }

func (m *toldMem) NewDefaultsTold(_ context.Context, repo string) ([]newdefaults.Told, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return nil, m.err
	}
	var out []newdefaults.Told
	for k, t := range m.told {
		if strings.HasPrefix(k, strings.ToLower(repo)+"|") {
			out = append(out, t)
		}
	}
	return out, nil
}

func (m *toldMem) TellNewDefault(_ context.Context, repo, setting string, at time.Time) (newdefaults.Told, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return newdefaults.Told{}, m.err
	}
	k := strings.ToLower(repo) + "|" + setting
	if t, ok := m.told[k]; ok {
		return t, nil
	}
	m.told[k] = newdefaults.Told{Setting: setting, At: at}
	return m.told[k], nil
}

func (m *toldMem) AnswerNewDefaults(_ context.Context, repo string, keys []string, answer string, at time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return 0, m.err
	}
	n := 0
	for _, s := range keys {
		k := strings.ToLower(repo) + "|" + s
		if t, ok := m.told[k]; ok && t.Answer == "" {
			t.Answer, t.AnsweredAt = answer, at
			m.told[k] = t
			n++
		}
	}
	return n, nil
}

func (m *toldMem) get(setting string) (newdefaults.Told, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.told["acme/app|"+setting]
	return t, ok
}

// defaultBranchHost is movedBranchHost where nobody set branch_updates,
// agents may take tasks, and what the repository was told is kept in mem.
func defaultBranchHost(t *testing.T, change func(st *settings.Settings)) (*dispatchHost, *toldMem, func(time.Duration)) {
	t.Helper()
	h := movedBranchHost(t, func(st *settings.Settings) {
		st.Mode = settings.ModeFull
		if change != nil {
			change(st)
		}
	})
	h.app.Config.BranchUpdates, h.app.Router.Config.BranchUpdates, h.app.Settings.Base.BranchUpdates = "", "", ""
	mem := keepTold(h.app)
	advance := h.movingClock()
	return h, mem, func(d time.Duration) {
		advance(d)
		// The pull request is still held only because main moved: the
		// merge check says so again at the new time.
		a := answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, true)
		a.base = "main"
		h.app.keepAnswer(a)
		h.app.noteFreshHeld(&mergeAnswer{Repo: "acme/app", PR: 1, Head: "h1"}, "Waiting: main moved under this pull request", "why", "needs", true)
	}
}

// #1916: where nobody set branch_updates, the first update it would make
// saves the notice and writes nothing; 24 hours later Mergepace updates
// the branch. A restart reads the same saved time.
func TestBranchUpdateOnByDefaultWaitsForTheNotice(t *testing.T) {
	t.Parallel()
	h, mem, advance := defaultBranchHost(t, nil)
	h.set(func() { h.counts = map[int]int{1: 1} })
	h.facts(t)
	if n := h.updateCalls(); n != 0 {
		t.Fatalf("updated %d times before the repository was told", n)
	}
	told, ok := mem.get(newdefaults.BranchUpdates)
	if !ok || !told.At.Equal(dispatchNow) || told.Answer != "" {
		t.Fatalf("told: %+v %v", told, ok)
	}
	advance(newdefaults.Wait - time.Minute)
	h.facts(t)
	if n := h.updateCalls(); n != 0 {
		t.Fatalf("updated %d times within the 24 hours", n)
	}
	advance(time.Minute)
	h.facts(t)
	if n := h.updateCalls(); n != 1 {
		t.Fatalf("update-branch calls after the wait: %d, want 1", n)
	}
	if again, _ := mem.get(newdefaults.BranchUpdates); !again.At.Equal(dispatchNow) {
		t.Fatalf("the notice's time moved: %+v", again)
	}
}

// Keep them on starts it at once; Turn off keeps it off for good.
func TestBranchUpdateOnByDefaultAnswered(t *testing.T) {
	t.Parallel()
	for answer, want := range map[string]int{newdefaults.AnswerKept: 1, newdefaults.AnswerOff: 0, "unknown": 0} {
		t.Run(answer, func(t *testing.T) {
			t.Parallel()
			h, mem, advance := defaultBranchHost(t, nil)
			mem.told["acme/app|"+newdefaults.BranchUpdates] = newdefaults.Told{Setting: newdefaults.BranchUpdates, At: dispatchNow, Answer: answer}
			h.facts(t)
			if n := h.updateCalls(); n != want {
				t.Fatalf("update-branch calls: %d, want %d", n, want)
			}
			advance(2 * newdefaults.Wait)
			h.facts(t)
			if n := h.updateCalls(); n != want {
				t.Fatalf("update-branch calls later: %d, want %d", n, want)
			}
		})
	}
}

// Nothing is written while what the repository was told can't be read or
// saved, or where nowhere keeps it; a person's own "off" stays off and is
// never told about; Watch only tells nothing. A person's own "on" needs
// no notice.
func TestBranchUpdateOnByDefaultFailsClosed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change  func(st *settings.Settings)
		store   func(m *toldMem) BranchPushStore
		updates int
		told    bool
	}{
		"unreadable": {store: func(m *toldMem) BranchPushStore {
			m.err = errors.New("down")
			return toldPushes{&fakeBranchPushes{}, m}
		}},
		"kept nowhere":   {store: func(*toldMem) BranchPushStore { return &fakeBranchPushes{} }},
		"person's off":   {change: func(st *settings.Settings) { st.BranchUpdates = "off" }},
		"watch only":     {change: func(st *settings.Settings) { st.Mode = settings.ModeWatch }},
		"person's on":    {change: func(st *settings.Settings) { st.BranchUpdates = "on" }, updates: 1},
		"on, no storage": {change: func(st *settings.Settings) { st.BranchUpdates = "on" }, store: func(*toldMem) BranchPushStore { return nil }, updates: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, mem, advance := defaultBranchHost(t, c.change)
			if c.store != nil {
				h.app.BranchPushes = c.store(mem)
			}
			h.facts(t)
			advance(2 * newdefaults.Wait)
			h.facts(t)
			if n := h.updateCalls(); n != c.updates {
				t.Fatalf("update-branch calls: %d, want %d", n, c.updates)
			}
			mem.err = nil
			if _, told := mem.get(newdefaults.BranchUpdates); told != c.told {
				t.Fatalf("told: %v, want %v", told, c.told)
			}
		})
	}
}

// An "off" saved as nothing before "off" was always saved: the newest line
// about it in the repository's list of changes turned it off, so it is
// saved as answered off and never updates; a later "on" there wins.
func TestBranchUpdateOnByDefaultOlderOff(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		lines   []string // oldest first
		updates int
	}{
		"turned off last": {lines: []string{"Bring a pull request up to date with main: off → on", "Bring a pull request up to date with main: on → off"}},
		"turned on last":  {lines: []string{"Bring a pull request up to date with main: on → off", "Bring a pull request up to date with main: off → on"}, updates: 1},
		"not named":       {lines: []string{"other settings"}, updates: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, mem, advance := defaultBranchHost(t, nil)
			for i, l := range c.lines {
				h.app.Events.Add(events.Event{At: dispatchNow.Add(time.Duration(i-10) * time.Hour), Repo: "acme/app", Kind: events.SettingChanged, Agent: "alex",
					Detail: events.SettingChangedDetail(false, l)})
			}
			h.facts(t)
			advance(newdefaults.Wait)
			h.facts(t)
			if n := h.updateCalls(); n != c.updates {
				t.Fatalf("update-branch calls: %d, want %d", n, c.updates)
			}
			if told, _ := mem.get(newdefaults.BranchUpdates); (told.Answer == newdefaults.AnswerOff) != (c.updates == 0) {
				t.Fatalf("told: %+v", told)
			}
		})
	}
}

// Turning branch_updates off or on is named in What changed here, so the
// newest line tells an "off" from "never chosen".
func TestBranchUpdatesChangeIsNamed(t *testing.T) {
	t.Parallel()
	base := settings.Settings{}
	off := settings.Settings{BranchUpdates: "off"}
	d, _ := newdefaults.Lookup(newdefaults.BranchUpdates)
	text := settingChangeText(settingMoves(base, off, config.Default()))
	if text != d.Line+": on → off" || !newdefaults.TurnedOffIn([]string{text}, d) {
		t.Fatalf("change line: %q", text)
	}
	if text := settingChangeText(settingMoves(off, base, config.Default())); text != d.Line+": off → on" {
		t.Fatalf("change line back: %q", text)
	}
}

// #1916: the notice shows in Needs you for people who may change the
// settings, from what is saved only (the code host never answers while it
// is drawn), with a Turn off for each line and Keep it on. Turn off saves
// the setting off, named in What changed here; Keep it on starts it. An
// access key can't press it, and people who can't change settings don't
// see it and can't press it.
func TestNewDefaultsNotice(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{newdefaults.AnswerOff, newdefaults.AnswerKept} {
		t.Run(answer, func(t *testing.T) {
			t.Parallel()
			srv, app, c, _, _, hang := flakyCloseSite(t, "admin")
			mem := keepTold(app)
			now := time.Now()
			mem.told["acme/app|"+newdefaults.BranchUpdates] = newdefaults.Told{Setting: newdefaults.BranchUpdates, At: now.Add(-time.Hour)}
			hang.Store(true)
			_, body := get(t, c, srv.URL+"/r/acme/app/live")
			body = html.UnescapeString(body)
			for _, want := range []string{"Mergepace now does one more thing by itself in acme/app", "It starts ", "Turn it off if you don't want it.",
				`action="/r/acme/app/new-defaults"`, ">Turn off</button>", "Bring a pull request up to date with main", ">Keep it on</button>"} {
				if !strings.Contains(body, want) {
					t.Fatalf("Needs you lacks %q:\n%s", want, body)
				}
			}
			hang.Store(false)
			form := url.Values{"answer": {answer}, "setting": {newdefaults.BranchUpdates}}
			if code, _, _ := postAgentsForm(t, c, srv.URL, "/r/acme/app"+newDefaultsPath, "a-key", form); code != http.StatusForbidden {
				t.Fatalf("an access key pressed: %d", code)
			}
			if code, _, msg := postAgentsForm(t, c, srv.URL, "/r/acme/app"+newDefaultsPath, "", url.Values{"answer": {newdefaults.AnswerOff}, "setting": {"nope"}}); code != http.StatusConflict {
				t.Fatalf("a setting not on the notice: %d %s", code, msg)
			}
			if code, _, msg := postAgentsForm(t, c, srv.URL, "/r/acme/app"+newDefaultsPath, "", form); code != http.StatusSeeOther {
				t.Fatalf("press: %d %s", code, msg)
			}
			told, _ := mem.get(newdefaults.BranchUpdates)
			if told.Answer != answer {
				t.Fatalf("answer saved: %+v", told)
			}
			st := app.Settings.For("acme/app")
			if answer == newdefaults.AnswerOff && st.BranchUpdates != "off" || answer == newdefaults.AnswerKept && st.BranchUpdates != "" {
				t.Fatalf("saved setting: %q", st.BranchUpdates)
			}
			if answer == newdefaults.AnswerOff && !newdefaults.TurnedOffIn(settingChangeLines(app.Events, "acme/app"), newdefaults.List()[0]) {
				t.Fatalf("no named line in What changed here: %q", settingChangeLines(app.Events, "acme/app"))
			}
			_, body = get(t, c, srv.URL+"/r/acme/app/live")
			if strings.Contains(body, "more thing by itself") {
				t.Fatalf("the notice stays after the answer:\n%s", body)
			}
		})
	}
	t.Run("write access only", func(t *testing.T) {
		t.Parallel()
		srv, app, c, _, _, _ := flakyCloseSite(t, "write")
		mem := keepTold(app)
		mem.told["acme/app|"+newdefaults.BranchUpdates] = newdefaults.Told{Setting: newdefaults.BranchUpdates, At: time.Now()}
		if _, body := get(t, c, srv.URL+"/r/acme/app/live"); strings.Contains(body, "more thing by itself") {
			t.Fatalf("shown to someone who can't change settings:\n%s", body)
		}
		if code, _, _ := postAgentsForm(t, c, srv.URL, "/r/acme/app"+newDefaultsPath, "", url.Values{"answer": {newdefaults.AnswerKept}}); code != http.StatusForbidden {
			t.Fatalf("press: %d", code)
		}
		if told, _ := mem.get(newdefaults.BranchUpdates); told.Answer != "" {
			t.Fatalf("answered: %+v", told)
		}
	})
}

// Merging › A change falls behind or conflicts shows the value in force:
// with nothing set, Mergepace brings the change up to date (#1916); a
// saved "off" shows off. Conflicts are off here, so the row says who
// updates a change.
func TestMergingShowsBranchUpdatesInForce(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.Config.BranchUpdates, p.app.Settings.Base.BranchUpdates = "", ""
	if _, _, err := p.app.Settings.Update("acme/app", func(st *settings.Settings) { st.Conflicts = "off" }); err != nil {
		t.Fatal(err)
	}
	if _, _, page := p.hx(http.MethodGet, "/r/acme/app/merging", nil); !strings.Contains(page, "Mergepace, then you") {
		t.Fatalf("the default isn't shown as on:\n%s", panelText(page))
	}
	if _, _, err := p.app.Settings.Update("acme/app", func(st *settings.Settings) { st.BranchUpdates = "off" }); err != nil {
		t.Fatal(err)
	}
	if _, _, page := p.hx(http.MethodGet, "/r/acme/app/merging", nil); strings.Contains(page, "Mergepace, then you") {
		t.Fatalf("a saved off is shown as on:\n%s", panelText(page))
	}
}
