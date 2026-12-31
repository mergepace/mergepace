package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stuck"
)

// The whole app, pressed: every form on every page, in every world below,
// is sent as the browser sends it. No press may crash, reach a page that
// isn't there, be refused without words, or leave the page exactly as it
// was with nothing said (a dead button). A new page or button is covered by
// itself once pressPages opens it.

// pressWorld is one way the app can be: who looks, what the repository has
// in it and how the server is set up. make builds a new one.
type pressWorld struct {
	name string
	make func(t *testing.T) (*httptest.Server, *http.Client)
	// few leaves out the buttons no other world changes (Customize's).
	few bool
}

// pressPages are the pages whose forms are pressed.
var pressPages = []string{
	"/", "/r/acme/app/today", "/r/acme/app/today?away=1", "/r/acme/app/live", "/r/acme/app/tasks", "/r/acme/app/tasks?add=1", "/r/acme/app/tasks?open=acme/app/task/%2350", "/r/acme/app/tasks?open=webhook", "/r/acme/app/tasks?open=z_first", "/r/acme/app/tasks?open=trackers",
	"/r/acme/app/task/%2341", "/r/acme/app/task/%2350", "/r/acme/app/pr/42",
	"/r/acme/app/agents", "/r/acme/app/agents?open=builders", "/r/acme/app/agents?open=reviewers", "/r/acme/app/agents?open=qa", "/r/acme/app/agents?open=security", "/r/acme/app/agents?open=sorter",
	"/r/acme/app/agents?open=connections", "/r/acme/app/agents?open=addagent", "/r/acme/app/agents?open=addagent&where=ci", "/r/acme/app/agents?open=addagent&where=computer", "/r/acme/app/agents?open=keys",
	"/r/acme/app/agents?open=z_known", "/r/acme/app/agents?open=z_team", "/r/acme/app/agents?open=budget", "/r/acme/app/agents?open=helper",
	"/r/acme/app/merging", "/r/acme/app/merging?open=level", "/r/acme/app/merging?open=folders", "/r/acme/app/merging?open=flaky", "/r/acme/app/merging?open=broken", "/r/acme/app/merging?open=approval", "/r/acme/app/merging?open=enforce", "/r/acme/app/merging?open=eng", "/r/acme/app/merging?open=notests", "/r/acme/app/merging/rules",
	"/r/acme/app/knowledge", "/r/acme/app/knowledge?open=addrule", "/r/acme/app/knowledge?open=docs2", "/r/acme/app/knowledge?open=z_address", "/r/acme/app/knowledge?open=addrule&text=Never+log+emails", "/r/acme/app/knowledge?open=dec", "/r/acme/app/knowledge?open=r2",
	"/r/acme/app/knowledge?open=z_packs", "/r/acme/app/knowledge?open=code", "/r/acme/app/knowledge?open=files", "/r/acme/app/report", "/r/acme/app/report?open=rp1", "/r/acme/app/report?open=rp2", "/r/acme/app/report?open=rp3", "/r/acme/app/report?open=rp4", "/r/acme/app/report?open=rp5", "/r/acme/app/report?open=rp6", "/r/acme/app/report?open=rp7", "/r/acme/app/report/activity", "/r/acme/app/security", "/r/acme/app/digest",
	"/settings", "/settings?repo=acme/app", "/settings?repo=acme/app&open=told", "/settings?repo=acme/app&open=changes", "/settings?repo=acme/app&open=setup", "/settings?repo=acme/app&open=leave", "/settings?open=signin", "/settings?open=delme", "/needs", "/connect", "/start",
	"/w/acme", "/w/acme?open=group", "/w/acme/projects", "/w/acme?open=newws", "/w/acme/people", "/w/acme/people?open=people", "/w/acme/people?open=sso", "/w/acme/settings", "/w/acme/settings?open=ws4",
	"/w/acme/defaults", "/w/acme/defaults?open=atonce", "/w/acme/knowledge?open=addrule", "/w/acme/knowledge?open=d5", "/w/acme/defaults?open=defaults", "/w/acme/model-key",
	"/w/acme/p/" + apiProjectID,
	"/login", "/dev/parts",
}

// everyStuck is one Stuck now item of each kind.
func everyStuck(now time.Time) []stuckLine {
	var items []stuck.Item
	for i, k := range stuck.Kinds {
		it := stuck.Item{Kind: k, Ref: fmt.Sprintf("PR #%d", 60+i), Since: now.Add(-3 * time.Hour), Why: "Changes were asked 3 h ago, and nothing has been pushed since.", Fix: "Look at it."}
		switch k {
		case stuck.NeedsAnswer, stuck.QuestionSettled, stuck.Held, stuck.WaitingDone, stuck.NoAgent, stuck.PathsUnread, stuck.WaitingNotTask, stuck.TaskDoneElsewhere, stuck.IssueDoneElsewhere, stuck.ClaimQuiet, stuck.HandoffPending:
			it.Ref = fmt.Sprintf("#%d", 60+i)
		case stuck.MainRed:
			it.Ref = "main"
		case stuck.NoMerges, stuck.CINotStarted, stuck.StartBlocked, stuck.NoCI:
			it.Ref = "acme/app"
		}
		if k == stuck.CIStopped {
			it.RunAgain, it.Ref = true, "PR #9"
		}
		if k == stuck.QuestionSettled {
			it.RemoveLabel = "needs-answer"
		}
		if k == stuck.StartBlocked {
			it.Refs, it.Fix = []string{"PR #61", "PR #62"}, stuck.NoReviewerFix
		}
		if k == stuck.FlakyTest {
			it.Copy = "Fix the flaky test TestA."
		}
		items = append(items, it)
	}
	lines := stuckLines(changeLinks{Web: "https://github.com"}, "acme/app", items)
	lines = append(lines, stuckLine{Item: stuck.Item{Kind: stuck.Held, Ref: "#95", Since: now, Why: "#95 is set aside after 3 review rounds"}, SetAside: "#95", Rounds: 3})
	return lines
}

// signedInWorld is a repository with a lot going on, looked at by octo with
// permission perm; tune changes it further.
func signedInWorld(name, perm string, tune func(*testing.T, *Server)) pressWorld {
	return pressWorld{few: name != "admin", name: name, make: func(t *testing.T) (*httptest.Server, *http.Client) {
		srv, app, c, _, _ := proposalsServer(t, perm)
		now := time.Now()
		app.Launch.Store = &decisionsFake{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{
			"l-1": {ID: "l-1", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder},
			"l-2": {ID: "l-2", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleReviewer, Paused: true},
		}}}
		app.Launch.Kick = func(string) {}
		app.Launch.Sealer, _ = secret.NewSealer(testKey)
		app.Launch.Kinds = new(launcher.Registry)
		app.Launch.Kinds.Register(&launcher.Fake{KindName: "webhook"})
		flakyReds(app, now, 2, 3)
		app.Router.Leases.Grant("acme/app", "octo/builder-a", "#50", []string{"a.go"}, time.Hour, now) //nolint:errcheck
		seedLive(app, "acme/app", true, now, liveData{Repo: "acme/app", Stuck: everyStuck(now)}, false)
		if tune != nil {
			tune(t, app)
		}
		return srv, c
	}}
}

// workspaceWorld is a workspace with a project, looked at by octo, its admin
// unless tune says otherwise.
func workspaceWorld(name string, tune func(*levelPageSite)) pressWorld {
	return pressWorld{few: name != "admin", name: name, make: func(t *testing.T) (*httptest.Server, *http.Client) {
		o, _ := newProjectPageSite(t)
		if tune != nil {
			tune(o)
		}
		leases, _ := lease.Open("")
		cfg := o.app.Config
		o.app.Router = &route.Router{Src: o.app.GitHub, Leases: leases, Config: cfg, Now: time.Now}
		o.app.Settings = &settings.Store{Base: cfg}
		o.app.jobs = map[string]*job{} // as New makes it: Report reads in the background
		o.gh("/repos/acme/app", `{"id":9,"name":"app","full_name":"acme/app","default_branch":"main","owner":{"login":"acme","id":50},"permissions":{"admin":true,"push":true,"pull":true}}`)
		srv := mountApp(t, newSite(), o.app)
		c := noFollow()
		c.Jar, _ = cookiejar.New(nil)
		u, _ := url.Parse(srv.URL)
		c.Jar.SetCookies(u, o.signedIn(httptest.NewRequest(http.MethodGet, "/", nil)).Cookies())
		return srv, c
	}}
}

func pressWorlds() []pressWorld {
	return []pressWorld{
		signedInWorld("admin", "admin", nil),
		signedInWorld("writer", "write", nil),
		signedInWorld("reader", "read", nil),
		signedInWorld("no agents can start", "admin", func(_ *testing.T, app *Server) { app.Launch.Store, app.Launch.Kick = nil, nil }),
		signedInWorld("no key to open secrets", "admin", func(_ *testing.T, app *Server) { app.Launch.Sealer = nil }),
		signedInWorld("settings not kept by level", "admin", func(_ *testing.T, app *Server) {
			app.UseLevels(func(context.Context) bool { return false }, func() LevelsStore { return nil })
		}),
		signedInWorld("the database is down", "admin", func(_ *testing.T, app *Server) {
			app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return nil })
			app.Launch.Store = &decisionsFake{fakeLaunchers: &fakeLaunchers{}, err: errors.New("the database is down")}
		}),
		signedInWorld("GitHub is down", "admin", func(t *testing.T, app *Server) {
			gone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
			}))
			t.Cleanup(gone.Close)
			dead := &github.Client{BaseURL: gone.URL, HTTP: githubtest.HTTP(gone)}
			app.GitHub, app.Router.Src = dead, dead
		}),
		signedInWorld("GitHub's limit is used up", "admin", func(t *testing.T, app *Server) {
			gone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(30*time.Minute).Unix(), 10))
				http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
			}))
			t.Cleanup(gone.Close)
			out := &github.Client{BaseURL: gone.URL, HTTP: githubtest.HTTP(gone)}
			app.GitHub, app.Router.Src = out, out
		}),
		signedInWorld("Watch only", "admin", func(_ *testing.T, app *Server) {
			app.Settings.Base.Mode, app.Router.Config.Mode = config.ModeWatchOnly, config.ModeWatchOnly
		}),
		signedInWorld("every source of tasks", "admin", func(_ *testing.T, app *Server) {
			on := []string{config.SourceBuiltin, "github"}
			app.Settings.Base.Tasks.Sources, app.Router.Config.Tasks.Sources = on, on
		}),
		signedInWorld("everything paused", "admin", pausedWorld),
		signedInWorld("away", "admin", awayWorld),
		signedInWorld("locked by the workspace", "admin", lockedWorld),
		workspaceWorld("workspace admin", nil),
		workspaceWorld("workspace member", func(o *levelPageSite) { o.role(acmeMember, http.StatusOK) }),
		{name: "signed out", make: func(t *testing.T) (*httptest.Server, *http.Client) {
			srv, _, _, _, _ := proposalsServer(t, "admin")
			return srv, noFollow()
		}},
		{name: "no sign-in, busy", make: func(t *testing.T) (*httptest.Server, *http.Client) {
			u := filledSite(t)
			return &httptest.Server{URL: u}, noFollow()
		}},
		{name: "no sign-in, new", make: func(t *testing.T) (*httptest.Server, *http.Client) { return appServer(t, "mergepace-x"), noFollow() }},
	}
}

// appButton is one button of a form on a page, with what it sends.
type appButton struct {
	page, action, label string
	aria                string // its aria-label, "" without one
	hx                  bool
	target              string // the element an htmx answer replaces, by its id
	fields              url.Values
}

func (f appButton) String() string {
	return fmt.Sprintf("%s › %q → %s %.120s", f.page, f.label, f.action, f.fields.Encode())
}

var (
	partRE   = regexp.MustCompile(`hx-get="(/[^"]*)"`)
	linkRE   = regexp.MustCompile(`href="(/(?:r/acme/app|w/acme)[^"#]*)`)
	valsRE   = regexp.MustCompile(`hx-vals='([^']*)'`)
	formRE   = regexp.MustCompile(`(?s)<form\b([^>]*)>(.*?)</form>`)
	fieldRE  = regexp.MustCompile(`(?s)<(input|button)\b([^>]*)>|<select\b([^>]*)>(.*?)</select>|<textarea\b([^>]*)>(.*?)</textarea>`)
	attrRE   = regexp.MustCompile(`([a-zA-Z-]+)(?:="([^"]*)")?`)
	optionRE = regexp.MustCompile(`<option\b([^>]*)>`)
	buttonRE = regexp.MustCompile(`(?s)<button\b([^>]*)>(.*?)</button>`)
	tagRE    = regexp.MustCompile(`(?s)<script.*?</script>|<[^>]*>`)
	numRE    = regexp.MustCompile(`\d+`)
)

func attrsOf(s string) map[string]string {
	out := map[string]string{}
	for _, m := range attrRE.FindAllStringSubmatch(s, -1) {
		if _, had := out[m[1]]; !had {
			out[m[1]] = html.UnescapeString(m[2])
		}
	}
	return out
}

// wordsOf is what a person reads in body.
func wordsOf(body string) string {
	return strings.Join(strings.Fields(html.UnescapeString(tagRE.ReplaceAllString(body, " "))), " ")
}

// formsOf are the buttons of page's posting forms, each with the fields the
// browser sends for it.
//
// A form that saves as soon as a choice changes counts once per choice.
func formsOf(page, body string) []appButton {
	var out []appButton
	outside := map[string][][]string{} // buttons that name their form
	for _, b := range buttonRE.FindAllStringSubmatch(body, -1) {
		if id := attrsOf(b[1])["form"]; id != "" {
			outside[id] = append(outside[id], b)
		}
	}
	for _, m := range formRE.FindAllStringSubmatch(body, -1) {
		a := attrsOf(m[1])
		if !strings.EqualFold(a["method"], "post") {
			continue
		}
		f := appButton{page: page, action: a["action"], hx: a["hx-post"] != "", target: strings.TrimPrefix(a["hx-target"], "#"), fields: url.Values{}}
		onChange := strings.Contains(a["hx-trigger"], "change")
		type choice struct{ name, value, label string }
		var choices []choice
		var vals map[string]string // what a change sends besides the fields
		if v := valsRE.FindStringSubmatch(m[1]); v != nil {
			json.Unmarshal([]byte(html.UnescapeString(v[1])), &vals) //nolint:errcheck
		}
		for _, x := range fieldRE.FindAllStringSubmatch(m[2], -1) {
			switch {
			case x[1] == "input":
				i := attrsOf(x[2])
				_, off := i["disabled"]
				_, on := i["checked"]
				if i["name"] != "" && !off && !on && (i["type"] == "checkbox" || i["type"] == "radio") {
					choices = append(choices, choice{i["name"], i["value"], i["type"]})
				}
				if i["name"] == "" || off || ((i["type"] == "checkbox" || i["type"] == "radio") && !on) || i["type"] == "submit" {
					continue
				}
				f.fields.Add(i["name"], i["value"])
			case x[3] != "" || x[4] != "":
				i, v := attrsOf(x[3]), ""
				for n, o := range optionRE.FindAllStringSubmatch(x[4], -1) {
					oa := attrsOf(o[1])
					if _, sel := oa["selected"]; !sel && n > 0 {
						choices = append(choices, choice{i["name"], oa["value"], "select"})
					}
					if _, sel := oa["selected"]; sel || n == 0 {
						v = oa["value"]
					}
				}
				f.fields.Add(i["name"], v)
			case x[5] != "":
				f.fields.Add(attrsOf(x[5])["name"], html.UnescapeString(x[6]))
			}
		}
		copyOf := func() appButton {
			g := f
			g.fields = url.Values{}
			for k, v := range f.fields {
				g.fields[k] = slices.Clone(v)
			}
			return g
		}
		if onChange {
			for _, ch := range choices {
				g := copyOf()
				g.label = "choose " + ch.name + "=" + ch.value
				for k, v := range vals {
					g.fields.Set(k, v)
				}
				if ch.label == "checkbox" {
					g.fields.Add(ch.name, ch.value)
				} else {
					g.fields.Set(ch.name, ch.value)
				}
				out = append(out, g)
			}
		}
		buttons := buttonRE.FindAllStringSubmatch(m[2], -1)
		if a["id"] != "" {
			buttons = append(buttons, outside[a["id"]]...)
		}
		for _, b := range buttons {
			ba := attrsOf(b[1])
			if _, off := ba["disabled"]; off || (ba["type"] != "" && ba["type"] != "submit") {
				continue
			}
			g := copyOf()
			g.label, g.aria = wordsOf(b[2]), ba["aria-label"]
			if ba["name"] != "" {
				g.fields.Add(ba["name"], ba["value"]) // beside a field of that name, as browsers send it
			}
			if ba["formaction"] != "" {
				g.action = ba["formaction"]
			}
			if ba["hx-post"] != "" {
				g.hx, g.action = true, ba["hx-post"]
				g.target = strings.TrimPrefix(ba["hx-target"], "#")
			}
			out = append(out, g)
		}
	}
	return out
}

// kind is f without its numbers: two rows' same button is pressed once.
func (f appButton) kind() string {
	keys := make([]string, 0, len(f.fields))
	for k := range f.fields {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return numRE.ReplaceAllString(f.action+"|"+f.label+"|"+strings.Join(keys, ","), "#")
}

// cameBack says so when the press's answer took the button away and the
// page, opened again, has it back: what the press did wasn't kept.
func (f appButton) cameBack(t *testing.T, c *http.Client, site, before, answer string) string {
	t.Helper()
	// The same button acts on the same thing: what it sends, less the
	// versions a save checks, which change with every save.
	what := func(g appButton) string {
		v := maps.Clone(g.fields)
		delete(v, "v")
		delete(v, "lv")
		return g.action + "|" + g.label + "|" + v.Encode()
	}
	same := func(g appButton) bool { return what(g) == what(f) }
	if f.page == "/r/acme/app/merging/rules" || strings.Contains(answer, "Looser:") {
		return "" // a draft until Save, and a question first: nothing is saved yet
	}
	if slices.ContainsFunc(formsOf(f.page, answer), same) || !strings.Contains(answer, "<form") {
		return ""
	}
	if _, page := openPage(t, c, site, f.page); slices.ContainsFunc(formsOf(f.page, page), same) {
		return fmt.Sprintf("came back: the answer took the button away, and the page has it again: %.200q", wordsOf(answer))
	}
	return ""
}

// mostPages bounds how many pages one world opens.
const mostPages = 250

// openPage is page as c sees it, following redirects inside the site.
func openPage(t *testing.T, c *http.Client, site, page string) (int, string) {
	t.Helper()
	cc := *c
	cc.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) > 5 || !strings.HasPrefix(r.URL.String(), site) {
			return http.ErrUseLastResponse
		}
		return nil
	}
	resp, err := cc.Get(site + page)
	if err != nil {
		t.Fatalf("GET %s: %v", page, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// press finds f on its page, sends it and says what is wrong with the
// answer, or "". there is false when the page doesn't have it now.
func (f appButton) press(t *testing.T, c *http.Client, site string) (bad string, there bool) {
	t.Helper()
	_, before := openPage(t, c, site, f.page)
	for _, g := range formsOf(f.page, before) {
		if g.kind() == f.kind() {
			return g.send(t, c, site, before), true // with the page's fields now
		}
	}
	return "", false
}

// send posts f, pressed on its page as before shows it, and says what is
// wrong with the answer, or "".
func (f appButton) send(t *testing.T, c *http.Client, site, before string) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+f.action, strings.NewReader(f.fields.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	req.Header.Set("Referer", site+f.page)
	if f.hx {
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", f.target)
	}
	cc := *c
	cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := cc.Do(req)
	if err != nil {
		return "no answer: " + err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	said, code := wordsOf(string(b)), resp.StatusCode
	short := said
	if len(short) > 200 {
		short = short[:200] + "…"
	}
	switch {
	case code == http.StatusInternalServerError || code == http.StatusNotFound || code == http.StatusMethodNotAllowed:
		return fmt.Sprintf("answered %d %q", code, short)
	case code >= 400:
		if len(strings.Fields(said)) < 4 {
			return fmt.Sprintf("refused with %d and no reason: %q", code, short)
		}
		return ""
	case code >= 300 || resp.Header.Get("HX-Redirect") != "" || resp.Header.Get("HX-Refresh") != "":
		to := resp.Header.Get("Location")
		if to == "" {
			to = resp.Header.Get("HX-Redirect")
		}
		if u, err := url.Parse(to); err == nil && to != "" && !u.IsAbs() {
			if got, page := openPage(t, c, site, to); got == http.StatusNotFound || got >= 500 {
				return fmt.Sprintf("sends to %s, which answers %d %.100q", to, got, wordsOf(page))
			}
		}
		return ""
	}
	if f.hx && resp.Header.Get("Cache-Control") != "no-store" && !strings.Contains(string(b), "<html") {
		return "answered in place without Cache-Control: no-store, so the browser may show it again later"
	}
	// Answered in place: something must read differently.
	now := strings.Fields(said)
	was := map[string]bool{}
	for _, w := range strings.Fields(wordsOf(before)) {
		was[w] = true
	}
	if slices.ContainsFunc(now, func(w string) bool { return !was[w] }) {
		return f.cameBack(t, c, site, before, string(b))
	}
	if !strings.Contains(string(b), "<form") || !slices.ContainsFunc(formsOf(f.page, string(b)), func(g appButton) bool {
		return g.kind() == f.kind() && g.fields.Encode() == f.fields.Encode()
	}) {
		return "" // the button is gone, or offers something else now
	}
	return fmt.Sprintf("dead: answered %d, and nothing reads differently: %q", code, short)
}

func TestPressEverything(t *testing.T) {
	t.Parallel()
	for _, w := range pressWorlds() {
		t.Run(w.name, func(t *testing.T) {
			t.Parallel()
			srv, c := w.make(t)
			seen := map[string]bool{}
			var forms []appButton
			pages := slices.Clone(pressPages)
			opened := map[string]bool{}
			for _, p := range pages {
				opened[numRE.ReplaceAllString(p, "#")] = true
			}
			for i := 0; i < len(pages); i++ {
				p := pages[i]
				code, body := openPage(t, c, srv.URL, p)
				if code >= 500 && code != http.StatusServiceUnavailable {
					t.Errorf("%s answered %d: %.200q", p, code, wordsOf(body))
				}
				// What the page links to and the parts it loads later.
				if len(pages) < mostPages {
					for _, re := range []*regexp.Regexp{partRE, linkRE} {
						for _, m := range re.FindAllStringSubmatch(body, -1) {
							to := html.UnescapeString(m[1])
							if k := numRE.ReplaceAllString(to, "#"); !opened[k] && !strings.HasSuffix(to, "/changes") {
								opened[k] = true
								pages = append(pages, to)
							}
						}
					}
				}
				if i >= len(pressPages) && (code == http.StatusNotFound || code == http.StatusMethodNotAllowed) {
					t.Errorf("a page links to %s, which answers %d", p, code)
				}
				for _, f := range formsOf(p, body) {
					if w.few && strings.HasPrefix(p, "/r/acme/app/merging/rules") {
						continue // a draft, the same in every world: the first presses it
					}
					if k := f.kind(); !seen[k] {
						seen[k] = true
						forms = append(forms, f)
					}
				}
			}
			t.Logf("%d pages and parts, %d buttons", len(pages), len(forms))
			for _, f := range forms {
				// One site for as many presses as it takes: a new one only
				// when an earlier press took this button away.
				bad, there := f.press(t, c, srv.URL)
				if !there {
					srv, c = w.make(t)
					bad, _ = f.press(t, c, srv.URL)
				}
				if bad != "" {
					t.Errorf("%s: %s", f, bad)
				}
			}
		})
	}
}
