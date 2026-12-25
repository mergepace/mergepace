package web

import (
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// answerNameOf is the answer p's lines are, "" when none.
func answerNameOf(p mergerule.Policy) string { n, _ := answerOf(p); return n }

// agentsSection is "Which pull requests come from agents" on page.
func agentsSection(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `id="agent-prs"`)
	if i < 0 {
		t.Fatalf("no agents section:\n%s", page)
	}
	j := strings.Index(page[i:], "</section>")
	return page[i : i+j]
}

var agentsVersionField = regexp.MustCompile(`<input type="hidden" name="v" value="([^"]*)">`)

// agentsPost sends the agents' lists with the version the page shows now,
// and answers the status, Location and body.
func agentsPost(t *testing.T, c *http.Client, site string, form url.Values) (int, string, string) {
	t.Helper()
	if !form.Has("v") {
		_, page := get(t, c, site+"/r/acme/app/rules?open=more")
		m := agentsVersionField.FindStringSubmatch(agentsSection(t, page))
		if m == nil {
			t.Fatalf("no version:\n%s", agentsSection(t, page))
		}
		form.Set("v", m[1])
	}
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/rules/agents", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

// ownDetection is the repository's own agent entries at its level.
func ownDetection(hl *histLevels) levels.Detection {
	hl.fakeLevels.mu.Lock()
	defer hl.fakeLevels.mu.Unlock()
	if hl.fakeLevels.repo == nil {
		return levels.Detection{}
	}
	d, _ := hl.fakeLevels.repo.Level.Settings[levels.AgentDetection].Value.(levels.Detection)
	return d
}

// More settings shows the agents' lists with the server's as placeholders
// and "From server"; adding entries saves at once (stricter), reads back in
// the fields and the Saved line, counts in the settings in force, and
// offers Undo.
func TestAgentPRsSaveAndReadBack(t *testing.T) {
	t.Parallel()

	srv, app, _, hl, c := undoSite(t)
	_, page := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	sec := agentsSection(t, page)
	if !strings.Contains(sec, "From server.") || !strings.Contains(sec, `placeholder="claude/`) || !strings.Contains(sec, "…or opened by the GitHub account") ||
		strings.Contains(sec, "disabled") || !strings.Contains(sec, `value="save"`) || strings.Contains(sec, `value="server"`) {
		t.Fatalf("server's lists:\n%s", sec)
	}
	code, loc, _ := agentsPost(t, c, srv.URL, url.Values{"action": {"save"}, "branch_prefixes": {"bot/\r\nhelper/\nclaude/"}, "agent_authors": {"my-bot[bot]"}})
	if code != http.StatusSeeOther || loc != "/r/acme/app/rules?saved=agents&open=agents&changed=agent_detection#saved-line" {
		t.Fatalf("save: %d %s", code, loc)
	}
	// The server's claude/ isn't kept twice.
	if got := ownDetection(hl); !slices.Equal(got.BranchPrefixes, []string{"bot/", "helper/"}) || !slices.Equal(got.Authors, []string{"my-bot[bot]"}) {
		t.Fatalf("saved: %+v", got)
	}
	cfg, err := app.configChecked(context.Background(), "acme/app")
	if err != nil || !slices.Contains(cfg.Agents.BranchPrefixes, "bot/") || !slices.Contains(cfg.Agents.BranchPrefixes, "claude/") || !slices.Contains(cfg.Agents.Authors, "my-bot[bot]") {
		t.Fatalf("in force: %+v %v", cfg.Agents, err)
	}
	_, page = get(t, c, srv.URL+loc)
	if !strings.Contains(page, "Saved: Which pull requests come from agents: none added → branches bot/, helper/; accounts my-bot[bot]") {
		t.Fatalf("no Saved line:\n%s", page)
	}
	if f := undoFields(page); f.Get("setting") != "agent_detection" {
		t.Fatalf("Undo form: %v", f)
	}
	sec = agentsSection(t, page)
	if strings.Contains(sec, "From server.") || !strings.Contains(sec, ">bot/\nhelper/</textarea>") || !strings.Contains(sec, ">my-bot[bot]</textarea>") || !strings.Contains(sec, `value="server"`) {
		t.Fatalf("read back:\n%s", sec)
	}
	if tag := moreOpenTag(page); !strings.Contains(tag, "open") {
		t.Errorf("More settings folded after the save: %s", tag)
	}
	// The same lists again save nothing.
	saves := len(hl.savesMade())
	code, loc, _ = agentsPost(t, c, srv.URL, url.Values{"action": {"save"}, "branch_prefixes": {"bot/\nhelper/"}, "agent_authors": {"my-bot[bot]"}})
	if code != http.StatusSeeOther || !strings.Contains(loc, "unchanged=1") || len(hl.savesMade()) != saves {
		t.Fatalf("again: %d %s (%d saves)", code, loc, len(hl.savesMade())-saves)
	}
	if _, page = get(t, c, srv.URL+loc); !strings.Contains(agentsSection(t, page), "Nothing changed.") {
		t.Fatalf("no Nothing changed:\n%s", agentsSection(t, page))
	}
}

// Without settings levels the lists are saved in the repository's settings,
// and the Saved line says them (no Undo).
func TestAgentPRsSaveWithoutLevels(t *testing.T) {
	t.Parallel()

	srv, app, _, _, c := undoSite(t)
	app.UseLevels(func(context.Context) bool { return false }, func() LevelsStore { return nil })
	code, loc, _ := agentsPost(t, c, srv.URL, url.Values{"action": {"save"}, "branch_prefixes": {"bot/"}, "agent_authors": {""}})
	if code != http.StatusSeeOther {
		t.Fatalf("save: %d %s", code, loc)
	}
	st, _ := app.Settings.Get("acme/app")
	if !slices.Equal(st.AgentBranchPrefixes, []string{"bot/"}) || len(st.AgentAuthors) != 0 {
		t.Fatalf("saved: %+v %+v", st.AgentBranchPrefixes, st.AgentAuthors)
	}
	_, page := get(t, c, srv.URL+loc)
	if !strings.Contains(page, "Saved: Which pull requests come from agents: branches bot/<") || undoFields(page) != nil {
		t.Fatalf("Saved line:\n%s", page)
	}
}

// "Use the server's value" clears both lists. Taking entries off makes
// fewer pull requests count as agents' (looser): it asks with the
// "Looser:" lines first and saves nothing until "Use it". So does taking
// one entry off with Save.
func TestAgentPRsClearToServer(t *testing.T) {
	t.Parallel()

	srv, _, _, hl, c := undoSite(t)
	if code, loc, _ := agentsPost(t, c, srv.URL, url.Values{"action": {"save"}, "branch_prefixes": {"bot/\nhelper/"}, "agent_authors": {"my-bot"}}); code != http.StatusSeeOther {
		t.Fatalf("save: %d %s", code, loc)
	}
	saves := len(hl.savesMade())

	code, _, body := agentsPost(t, c, srv.URL, url.Values{"action": {"save"}, "branch_prefixes": {"bot/"}, "agent_authors": {"my-bot"}})
	sec := agentsSection(t, body)
	if code != http.StatusConflict || !strings.Contains(sec, "Looser: pull requests on branches starting with helper/ no longer count as agents&#39;") ||
		strings.Contains(sec, "opened by my-bot") || len(hl.savesMade()) != saves {
		t.Fatalf("one off: %d (%d saves)\n%s", code, len(hl.savesMade())-saves, sec)
	}

	code, _, body = agentsPost(t, c, srv.URL, url.Values{"action": {"server"}})
	sec = agentsSection(t, body)
	if code != http.StatusConflict || !strings.Contains(sec, "helper/") || !strings.Contains(sec, "Looser: pull requests opened by my-bot") ||
		!strings.Contains(sec, `name="action" value="server" class="primary">Use it`) || len(hl.savesMade()) != saves {
		t.Fatalf("clear asks: %d (%d saves)\n%s", code, len(hl.savesMade())-saves, sec)
	}
	if tag := moreOpenTag(body); !strings.Contains(tag, "open") {
		t.Errorf("More settings folded on the question: %s", tag)
	}
	confirm := regexp.MustCompile(`name="confirm" value="([^"]*)"`).FindStringSubmatch(sec)
	if confirm == nil {
		t.Fatalf("no confirm:\n%s", sec)
	}
	key := strings.ReplaceAll(confirm[1], "&#39;", "'")
	code, loc, _ := agentsPost(t, c, srv.URL, url.Values{"action": {"server"}, "confirm": {key}})
	if code != http.StatusSeeOther {
		t.Fatalf("use it: %d %s", code, loc)
	}
	if got := ownDetection(hl); len(got.BranchPrefixes)+len(got.Authors) != 0 {
		t.Fatalf("not cleared: %+v", got)
	}
	_, page := get(t, c, srv.URL+loc)
	if sec := agentsSection(t, page); !strings.Contains(sec, "From server.") || strings.Contains(sec, "bot/") {
		t.Fatalf("after clearing:\n%s", sec)
	}
}

// A list that can't be saved says so on its own field (red border,
// aria-invalid, the message tied with aria-describedby), keeps what was
// typed, and saves nothing.
func TestAgentPRsFieldError(t *testing.T) {
	t.Parallel()

	srv, _, _, hl, c := undoSite(t)
	code, _, body := agentsPost(t, c, srv.URL, url.Values{"action": {"save"}, "branch_prefixes": {"bot/\n/bad"}, "agent_authors": {"fine-bot"}})
	sec := agentsSection(t, body)
	if code != http.StatusUnprocessableEntity || len(hl.savesMade()) != 0 {
		t.Fatalf("saved: %d %d", code, len(hl.savesMade()))
	}
	if !strings.Contains(sec, `aria-invalid="true" aria-describedby="agent-branch-prefixes-error">bot/
/bad</textarea>`) || !strings.Contains(sec, `<p class="error" id="agent-branch-prefixes-error">Nothing was saved. The branch prefix &#34;/bad&#34; can&#39;t be used.`) {
		t.Fatalf("no field error:\n%s", sec)
	}
	if strings.Contains(sec, "agent-authors-error") || !strings.Contains(sec, ">fine-bot</textarea>") {
		t.Fatalf("the other field:\n%s", sec)
	}
	code, _, body = agentsPost(t, c, srv.URL, url.Values{"action": {"save"}, "branch_prefixes": {""}, "agent_authors": {"not a name"}})
	if sec = agentsSection(t, body); code != http.StatusUnprocessableEntity || !strings.Contains(sec, `aria-describedby="agent-authors-error"`) || strings.Contains(sec, "agent-branch-prefixes-error") {
		t.Fatalf("account: %d\n%s", code, sec)
	}
}

// A page shown before the lists changed saves nothing and says so.
func TestAgentPRsStale(t *testing.T) {
	t.Parallel()

	srv, _, _, hl, c := undoSite(t)
	_, page := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	old := agentsVersionField.FindStringSubmatch(agentsSection(t, page))[1]
	if code, loc, _ := agentsPost(t, c, srv.URL, url.Values{"action": {"save"}, "branch_prefixes": {"bot/"}}); code != http.StatusSeeOther {
		t.Fatalf("save: %d %s", code, loc)
	}
	saves := len(hl.savesMade())
	code, _, body := agentsPost(t, c, srv.URL, url.Values{"action": {"save"}, "branch_prefixes": {"bot/\nmore/"}, "v": {old}})
	if code != http.StatusConflict || len(hl.savesMade()) != saves || !strings.Contains(agentsSection(t, body), "these lists changed since you opened the page") || !strings.Contains(agentsSection(t, body), ">bot/</textarea>") {
		t.Fatalf("stale: %d (%d saves)\n%s", code, len(hl.savesMade())-saves, agentsSection(t, body))
	}
}

// People without admin access see the lists disabled with no buttons, and
// a save they send anyway is refused on the server; so is one while the
// access check can't be made.
func TestAgentPRsReadOnlyAndAdminCheck(t *testing.T) {
	t.Parallel()

	srv, _, h, hl, c := undoSite(t)
	hl.fakeLevels.repo = &store.StoredLevel{Level: levels.Level{Ref: levels.Ref{Kind: levels.Repo, ID: store.RepoKey("github.com", "9"), Name: "acme/app"},
		Settings: map[levels.Setting]levels.Entry{levels.AgentDetection: {Value: levels.Detection{BranchPrefixes: []string{"bot/"}}}}}}
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	saves := len(hl.savesMade())
	_, page := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	sec := agentsSection(t, page)
	// Shown as text with who can change it, never as greyed-out fields
	// (ui design; #4908): no form, so no version to send back.
	v := "0"
	if strings.Contains(sec, "<fieldset") || strings.Contains(sec, "<textarea") || !strings.Contains(sec, "<strong>bot/</strong>") || strings.Contains(sec, `value="save"`) ||
		strings.Contains(sec, `value="server"`) || !strings.Contains(sec, "Only the repository's admins can change these.") {
		t.Fatalf("read-only:\n%s", sec)
	}
	for _, form := range []url.Values{
		{"action": {"save"}, "branch_prefixes": {"bot/\nmore/"}, "v": {v}},
		{"action": {"server"}, "v": {v}, "confirm": {"anything"}},
	} {
		code, _, body := agentsPost(t, c, srv.URL, form)
		if code != http.StatusForbidden || len(hl.savesMade()) != saves || !strings.Contains(agentsSection(t, body), "only the repository&#39;s admins can change") {
			t.Fatalf("%v: %d (%d saves)", form, code, len(hl.savesMade())-saves)
		}
	}
	h.mu.Lock()
	h.octo = "outage"
	h.mu.Unlock()
	if code, _, _ := agentsPost(t, c, srv.URL, url.Values{"action": {"save"}, "branch_prefixes": {"bot/\nmore/"}, "v": {v}}); code != http.StatusServiceUnavailable || len(hl.savesMade()) != saves {
		t.Fatalf("outage: %d (%d saves)", code, len(hl.savesMade())-saves)
	}
	if got := ownDetection(hl); !slices.Equal(got.BranchPrefixes, []string{"bot/"}) {
		t.Fatalf("changed: %+v", got)
	}
}

// With settings at levels, a repository's own entries are added to the
// server's lists: after adding bot/, a claude/ branch still counts as an
// agent's in the merge decision, and bot/ now does too.
func TestAgentPRsAddToTheServers(t *testing.T) {
	t.Parallel()

	srv, app, h, _, c := undoSite(t)
	if code, loc, _ := agentsPost(t, c, srv.URL, url.Values{"action": {"save"}, "branch_prefixes": {"bot/"}}); code != http.StatusSeeOther {
		t.Fatalf("save: %d %s", code, loc)
	}
	for _, ref := range []string{"claude/x", "bot/x"} {
		h.mu.Lock()
		h.ref = ref
		h.mu.Unlock()
		app.forgetMerge("acme/app")
		app.forgetPR("acme/app", 42)
		f, err := app.prFacts(context.Background(), "acme/app", 42)
		if err != nil || !f.ByAgent {
			t.Errorf("%s: by an agent %v (%v)", ref, f.ByAgent, err)
		}
	}
}

// Undo after adding entries takes them off again: looser, so it asks with
// "Looser:" first, then clears the repository's own entries.
func TestAgentPRsUndo(t *testing.T) {
	t.Parallel()

	srv, _, _, hl, c := undoSite(t)
	_, loc, _ := agentsPost(t, c, srv.URL, url.Values{"action": {"save"}, "branch_prefixes": {"bot/"}})
	_, page := get(t, c, srv.URL+loc)
	f := undoFields(page)
	code, loc := undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", f)
	if code != http.StatusSeeOther || !strings.Contains(loc, "?undo=agent_detection") || len(ownDetection(hl).BranchPrefixes) != 1 {
		t.Fatalf("undo: %d %s %+v", code, loc, ownDetection(hl))
	}
	_, page = get(t, c, srv.URL+loc)
	use := undoFields(page)
	if !strings.Contains(page, "Looser:") || len(use.Get("confirm")) != 64 {
		t.Fatalf("no question:\n%s", page)
	}
	if code, loc = undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", use); code != http.StatusSeeOther || len(ownDetection(hl).BranchPrefixes) != 0 {
		t.Fatalf("use it: %d %s %+v", code, loc, ownDetection(hl))
	}
	if _, page = get(t, c, srv.URL+loc); !strings.Contains(page, "Saved: Which pull requests come from agents: branches bot/ → none added") {
		t.Fatalf("after the undo:\n%s", page)
	}
}

// undoPerHourSite is undoSite with the organization's merges per hour at
// 5 and the repository's own at 2, saved last (Saved: … · Undo puts the
// organization's 5 back, which is looser).
func undoPerHourSite(t *testing.T) (*httptest.Server, *histLevels, *http.Client, string) {
	t.Helper()
	srv, _, hl, c, loc := undoPerHourSiteApp(t)
	return srv, hl, c, loc
}

// undoPerHourSiteApp is undoPerHourSite with its Server.
func undoPerHourSiteApp(t *testing.T) (*httptest.Server, *Server, *histLevels, *http.Client, string) {
	t.Helper()
	srv, app, _, hl, c := undoSite(t)
	hl.fakeLevels.set(&hl.fakeLevels.org, levelsOrg, levels.MaxPerHour, levels.Entry{Value: 5})
	if _, err := hl.Save(context.Background(), levelsRepo, store.Who{Login: "octo", ID: "1"}, []store.Change{{Setting: levels.MaxPerHour, Op: store.SetValue, Value: 2}}); err != nil {
		t.Fatal(err)
	}
	_, page := get(t, c, srv.URL+"/r/acme/app/rules?saved=all&changed="+string(levels.MaxPerHour))
	f := undoFields(page)
	if f.Get("setting") != string(levels.MaxPerHour) || f.Get("confirm") != "" {
		t.Fatalf("no Undo for merges per hour (%v):\n%s", f, page)
	}
	code, loc := undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", f)
	if code != http.StatusSeeOther || !strings.Contains(loc, "?undo="+string(levels.MaxPerHour)+"&v=") {
		t.Fatalf("undo: %d %s", code, loc)
	}
	return srv, app, hl, c, loc
}

// undoPerHourLine is the "Looser:" line of undoPerHourSite's undo: the
// words a normal save of the same value shows (#4516).
const undoPerHourLine = "Looser: merges per hour was 2 an hour (from this repository), now 5 an hour (from organization acme)."

// perHourOwn is the repository's own merges per hour, or nil.
func perHourOwn(hl *histLevels) any {
	hl.fakeLevels.mu.Lock()
	defer hl.fakeLevels.mu.Unlock()
	return hl.fakeLevels.repo.Level.Settings[levels.MaxPerHour].Value
}

// An undo of a setting other than the merge rules that puts back a looser
// value (levels.LooserThan) asks with its "Looser:" line first, and "Use
// it" saves it.
func TestSavedLineUndoLooserSetting(t *testing.T) {
	t.Parallel()

	srv, hl, c, loc := undoPerHourSite(t)
	saves := len(hl.savesMade())
	_, page := get(t, c, srv.URL+loc)
	const line = undoPerHourLine
	use := undoFields(page)
	if !strings.Contains(page, line) || use.Get("confirm") != undoKey([]string{line}) || len(hl.savesMade()) != saves || perHourOwn(hl) != 2 {
		t.Fatalf("no question (%v):\n%s", use, page)
	}
	if code, loc := undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", use); code != http.StatusSeeOther || !strings.Contains(loc, "?saved=undo&changed="+string(levels.MaxPerHour)) {
		t.Fatalf("use it: %d %s", code, loc)
	}
	if v := perHourOwn(hl); v != nil {
		t.Errorf("the repository still has its own merges per hour: %v", v)
	}
}

// A looser change at the organization's level between the question and
// "Use it" changes the "Looser:" lines: "Use it" then saves nothing and the
// question comes back with the new line (#3268).
func TestSavedLineUndoAsksAgainWhenAboveChanged(t *testing.T) {
	t.Parallel()

	srv, hl, c, loc := undoPerHourSite(t)
	_, page := get(t, c, srv.URL+loc)
	use := undoFields(page)
	if !strings.Contains(page, undoPerHourLine) || use.Get("confirm") != undoKey([]string{undoPerHourLine}) {
		t.Fatalf("no question (%v):\n%s", use, page)
	}
	hl.fakeLevels.set(&hl.fakeLevels.org, levelsOrg, levels.MaxPerHour, levels.Entry{Value: 9})
	saves := len(hl.savesMade())
	code, loc := undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", use)
	if code != http.StatusSeeOther || !strings.Contains(loc, "?undo="+string(levels.MaxPerHour)+"&v="+use.Get("v")) {
		t.Fatalf("use it after the change above: %d %s", code, loc)
	}
	if n := len(hl.savesMade()); n != saves || perHourOwn(hl) != 2 {
		t.Fatalf("saved %d times with lines not shown; own now %v", n-saves, perHourOwn(hl))
	}
	_, page = get(t, c, srv.URL+loc)
	const now = "Looser: merges per hour was 2 an hour (from this repository), now 9 an hour (from organization acme)."
	again := undoFields(page)
	if !strings.Contains(page, now) || strings.Contains(page, "now 5 an hour") || again.Get("confirm") != undoKey([]string{now}) {
		t.Fatalf("question not shown again with the new line (%v):\n%s", again, page)
	}
	// "Use it" on the new question saves.
	if code, _ := undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", again); code != http.StatusSeeOther || perHourOwn(hl) != nil {
		t.Fatalf("use it on the new question: %d, own %v", code, perHourOwn(hl))
	}
}

// racingLevels is histLevels where someone else saves the repository's
// merges per hour just after each save of the merge rules, as two people
// saving at the same moment.
type racingLevels struct {
	*histLevels
}

func (r racingLevels) Save(ctx context.Context, level levels.Ref, who store.Who, changes []store.Change) (int64, error) {
	v, err := r.histLevels.Save(ctx, level, who, changes)
	if err != nil || !slices.ContainsFunc(changes, func(c store.Change) bool { return c.Setting == levels.Merge }) {
		return v, err
	}
	r.fakeLevels.mu.Lock()
	at := r.fakeLevels.repo.Version(levels.MaxPerHour)
	r.fakeLevels.mu.Unlock()
	if _, err := r.histLevels.Save(ctx, level, store.Who{Login: "someone-else", ID: "77"}, []store.Change{{Setting: levels.MaxPerHour, Op: store.SetValue, Value: 3, Version: at}}); err != nil {
		return 0, err
	}
	return v, nil
}

func (r racingLevels) SaveAsServer(ctx context.Context, level levels.Ref, changes []store.Change) (int64, error) {
	return r.Save(ctx, level, store.ServerWho, changes)
}

// Another person's save at the same moment is not named in "Saved: … ·
// Undo": the line and its Undo are only for what this save wrote (#3268).
func TestSavedLineNamesOnlyThisSave(t *testing.T) {
	t.Parallel()

	srv, app, _, hl, c := undoSite(t)
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return racingLevels{hl} })
	code, loc := undoPick(t, c, srv.URL, "people_approve", nil)
	if code != http.StatusSeeOther || !strings.Contains(loc, "&changed=merge#") || strings.Contains(loc, string(levels.MaxPerHour)) {
		t.Fatalf("pick: %d %s", code, loc)
	}
	if perHourOwn(hl) != 3 {
		t.Fatalf("the other save wasn't made: %v", perHourOwn(hl))
	}
	_, page := get(t, c, srv.URL+loc)
	f := undoFields(page)
	if !strings.Contains(page, "Saved: Careful → Only people approve") || strings.Contains(page, "Merges per hour") ||
		f.Get("setting") != "merge" || len(undoForm.FindAllString(page, -1)) != 1 {
		t.Fatalf("Saved line (%v):\n%s", f, page)
	}
}

// changedQuery names only the settings the save wrote, whatever else moved
// meanwhile (Save all uses it too).
func TestChangedQueryOnlyWritten(t *testing.T) {
	t.Parallel()

	before := map[levels.Setting]int64{levels.Merge: 1, levels.MaxPerHour: 1}
	after := map[levels.Setting]int64{levels.Merge: 2, levels.MaxPerHour: 3, levels.Label: 4}
	if got := changedQuery(before, after, []levels.Setting{levels.Merge}); got != "&changed=merge" {
		t.Errorf("wrote merge: %q", got)
	}
	if got := changedQuery(before, after, nil); got != "" {
		t.Errorf("wrote nothing: %q", got)
	}
	if got := changedQuery(before, after, []levels.Setting{levels.Label, levels.Merge, levels.Mode}); got != "&changed=label,merge" {
		t.Errorf("wrote label, merge, mode: %q", got)
	}
}

// Every number in Rules › Advanced is the one stepper, with the value saved
// shown in the box, its range from the server's limits in the hint, and
// − / + around it (none disabled: the form around them isn't; at an end,
// marked aria-disabled). Saving doesn't change: the form's Save sends them.
func TestRulesAdvancedSteppers(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.MinAgents, st.TargetMergeHours, st.ClaimMinutes, st.PlannerDaily, st.ImproverDaily = 1, 3.5, 90, 7, 8
	}); err != nil {
		t.Fatal(err)
	}
	_, b := get(t, noFollow(), site.URL+"/r/acme/app/rules?open=more")
	for _, n := range []struct{ name, value, min, max, step, label string }{
		{"target_merge_hours", "3.5", strconv.FormatFloat(settings.MinMergeHours, 'f', -1, 64), strconv.FormatFloat(settings.MaxMergeHours, 'f', -1, 64), "0.25", "Aim to merge within (hours)"},
		{"claim_minutes", "90", strconv.Itoa(settings.MinClaimMinutes), strconv.Itoa(settings.MaxClaimMinutes), "1", "Take a task back after (minutes without news)"},
		{"planner_daily", "7", "1", "50", "1", "Most planner starts a day"},
		{"improver_daily", "8", "1", "50", "1", "Most improver starts a day"},
	} {
		st := stepperOf(b, n.name)
		box := `<input type="number" name="` + n.name + `" value="` + n.value + `" id="` + n.name + `" min="` + n.min + `" max="`
		for _, want := range []string{`aria-label="One less: ` + n.label + `">−</button>`, box, `step="` + n.step + `"`, `form="rules-form"`,
			`aria-label="One more: ` + n.label + `">+</button>`, `<span class="hint" id="` + n.name + `-range">` + n.min + ` to `} {
			if !strings.Contains(st, want) {
				t.Errorf("%s: missing %q in\n%s", n.name, want, st)
			}
		}
		if n.max != "" && !strings.Contains(st, `max="`+n.max+`"`) {
			t.Errorf("%s: range isn't up to %s:\n%s", n.name, n.max, st)
		}
		if formDisabled(st) {
			t.Errorf("%s: a button is disabled:\n%s", n.name, st)
		}
	}
	// A name with no stepper fails to draw, rather than a box that saves
	// nothing.
	if _, err := (settingsForm{}).Stepper("max_agnets"); err == nil {
		t.Error("an unknown stepper was drawn")
	}
}

// One stepper markup: Agents › How much, Customize and Rules › Advanced draw
// their numbers with the "stepper" block, and none of them types a number
// box of its own.
func TestOneStepperMarkup(t *testing.T) {
	t.Parallel()

	for _, f := range []string{"customize.html", "settings.html", "rules.html"} {
		b, err := os.ReadFile("templates/" + f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), `{{template "stepper" `) {
			t.Errorf("%s doesn't use the stepper block", f)
		}
		if strings.Contains(string(b), `type="number"`) {
			t.Errorf("%s draws a number box of its own", f)
		}
	}
}

// #2932: "Under the rules above" (the rules are above the pull requests),
// "Require Mergepace's check" is not a second heading beside its row, and
// "Stop using Mergepace" is a link at the bottom of More settings, after the
// Save bar, not a button.
func TestRulesPolishWording(t *testing.T) {
	t.Parallel()

	srv, _, _ := mergeSite(t)
	b := getPage(t, srv.URL)
	if strings.Contains(b, "rules below") {
		t.Errorf("a line still says the rules are below:\n%s", b)
	}
	if strings.Contains(b, "<h3>Require Mergepace's check</h3>") {
		t.Error("Require Mergepace's check is shown as a second heading")
	}
	stop := `<a href="/r/acme/app/stop">Stop using Mergepace</a>`
	i, j := strings.Index(b, `id="save-bar"`), strings.Index(b, stop)
	if j < 0 || i < 0 || j < i || strings.Contains(b, `class="button danger" href="/r/acme/app/stop"`) {
		t.Errorf("Stop using Mergepace isn't a link after the Save bar (%d, %d)", i, j)
	}
}

// A choice setting's undo line uses the option's own title, not the saved
// word with underscores removed (#3271).
func TestUndoValueTextUsesOptionTitles(t *testing.T) {
	t.Parallel()
	mode, _ := levels.Lookup(levels.Mode)
	stop, _ := levels.Lookup(levels.StopAfterBreak)
	for _, c := range []struct {
		d    levels.Def
		v    string
		want string
	}{
		{mode, "hand_out_work", "Hand out work"},
		{mode, "watch_only", "Watch only"},
		{stop, "until_person", "stop until a person resumes it"},
		{stop, "off", "don't stop"},
	} {
		if got := undoValueText(c.d, c.v); got != c.want {
			t.Errorf("%s %q: got %q, want %q", c.d.Name, c.v, got, c.want)
		}
	}
}

// branchSection is "Branch names" on page.
func branchSection(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `id="branch-names"`)
	if i < 0 {
		t.Fatalf("no branch names section:\n%s", page)
	}
	j := strings.Index(page[i:], "</section>")
	return page[i : i+j]
}

// branchPost sends the Branch names fields with the version the page shows.
func branchPost(t *testing.T, c *http.Client, site string, form url.Values) (int, string, string) {
	t.Helper()
	if !form.Has("v") {
		_, page := get(t, c, site+"/r/acme/app/rules?open=more")
		m := agentsVersionField.FindStringSubmatch(branchSection(t, page))
		if m == nil {
			t.Fatalf("no version:\n%s", branchSection(t, page))
		}
		form.Set("v", m[1])
	}
	return agentsPost(t, c, site, form)
}

// ownBranch is the repository's own pattern and types at its level.
func ownBranch(hl *histLevels) (string, map[string]string) {
	hl.fakeLevels.mu.Lock()
	defer hl.fakeLevels.mu.Unlock()
	if hl.fakeLevels.repo == nil {
		return "", nil
	}
	set := hl.fakeLevels.repo.Level.Settings
	name, _ := set[levels.BranchName].Value.(string)
	types, _ := set[levels.BranchTypes].Value.(map[string]string)
	return name, types
}

// Branch names shows the server's pattern as its placeholder with "From
// server" and an example; a save reads back in the fields, in the example
// and in the Saved line, and Undo puts it back.
func TestBranchNamesSaveExampleAndUndo(t *testing.T) {
	t.Parallel()

	srv, app, _, hl, c := undoSite(t)
	_, page := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	sec := branchSection(t, page)
	if !strings.Contains(sec, "From server.") || !strings.Contains(sec, `placeholder="{type}/{issue}-{slug}"`) ||
		!strings.Contains(sec, "e.g. <code>fix/123-login-page-shows-an-error</code>") || !strings.Contains(sec, "no open task to use") ||
		strings.Contains(sec, "disabled") || !strings.Contains(sec, `value="branch_save"`) || strings.Contains(sec, `value="branch_server"`) {
		t.Fatalf("defaults:\n%s", sec)
	}
	code, loc, _ := branchPost(t, c, srv.URL, url.Values{"action": {"branch_save"}, "branch_name": {"{issue}-{slug}"}, "branch_types": {"enhancement: feat\r\nPolish:: style"}})
	if code != http.StatusSeeOther || loc != "/r/acme/app/rules?saved=agents&open=agents&changed=branch_name,branch_types#saved-line" {
		t.Fatalf("save: %d %s", code, loc)
	}
	name, types := ownBranch(hl)
	if name != "{issue}-{slug}" || !maps.Equal(types, map[string]string{"enhancement": "feat", "Polish:": "style"}) {
		t.Fatalf("saved: %q %v", name, types)
	}
	cfg, err := app.configChecked(context.Background(), "acme/app")
	if err != nil || cfg.Agents.BranchName != "{issue}-{slug}" || cfg.Agents.BranchTypes["Polish:"] != "style" {
		t.Fatalf("in force: %+v %v", cfg.Agents, err)
	}
	_, page = get(t, c, srv.URL+loc)
	sec = branchSection(t, page)
	if !strings.Contains(page, "Saved: 2 changes") || !strings.Contains(sec, `value="{issue}-{slug}"`) || !strings.Contains(sec, "Polish:: style") ||
		!strings.Contains(sec, "e.g. <code>123-login-page-shows-an-error</code>") || strings.Contains(sec, "From server.") || !strings.Contains(sec, `value="branch_server"`) {
		t.Fatalf("read back:\n%s", sec)
	}
	// "Use the server's value" clears both.
	code, loc, _ = branchPost(t, c, srv.URL, url.Values{"action": {"branch_server"}})
	if name, types = ownBranch(hl); code != http.StatusSeeOther || name != "" || len(types) != 0 {
		t.Fatalf("server's value: %d %s %q %v", code, loc, name, types)
	}
	// One setting changed: the Saved line says X → Y with Undo.
	code, loc, _ = branchPost(t, c, srv.URL, url.Values{"action": {"branch_save"}, "branch_name": {"{type}/{task}"}})
	if code != http.StatusSeeOther || !strings.HasSuffix(loc, "changed=branch_name#saved-line") {
		t.Fatalf("one change: %d %s", code, loc)
	}
	_, page = get(t, c, srv.URL+loc)
	if !strings.Contains(page, "Saved: Branch name: {type}/{issue}-{slug} → {type}/{task}") {
		t.Fatalf("no Saved line:\n%s", page)
	}
	f := undoFields(page)
	if f.Get("setting") != "branch_name" {
		t.Fatalf("no Undo: %v", f)
	}
	if code, loc := undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", f); code != http.StatusSeeOther {
		t.Fatalf("undo: %d %s", code, loc)
	}
	if name, _ = ownBranch(hl); name != "" {
		t.Fatalf("after undo: %q", name)
	}
}

// A pattern or type that can't be used saves nothing and says why under its
// own field, keeping what was typed.
func TestBranchNamesRefused(t *testing.T) {
	t.Parallel()

	srv, _, _, hl, c := undoSite(t)
	saves := len(hl.savesMade())
	for _, tc := range []struct {
		form url.Values
		want string
		in   string
	}{
		{url.Values{"branch_name": {"{type}/{slug}"}}, "Nothing was saved. The pattern must have {issue} or {task}", `value="{type}/{slug}"`},
		{url.Values{"branch_name": {"{nope}-{issue}"}}, "{nope} is not a placeholder", `value="{nope}-{issue}"`},
		{url.Values{"branch_name": {"{issue}"}, "branch_types": {"enhancement: Feat!"}}, "must be 1 to 20 characters", "enhancement: Feat!"},
		{url.Values{"branch_name": {"{issue}"}, "branch_types": {"enhancement"}}, "needs a type after a colon", ">enhancement</textarea>"},
	} {
		tc.form.Set("action", "branch_save")
		code, _, body := branchPost(t, c, srv.URL, tc.form)
		sec := branchSection(t, body)
		if code != http.StatusUnprocessableEntity || !strings.Contains(sec, tc.want) || !strings.Contains(sec, tc.in) || len(hl.savesMade()) != saves {
			t.Fatalf("%v: %d (%d saves)\n%s", tc.form, code, len(hl.savesMade())-saves, sec)
		}
	}
}

// Only admins save; others see the fields disabled and a save is refused,
// whatever the page showed.
func TestBranchNamesNotAdmin(t *testing.T) {
	t.Parallel()

	srv, _, h, hl, c := undoSite(t)
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	saves := len(hl.savesMade())
	_, page := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	sec := branchSection(t, page)
	if strings.Contains(sec, "<fieldset") || strings.Contains(sec, "<input") || strings.Contains(sec, `value="branch_save"`) || !strings.Contains(sec, "Only the repository's admins can change these.") {
		t.Fatalf("read-only:\n%s", sec)
	}
	v := "0"
	code, _, body := agentsPost(t, c, srv.URL, url.Values{"action": {"branch_save"}, "branch_name": {"{issue}"}, "v": {v}})
	if code != http.StatusForbidden || len(hl.savesMade()) != saves || !strings.Contains(branchSection(t, body), "only the repository&#39;s admins can change branch names") {
		t.Fatalf("refused: %d (%d saves)", code, len(hl.savesMade())-saves)
	}
}

// A save from a page that is out of date saves nothing.
func TestBranchNamesStale(t *testing.T) {
	t.Parallel()

	srv, _, _, hl, c := undoSite(t)
	_, page := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	v := agentsVersionField.FindStringSubmatch(branchSection(t, page))[1]
	if code, _, _ := branchPost(t, c, srv.URL, url.Values{"action": {"branch_save"}, "branch_name": {"{issue}"}}); code != http.StatusSeeOther {
		t.Fatalf("first save: %d", code)
	}
	code, _, body := branchPost(t, c, srv.URL, url.Values{"action": {"branch_save"}, "branch_name": {"{task}"}, "v": {v}})
	if name, _ := ownBranch(hl); code != http.StatusConflict || name != "{issue}" || !strings.Contains(branchSection(t, body), "these changed since you opened the page") {
		t.Fatalf("stale: %d %q", code, name)
	}
}
