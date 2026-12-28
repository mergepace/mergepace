package web

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// fakeRefs is the references part of the database, in memory.
type fakeRefs struct {
	LauncherStore
	mu     sync.Mutex
	repo   []store.StoredReference
	server []store.StoredReference
	held   int64
	taken  []int64
	by     []store.Who  // who accepted each of taken
	at     []levels.Ref // the audit level of each of taken
}

func (f *fakeRefs) References(_ context.Context, level, _ string) ([]store.StoredReference, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if level == store.RefLevelServer {
		return append([]store.StoredReference(nil), f.server...), nil
	}
	return append([]store.StoredReference(nil), f.repo...), nil
}

func (f *fakeRefs) ReferencesHeld(context.Context, string, string) (int64, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held, "acme", nil
}

func (f *fakeRefs) AcceptReference(_ context.Context, id int64, pin string, by store.Who, level levels.Ref) (store.StoredReference, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, r := range f.repo {
		if r.ID == id {
			if r.HeldPin == "" || r.HeldPin != pin {
				return r, false, nil
			}
			r.Pin, r.PinnedText, r.HeldPin, r.HeldText, r.State = r.HeldPin, r.HeldText, "", "", agentrules.StatePinned
			f.repo[i] = r
			f.taken, f.by, f.at = append(f.taken, id), append(f.by, by), append(f.at, level)
			return r, true, nil
		}
	}
	return store.StoredReference{}, false, nil
}

var knowledgePanelRe = regexp.MustCompile(`/panel/((?:rule|doc|r1|check)\.[^"?]+)"`)

// agentRulesGet is all Knowledge says of the rules agents are told and their
// documents: the panels that add one, the page, and the panel of each rule and
// document, with query (such as &changes=7) added. The status is the page's.
func agentRulesGet(t *testing.T, c *http.Client, site, query string) (int, string) {
	t.Helper()
	var b strings.Builder
	seen := map[string]bool{}
	var add func(id string)
	add = func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		req, _ := http.NewRequest(http.MethodGet, site+"/r/acme/app/panel/"+id+"?"+strings.TrimPrefix(query, "&"), nil)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", "panel")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		b.Write(body)
		for _, m := range knowledgePanelRe.FindAllStringSubmatch(string(body), -1) {
			add(m[1])
		}
	}
	add("addrule")
	add("docs2")
	add("r3")
	code, page := get(t, c, site+"/r/acme/app/knowledge")
	for _, m := range knowledgePanelRe.FindAllStringSubmatch(page, -1) {
		add(m[1])
	}
	return code, b.String() + page
}

var agentRulesVersionField = regexp.MustCompile(`name="v" value="([^"]*)"`)

// agentRulesSend posts form as the page does, with the version the section
// shows now (unless form sets one): with script (hx, swapping the panel) or
// without. It answers the status and the panel, or the page with it.
func agentRulesSend(t *testing.T, c *http.Client, site string, form url.Values, hx bool) (int, string) {
	t.Helper()
	if !form.Has("v") {
		_, sec := agentRulesGet(t, c, site, "")
		if m := agentRulesVersionField.FindStringSubmatch(sec); m != nil {
			form.Set("v", m[1])
		}
	}
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/rules/agent-rules", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	if hx {
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", "panel")
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// agentRulesPost is agentRulesSend with script. htmx swaps in only a 200,
// so every answer, a refusal too, must be 200 with the section in it.
func agentRulesPost(t *testing.T, c *http.Client, site string, form url.Values) string {
	t.Helper()
	code, sec := agentRulesSend(t, c, site, form, true)
	if code != http.StatusOK || sec == "" {
		t.Fatalf("htmx post: %d, want 200 with the section\n%s", code, sec)
	}
	return sec
}

func agentSaved(t *testing.T, app *Server) settings.Settings {
	t.Helper()
	var out settings.Settings
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { out = *st }); err != nil {
		t.Fatal(err)
	}
	return out
}

// Knowledge shows the server's rules read only as the basics, with a warning
// about secrets where a rule is added.
func TestAgentRulesSectionShowsServerRulesReadOnly(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	app.Settings.Base.AgentRules = []agentrules.Block{{Title: "No vendor names outside adapters", Text: "Only inside an adapter."}}
	code, sec := agentRulesGet(t, c, srv.URL, "")
	if code != http.StatusOK {
		t.Fatal(code)
	}
	for _, want := range []string{"1 rule from this server", "No vendor names outside adapters", "Only inside an adapter.", "Always on", "Never put a password or a key in a rule", "Add a house rule"} {
		if !strings.Contains(sec, want) {
			t.Errorf("Knowledge lacks %q:\n%s", want, sec)
		}
	}
	if strings.Contains(sec, `name="rule_title.0"`) {
		t.Errorf("the server's rule is editable")
	}
}

// A rule and a reference are added, edited and removed with one Save; the
// repository's principles stay, and nothing else is touched.
func TestAgentRulesAddEditRemove(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentRules = []agentrules.Block{{Title: "Tests with code", Text: "Always.",
			Principle: agentrules.Principle{ID: "p1", CheckedBy: agentrules.ByReviewer, WhenFails: agentrules.Warn}}}
		st.AgentRulesNext = 2
	}); err != nil {
		t.Fatal(err)
	}
	sec := agentRulesPost(t, c, srv.URL, url.Values{"action": {"save"}, "new_title": {"Small steps"}, "new_text": {"One change per pull request."},
		"new_ref_source": {"web"}, "new_ref_address": {"https://docs.example.com/handbook"}, "new_ref_title": {"Handbook"}})
	if !strings.Contains(sec, "Saved: ") {
		t.Fatalf("add:\n%s", sec)
	}
	st := agentSaved(t, app)
	if len(st.AgentRules) != 2 || st.AgentRules[0].ID != "p1" || st.AgentRules[1].Title != "Small steps" || st.AgentRules[1].IsPrinciple() {
		t.Fatalf("rules: %+v", st.AgentRules)
	}
	if len(st.AgentReferences) != 1 || st.AgentReferences[0].Title != "Handbook" || st.AgentReferences[0].AddedBy == "" {
		t.Fatalf("references: %+v", st.AgentReferences)
	}
	_, sec = agentRulesGet(t, c, srv.URL, "")
	for _, want := range []string{"Small steps", "One change per pull request.", "Handbook", "Not read yet"} {
		if !strings.Contains(sec, want) {
			t.Errorf("section lacks %q after the save", want)
		}
	}
	// Edit the rule (at 1) and the reference's title.
	// Editing a rule asks first ("Looser:"), as at the levels; the yes button saves.
	ed := url.Values{"action": {"save"}, "rule_title.1": {"Small pull requests"}, "rule_text.1": {"Keep each change small."},
		"rule_title.0": {"Tests with code"}, "rule_text.0": {"Always."}, "ref_title.0": {"Engineering handbook"}}
	sec = agentRulesPost(t, c, srv.URL, ed)
	confirm0 := regexp.MustCompile(`name="confirm" value="([^"]*)"`).FindStringSubmatch(sec)
	v0 := agentRulesVersionField.FindStringSubmatch(sec)
	if confirm0 == nil || v0 == nil {
		t.Fatalf("edit asks nothing:\n%s", sec)
	}
	ed.Set("confirm", html.UnescapeString(confirm0[1]))
	ed.Set("v", v0[1])
	agentRulesPost(t, c, srv.URL, ed)
	st = agentSaved(t, app)
	if st.AgentRules[1].Title != "Small pull requests" || st.AgentRules[1].Text != "Keep each change small." || st.AgentReferences[0].Title != "Engineering handbook" || st.AgentRules[0].Title != "Tests with code" {
		t.Fatalf("after edit: %+v %+v", st.AgentRules, st.AgentReferences)
	}
	// Remove both; the principle stays. Removing a rule asks first
	// ("Looser:"), and the yes button saves.
	rm := url.Values{"action": {"save"}, "rule_remove.1": {"1"}, "ref_remove.0": {"1"}}
	sec = agentRulesPost(t, c, srv.URL, rm)
	confirm := regexp.MustCompile(`name="confirm" value="([^"]*)"`).FindStringSubmatch(sec)
	v := agentRulesVersionField.FindStringSubmatch(sec)
	if confirm == nil || v == nil {
		t.Fatalf("no confirm or version:\n%s", sec)
	}
	rm.Set("confirm", html.UnescapeString(confirm[1]))
	rm.Set("v", v[1])
	agentRulesPost(t, c, srv.URL, rm)
	st = agentSaved(t, app)
	if len(st.AgentRules) != 1 || st.AgentRules[0].ID != "p1" || len(st.AgentReferences) != 0 {
		t.Fatalf("after remove: %+v %+v", st.AgentRules, st.AgentReferences)
	}
	// The same form again changes nothing.
	if sec = agentRulesPost(t, c, srv.URL, url.Values{"action": {"save"}}); !strings.Contains(sec, levelUnchanged) {
		t.Fatalf("unchanged:\n%s", sec)
	}
}

// A save over the level's cut line (4,000 characters, 2,000 for a rule, ten
// rules) is refused with a plain message, and nothing is saved: with
// script the answer is 200 with the message in the section (htmx shows no
// other), without script the refusal's status with the page.
func TestAgentRulesCutLine(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	long := url.Values{"action": {"save"}, "new_title": {"Long"}, "new_text": {strings.Repeat("x", 2100)}}
	sec := agentRulesPost(t, c, srv.URL, long)
	if !strings.Contains(sec, "Nothing was saved.") || !strings.Contains(sec, "Shorten it") {
		t.Fatalf("a long rule, with script:\n%s", sec)
	}
	code, sec := agentRulesSend(t, c, srv.URL, url.Values{"action": {"save"}, "new_title": {"Long"}, "new_text": {strings.Repeat("x", 2100)}}, false)
	if code != http.StatusUnprocessableEntity || !strings.Contains(sec, "Shorten it") || !strings.Contains(sec, `data-panel="addrule"`) {
		t.Fatalf("a long rule, without script: %d\n%s", code, sec)
	}
	if got := agentSaved(t, app); len(got.AgentRules) != 0 {
		t.Fatalf("saved: %+v", got.AgentRules)
	}
	// Level total: three rules of 1,500 characters pass 4,000.
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentRules = []agentrules.Block{{Title: "A", Text: strings.Repeat("a", 1500)}, {Title: "B", Text: strings.Repeat("b", 1500)}}
	}); err != nil {
		t.Fatal(err)
	}
	sec = agentRulesPost(t, c, srv.URL, url.Values{"action": {"save"}, "new_title": {"C"}, "new_text": {strings.Repeat("c", 1500)}})
	if !strings.Contains(sec, "4,000") && !strings.Contains(sec, "4000") {
		t.Fatalf("too many characters:\n%s", sec)
	}
	if got := agentSaved(t, app); len(got.AgentRules) != 2 {
		t.Fatalf("saved: %+v", got.AgentRules)
	}
}

// A reference the section can't use is refused with what to fix: an address
// its source can't read, a git document of another organization, a title
// missing.
func TestAgentRulesRefusesBadReferences(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	cases := []struct {
		name string
		form url.Values
		want string
	}{
		{"not an address", url.Values{"new_ref_source": {"web"}, "new_ref_address": {"not a web address"}, "new_ref_title": {"Doc"}}, "Reference 1"},
		{"no title", url.Values{"new_ref_source": {"web"}, "new_ref_address": {"https://docs.example.com/a"}}, "no title"},
		{"another organization", url.Values{"new_ref_source": {"git"}, "new_ref_address": {"other/handbook:docs/a.md"}, "new_ref_title": {"Doc"}}, "other belongs to another account. Copy the document into acme."},
	}
	for _, tc := range cases {
		form := tc.form
		form.Set("action", "save")
		if sec := agentRulesPost(t, c, srv.URL, form); !strings.Contains(sec, tc.want) || !strings.Contains(sec, "Nothing was saved.") {
			t.Errorf("%s: want %q\n%s", tc.name, tc.want, sec)
		}
	}
	if got := agentSaved(t, app); len(got.AgentReferences) != 0 {
		t.Fatalf("saved: %+v", got.AgentReferences)
	}
}

// hostFor answers the code host's requests for paths under prefix with
// answer, and passes the rest to the host the client used before.
type hostFor struct {
	next   http.RoundTripper
	prefix string
	answer func(*http.Request) (int, string)
	mu     sync.Mutex
	asked  int
}

func (h *hostFor) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.HasPrefix(r.URL.Path, h.prefix) {
		return h.next.RoundTrip(r)
	}
	h.mu.Lock()
	h.asked++
	h.mu.Unlock()
	code, body := h.answer(r)
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// A repository file is added only when the person can read that
// repository themselves, asked of the code host on each save; one they
// can't read, or an answer that can't be had, saves nothing.
func TestAgentRulesGitReferenceNeedsReadAccess(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	perm := "none"
	var mu sync.Mutex
	next := app.GitHub.HTTP.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	host := &hostFor{next: next, prefix: "/repos/acme/handbook/", answer: func(r *http.Request) (int, string) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/installation"):
			return http.StatusOK, `{"id":7}`
		case perm == "outage":
			return http.StatusBadGateway, `{"message":"Server Error"}`
		case strings.HasSuffix(r.URL.Path, "/collaborators/octo/permission"):
			return http.StatusOK, `{"permission":"` + perm + `","user":{"id":1}}`
		}
		return http.StatusNotFound, `{"message":"Not Found"}`
	}}
	gh := *app.GitHub.HTTP
	gh.Transport = host
	app.GitHub.HTTP = &gh
	add := url.Values{"action": {"save"}, "new_ref_source": {"git"}, "new_ref_address": {"acme/handbook:docs/rules.md"}, "new_ref_title": {"Handbook"}}
	for _, tc := range []struct{ perm, want string }{
		{"none", "You can&#39;t read git:acme/handbook:docs/rules.md yourself, so you can&#39;t add it here."},
		{"outage", "couldn&#39;t check that you can read git:acme/handbook:docs/rules.md"},
	} {
		mu.Lock()
		perm = tc.perm
		mu.Unlock()
		form := url.Values{}
		for k, v := range add {
			form[k] = v
		}
		if sec := agentRulesPost(t, c, srv.URL, form); !strings.Contains(sec, tc.want) || !strings.Contains(sec, "Nothing was saved.") {
			t.Fatalf("%s: want %q\n%s", tc.perm, tc.want, sec)
		}
		if got := agentSaved(t, app); len(got.AgentReferences) != 0 {
			t.Fatalf("%s: saved %+v", tc.perm, got.AgentReferences)
		}
	}
	mu.Lock()
	perm = "read"
	mu.Unlock()
	if sec := agentRulesPost(t, c, srv.URL, add); !strings.Contains(sec, "Saved: ") {
		t.Fatalf("readable:\n%s", sec)
	}
	if got := agentSaved(t, app); len(got.AgentReferences) != 1 || got.AgentReferences[0].Source != "git" {
		t.Fatalf("saved: %+v", got.AgentReferences)
	}
}

// Past the organization's 10 MB, a new reference is refused on this screen
// before anything is saved, and the message says what to do.
func TestAgentRulesRefusesReferenceOverCap(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	app.Launch.Store = &fakeRefs{held: agentrules.MaxReferenceBytes}
	sec := agentRulesPost(t, c, srv.URL, url.Values{"action": {"save"}, "new_title": {"A rule"}, "new_text": {"Text."},
		"new_ref_source": {"web"}, "new_ref_address": {"https://docs.example.com/a"}, "new_ref_title": {"Doc"}})
	if !strings.Contains(sec, "References at acme already hold 10 MB. Remove one first.") {
		t.Fatalf("over the cap:\n%s", sec)
	}
	if got := agentSaved(t, app); len(got.AgentReferences) != 0 || len(got.AgentRules) != 0 {
		t.Fatalf("saved: %+v %+v", got.AgentRules, got.AgentReferences)
	}
}

// An unreadable reference shows why, and still saves.
func TestAgentRulesShowsAnUnreadableReference(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	ref := agentrules.Reference{Source: "web", Address: "https://docs.example.com/a", Title: "Handbook", AddedBy: "1"}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentReferences = []agentrules.Reference{ref} }); err != nil {
		t.Fatal(err)
	}
	app.Launch.Store = &fakeRefs{repo: []store.StoredReference{{ID: 7, Reference: ref,
		Pinned: agentrules.Pinned{State: agentrules.StateUnreadable, Problem: "can't read web:https://docs.example.com/a: it answered 404"}}}}
	_, sec := agentRulesGet(t, c, srv.URL, "")
	if !strings.Contains(sec, "can&#39;t read web:https://docs.example.com/a: it answered 404") || !strings.Contains(sec, "Not read yet") {
		t.Fatalf("no reason:\n%s", sec)
	}
	if sec := agentRulesPost(t, c, srv.URL, url.Values{"action": {"save"}, "ref_title.0": {"Handbook v2"}}); !strings.Contains(sec, "Saved: ") {
		t.Fatalf("save:\n%s", sec)
	}
}

// A reference's "last read" is its own last good read (#1364): a later read
// that failed doesn't move it, and one saved before that day was kept says
// none.
func TestAgentRulesShowLastGoodRead(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	ref := agentrules.Reference{Source: "web", Address: "https://docs.example.com/a", Title: "Handbook", AddedBy: "1"}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentReferences = []agentrules.Reference{ref} }); err != nil {
		t.Fatal(err)
	}
	good, failed := time.Date(2026, 11, 20, 6, 0, 0, 0, time.UTC), time.Date(2026, 11, 27, 6, 0, 0, 0, time.UTC)
	fake := &fakeRefs{repo: []store.StoredReference{{ID: 7, Reference: ref, LastGood: good, Pinned: agentrules.Pinned{
		Pin: "v1", PinnedText: "one", State: agentrules.StateUnreadable, Problem: "can't read Handbook: the page answered 503.",
		LastRead: failed}}}}
	app.Launch.Store = fake
	_, sec := agentRulesGet(t, c, srv.URL, "")
	if want := `Pinned version v1, last read <time datetime="2026-11-20T06:00:00Z">`; !strings.Contains(sec, want) {
		t.Errorf("section lacks %q:\n%s", want, sec)
	}
	if strings.Contains(sec, "2026-11-27") {
		t.Errorf("the failed read shows as the last read:\n%s", sec)
	}
	fake.repo[0].LastGood = time.Time{}
	if _, sec = agentRulesGet(t, c, srv.URL, ""); !strings.Contains(sec, "Pinned version v1.") || strings.Contains(sec, "last read") {
		t.Errorf("day not known: section says more than it knows:\n%s", sec)
	}
}

// A newer version waits: Show changes works out the changes only when
// asked, and Accept moves the pin, only for the version that was shown,
// with who accepted it and the repository's level for the audit.
func TestAgentRulesAcceptsAHeldVersion(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	ref := agentrules.Reference{Source: "web", Address: "https://docs.example.com/a", Title: "Handbook", AddedBy: "1"}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentReferences = []agentrules.Reference{ref} }); err != nil {
		t.Fatal(err)
	}
	fake := &fakeRefs{repo: []store.StoredReference{{ID: 7, Reference: ref, Pinned: agentrules.Pinned{
		Pin: "v1", PinnedText: "one\ntwo\nthree", HeldPin: "v2", HeldText: "one\n2\nthree\nfour<b>", State: agentrules.StateHeld,
		LastRead: time.Date(2026, 11, 27, 6, 0, 0, 0, time.UTC)}}}}
	app.Launch.Store = fake
	_, sec := agentRulesGet(t, c, srv.URL, "")
	for _, want := range []string{"New version of Handbook waiting", "&amp;changes=7", ">Show changes</a>", ">Accept</button>", `value="7:v2"`} {
		if !strings.Contains(sec, want) {
			t.Errorf("section lacks %q:\n%s", want, sec)
		}
	}
	if strings.Contains(sec, "- two") {
		t.Errorf("the changes were worked out unasked")
	}
	_, sec = agentRulesGet(t, c, srv.URL, "&changes=7")
	for _, want := range []string{`<pre class="mp-panel-text">`, "- two", "&#43; 2", "&#43; four&lt;b&gt;", "shown as it is"} {
		if !strings.Contains(sec, want) {
			t.Errorf("Show changes lacks %q:\n%s", want, sec)
		}
	}
	// A save posted with no accept never moves a pin.
	agentRulesPost(t, c, srv.URL, url.Values{"action": {"save"}})
	if len(fake.taken) != 0 {
		t.Fatalf("a save moved a pin: %v", fake.taken)
	}
	// A pin that is no longer the held one is refused: the page shows what is now.
	sec = agentRulesPost(t, c, srv.URL, url.Values{"accept": {"7:v1"}})
	if !strings.Contains(sec, "this changed since you opened it") || len(fake.taken) != 0 {
		t.Fatalf("stale accept: %v\n%s", fake.taken, sec)
	}
	sec = agentRulesPost(t, c, srv.URL, url.Values{"accept": {"7:v2"}})
	if !strings.Contains(sec, "now uses the new version") || len(fake.taken) != 1 || strings.Contains(sec, "New version of Handbook waiting") {
		t.Fatalf("accept: %v\n%s", fake.taken, sec)
	}
	want := levels.Ref{Kind: levels.Repo, ID: store.RepoKey("github.com", "9"), Name: "acme/app"}
	if fake.by[0] != (store.Who{ID: "1", Login: "octo"}) || fake.at[0] != want {
		t.Fatalf("audit: by %+v at %+v", fake.by[0], fake.at[0])
	}
	// Only the repository's own references are accepted here.
	if sec := agentRulesPost(t, c, srv.URL, url.Values{"accept": {"99:v2"}}); !strings.Contains(sec, "this changed since you opened it") || len(fake.taken) != 1 {
		t.Fatalf("another reference: %v", fake.taken)
	}
}

// Accept moves nothing when the repository's level for the audit can't be
// read: no move without its audit entry.
func TestAgentRulesAcceptNeedsTheAudit(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	ref := agentrules.Reference{Source: "web", Address: "https://docs.example.com/a", Title: "Handbook", AddedBy: "1"}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentReferences = []agentrules.Reference{ref} }); err != nil {
		t.Fatal(err)
	}
	fake := &fakeRefs{repo: []store.StoredReference{{ID: 7, Reference: ref, Pinned: agentrules.Pinned{Pin: "v1", HeldPin: "v2", State: agentrules.StateHeld}}}}
	app.Launch.Store = fake
	_, sec := agentRulesGet(t, c, srv.URL, "")
	v := agentRulesVersionField.FindStringSubmatch(sec)[1]
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{}, settings.ErrRepoIDUnknown
	}
	if code, _ := agentRulesSend(t, c, srv.URL, url.Values{"accept": {"7:v2"}, "v": {v}}, false); code != http.StatusServiceUnavailable || len(fake.taken) != 0 {
		t.Fatalf("accept without the level: %d %v", code, fake.taken)
	}
}

// Someone with write only sees the rules and references as text (no
// fields, no Save or Accept), and can't save or accept: the check is made
// again on the server.
func TestAgentRulesReadOnlyAndAdminCheck(t *testing.T) {
	t.Parallel()
	srv, app, h, _, c := undoSite(t)
	ref := agentrules.Reference{Source: "web", Address: "https://docs.example.com/a", Title: "Handbook", AddedBy: "1"}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentRules = []agentrules.Block{{Title: "Keep it small", Text: "Small."}}
		st.AgentReferences = []agentrules.Reference{ref}
	}); err != nil {
		t.Fatal(err)
	}
	fake := &fakeRefs{repo: []store.StoredReference{{ID: 7, Reference: ref, Pinned: agentrules.Pinned{Pin: "v1", HeldPin: "v2", HeldText: "secret plan", State: agentrules.StateHeld}}}}
	app.Launch.Store = fake
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	_, sec := agentRulesGet(t, c, srv.URL, "&changes=7")
	if !strings.Contains(sec, "Keep it small") || !strings.Contains(sec, "Handbook") || !strings.Contains(html.UnescapeString(sec), "Only the repository's admins can change them.") ||
		strings.Contains(sec, `name="rule_`) || strings.Contains(sec, `name="ref_`) ||
		strings.Contains(sec, ">Save</button>") || strings.Contains(sec, ">Accept</button>") || strings.Contains(sec, "secret plan") || strings.Contains(sec, "New version") {
		t.Fatalf("not read only as text:\n%s", sec)
	}
	code, _ := agentRulesSend(t, c, srv.URL, url.Values{"action": {"save"}, "v": {"x"}, "new_title": {"Sneaky"}, "new_text": {"x"}}, false)
	if code != http.StatusForbidden {
		t.Fatalf("save by a writer: %d", code)
	}
	if sec := agentRulesPost(t, c, srv.URL, url.Values{"action": {"save"}, "v": {"x"}, "new_title": {"Sneaky"}, "new_text": {"x"}}); !strings.Contains(sec, "only the repository&#39;s admins") {
		t.Fatalf("save by a writer, with script:\n%s", sec)
	}
	if code, _ := agentRulesSend(t, c, srv.URL, url.Values{"accept": {"7:v2"}, "v": {"x"}}, false); code != http.StatusForbidden || len(fake.taken) != 0 {
		t.Fatalf("accept by a writer: %d %v", code, fake.taken)
	}
	if got := agentSaved(t, app); len(got.AgentRules) != 1 {
		t.Fatalf("saved: %+v", got.AgentRules)
	}
}

// A reader (on a public repository, or any without write) sees the rules
// but no references: no titles, addresses or pins, only how many aren't
// shown, and nothing about them is read.
func TestAgentRulesHidesReferencesFromReaders(t *testing.T) {
	t.Parallel()
	srv, app, h, _, c := undoSite(t)
	ref := agentrules.Reference{Source: "web", Address: "https://docs.example.com/private", Title: "Private handbook", AddedBy: "1"}
	app.Settings.Base.AgentReferences = []agentrules.Reference{{Source: "web", Address: "https://docs.example.com/server", Title: "Server guide"}}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentRules = []agentrules.Block{{Title: "Keep it small", Text: "Small."}}
		st.AgentReferences = []agentrules.Reference{ref}
	}); err != nil {
		t.Fatal(err)
	}
	app.Launch.Store = &fakeRefs{repo: []store.StoredReference{{ID: 7, Reference: ref, Pinned: agentrules.Pinned{Pin: "abc123", HeldPin: "v2", HeldText: "new text", State: agentrules.StateHeld}}}}
	h.mu.Lock()
	h.octo = "read"
	h.mu.Unlock()
	_, sec := agentRulesGet(t, c, srv.URL, "&changes=7")
	if sec == "" || !strings.Contains(sec, "Keep it small") || !strings.Contains(sec, "Only people who can push to this repository see its documents.") {
		t.Fatalf("reader:\n%s", sec)
	}
	for _, leak := range []string{"Private handbook", "docs.example.com", "Server guide", "abc123", "new text", "New version"} {
		if strings.Contains(sec, leak) {
			t.Errorf("a reader sees %q:\n%s", leak, sec)
		}
	}
}

// "N references not shown" counts only what the viewer's server-level view
// may see: a public server reference counts; another organization's private
// one, one whose visibility can't be read, and the repository's own don't;
// with none left there is no line.
func TestAgentRulesHiddenCountOnlyWhatViewerMaySee(t *testing.T) {
	t.Parallel()
	srv, app, h, _, c := undoSite(t)
	page := agentrules.Reference{Source: "web", Address: "https://docs.example.com/server", Title: "Server guide"}
	theirs := agentrules.Reference{Source: "git", Address: "acme/secret:docs", Title: "Other handbook"}
	unread := agentrules.Reference{Source: "git", Address: "acme/new:docs", Title: "Unread handbook"}
	own := agentrules.Reference{Source: "web", Address: "https://docs.example.com/own", Title: "Own handbook", AddedBy: "1"}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentReferences = []agentrules.Reference{own}
	}); err != nil {
		t.Fatal(err)
	}
	host := app.GitHub.Host()
	pinned := agentrules.Pinned{Pin: "abc", PinnedText: "x", State: agentrules.StatePinned}
	app.Launch.Store = &fakeRefs{server: []store.StoredReference{
		{ID: 1, Level: store.RefLevelServer, Reference: page, Pinned: pinned},
		{ID: 3, Level: store.RefLevelServer, Reference: theirs, Pinned: pinned, Target: store.ReferenceTarget{Host: host, RepoID: "43", OwnerID: "8"}},
		{ID: 4, Level: store.RefLevelServer, Reference: unread, Pinned: agentrules.Pinned{State: agentrules.StateNew}},
	}}
	app.keepRepoFacts("acme/app", true, 7)
	h.mu.Lock()
	h.octo = "read"
	h.mu.Unlock()

	app.Settings.Base.AgentReferences = []agentrules.Reference{page, theirs, unread}
	_, sec := agentRulesGet(t, c, srv.URL, "")
	for _, leak := range []string{"Server guide", "Other handbook", "acme/secret", "Unread handbook", "Own handbook"} {
		if strings.Contains(sec, leak) {
			t.Errorf("a reader sees %q:\n%s", leak, sec)
		}
	}
	ctx := context.Background()
	if n := app.refsHiddenCount(ctx, "acme/app", app.Settings.Base.AgentReferences); n != 1 {
		t.Errorf("%d counted, want the public one", n)
	}
	if n := app.refsHiddenCount(ctx, "acme/app", []agentrules.Reference{theirs, unread}); n != 0 {
		t.Errorf("%d counted of another organization's", n)
	}
}

// The server's references on a repository's Rules screen: a public one
// shows; a private one shows only when it is sent for the repository (its
// saved owner ID is the repository's owner's), never by the name in its
// address, and one of another organization shows nothing, not its title.
func TestAgentRulesServerReferencesByOwnerID(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	page := agentrules.Reference{Source: "web", Address: "https://docs.example.com/server", Title: "Server guide"}
	ours := agentrules.Reference{Source: "git", Address: "acmecorp/handbook:docs", Title: "Acme handbook"}
	theirs := agentrules.Reference{Source: "git", Address: "acme/secret:docs", Title: "Other handbook"}
	unread := agentrules.Reference{Source: "git", Address: "acme/new:docs", Title: "Unread handbook"}
	app.Settings.Base.AgentReferences = []agentrules.Reference{page, ours, theirs, unread}
	host := app.GitHub.Host()
	pinned := agentrules.Pinned{Pin: "abc", PinnedText: "x", State: agentrules.StatePinned}
	app.Launch.Store = &fakeRefs{server: []store.StoredReference{
		{ID: 1, Level: store.RefLevelServer, Reference: page, Pinned: pinned},
		{ID: 2, Level: store.RefLevelServer, Reference: ours, Pinned: pinned, Target: store.ReferenceTarget{Host: host, RepoID: "42", OwnerID: "7"}},
		{ID: 3, Level: store.RefLevelServer, Reference: theirs, Pinned: pinned, Target: store.ReferenceTarget{Host: host, RepoID: "43", OwnerID: "8"}},
		{ID: 4, Level: store.RefLevelServer, Reference: unread, Pinned: agentrules.Pinned{State: agentrules.StateNew}},
	}}
	app.keepRepoFacts("acme/app", true, 7)
	_, sec := agentRulesGet(t, c, srv.URL, "")
	for _, want := range []string{"Server guide", "Acme handbook"} {
		if !strings.Contains(sec, want) {
			t.Errorf("section lacks %q:\n%s", want, sec)
		}
	}
	for _, leak := range []string{"Other handbook", "acme/secret", "Unread handbook", "acme/new"} {
		if strings.Contains(sec, leak) {
			t.Errorf("section shows %q:\n%s", leak, sec)
		}
	}
}

// A save that makes anything looser asks first; with script the "Looser:"
// card and its the yes button come back in a 200 (htmx shows nothing else), and
// the yes button saves. (Not parallel: it swaps agentRulesLooser.)
func TestAgentRulesLooserAsksWithScript(t *testing.T) {
	was := agentRulesLooser
	t.Cleanup(func() { agentRulesLooser = was })
	agentRulesLooser = func(old, now settings.Settings, _, _ []string) []string {
		if len(now.AgentRules) < len(old.AgentRules) {
			return []string{"Looser: Keep it small is removed."}
		}
		return nil
	}
	srv, app, _, _, c := undoSite(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentRules = []agentrules.Block{{Title: "Keep it small", Text: "Small."}}
	}); err != nil {
		t.Fatal(err)
	}
	sec := agentRulesPost(t, c, srv.URL, url.Values{"action": {"save"}, "rule_remove.0": {"1"}})
	inOrder(t, sec, "Agents stop getting this rule.", ">Remove it</button>", ">Keep the rule</a>")
	if !strings.Contains(sec, "Looser: Keep it small is removed.") || strings.Contains(sec, ">Use it</button>") || !strings.Contains(sec, `<summary>Details</summary>`) {
		t.Fatalf("no Looser card:\n%s", sec)
	}
	if got := agentSaved(t, app); len(got.AgentRules) != 1 {
		t.Fatalf("saved before the yes button: %+v", got.AgentRules)
	}
	// the yes button sends the same change.
	if !strings.Contains(sec, `name="rule_remove.0" value="1"`) {
		t.Fatalf("the change is lost:\n%s", sec)
	}
	confirm := regexp.MustCompile(`name="confirm" value="([^"]*)"`).FindStringSubmatch(sec)
	v := agentRulesVersionField.FindStringSubmatch(sec)
	if confirm == nil || v == nil {
		t.Fatalf("no confirm or version:\n%s", sec)
	}
	sec = agentRulesPost(t, c, srv.URL, url.Values{"action": {"save"}, "rule_remove.0": {"1"}, "confirm": {confirm[1]}, "v": {v[1]}})
	if !strings.Contains(sec, "Saved: ") {
		t.Fatalf("the yes button:\n%s", sec)
	}
	if got := agentSaved(t, app); len(got.AgentRules) != 0 {
		t.Fatalf("not saved: %+v", got.AgentRules)
	}
}

// Removing a plain rule asks first with the same "Looser:" line a move
// between levels shows; nothing is saved until the yes button.
func TestAgentRulesPlainRuleRemovalSaysLooser(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentRules = []agentrules.Block{{Title: "Keep it small", Text: "Small."}}
	}); err != nil {
		t.Fatal(err)
	}
	sec := agentRulesPost(t, c, srv.URL, url.Values{"action": {"save"}, "rule_remove.0": {"1"}})
	want := html.EscapeString(settings.RulesNotSentLine("this repository", []string{"Keep it small"}))
	if !strings.Contains(sec, want) || strings.Contains(sec, ">Use it</button>") || !strings.Contains(sec, `<summary>Details</summary>`) {
		t.Fatalf("no Looser line %q:\n%s", want, sec)
	}
	if got := agentSaved(t, app); len(got.AgentRules) != 1 {
		t.Fatalf("saved before the yes button: %+v", got.AgentRules)
	}
}

// Editing a rule's text asks first, as the same edit at an organization
// does (levels.SettingLooser): one line, nothing saved until the yes button. Editing
// nothing, or only adding a rule, asks nothing.
func TestAgentRulesEditSaysLooserLikeLevels(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	was := []agentrules.Block{{Title: "Keep it small", Text: "Small."}}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentRules = was }); err != nil {
		t.Fatal(err)
	}
	edited := []agentrules.Block{{Title: "Keep it small", Text: "Smaller."}}
	level := func(b []agentrules.Block) *levels.Level {
		return &levels.Level{Settings: map[levels.Setting]levels.Entry{levels.AgentRules: {Value: b}}}
	}
	lines, err := levels.SettingLooser(levels.AgentRules, levels.Chain{Org: level(was)}, levels.Chain{Org: level(edited)}, levels.Level{})
	if err != nil || len(lines) != 1 {
		t.Fatalf("the levels' answer: %q, %v", lines, err)
	}
	// The repository says the same, in the repository's own place name.
	want := settings.RulesNotSentLine("this repository", []string{"Keep it small"})
	if !strings.Contains(lines[0], "no longer sent to agents as it was") || !strings.HasPrefix(want, "Looser: house rules: 1 rule is no longer sent") {
		t.Fatalf("the words differ: levels %q, repository %q", lines[0], want)
	}
	sec := agentRulesPost(t, c, srv.URL, url.Values{"action": {"save"}, "rule_text.0": {"Smaller."}})
	if !strings.Contains(sec, html.EscapeString(want)) || strings.Contains(sec, ">Use it</button>") || !strings.Contains(sec, `<summary>Details</summary>`) {
		t.Fatalf("no Looser line %q:\n%s", want, sec)
	}
	if got := agentSaved(t, app); got.AgentRules[0].Text != "Small." {
		t.Fatalf("saved before the yes button: %+v", got.AgentRules)
	}
	// Posting the rule as it is, with a rule added, asks nothing.
	sec = agentRulesPost(t, c, srv.URL, url.Values{"action": {"save"}, "rule_text.0": {"Small."}, "new_title": {"Another"}, "new_text": {"More."}})
	if strings.Contains(sec, "Looser:") {
		t.Fatalf("an added rule asks:\n%s", sec)
	}
}

// Removing a rule and adding another in one save still asks: a new rule
// never cancels a removal.
func TestAgentRulesRemoveAndAddSaysLooser(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentRules = []agentrules.Block{{Title: "Be kind", Text: "Kind."}}
	}); err != nil {
		t.Fatal(err)
	}
	sec := agentRulesPost(t, c, srv.URL, url.Values{"action": {"save"}, "rule_remove.0": {"1"},
		"new_title": {"Be brief"}, "new_text": {"Brief."}})
	want := html.EscapeString(settings.RulesNotSentLine("this repository", []string{"Be kind"}))
	if !strings.Contains(sec, want) || strings.Contains(sec, ">Use it</button>") || !strings.Contains(sec, `<summary>Details</summary>`) {
		t.Fatalf("no Looser line %q:\n%s", want, sec)
	}
	if got := agentSaved(t, app); len(got.AgentRules) != 1 || got.AgentRules[0].Title != "Be kind" {
		t.Fatalf("saved before the yes button: %+v", got.AgentRules)
	}
}

// A save made over a change someone else saved meanwhile is refused, and
// the section shows what is saved now.
func TestAgentRulesStaleVersion(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	_, sec := agentRulesGet(t, c, srv.URL, "")
	v := agentRulesVersionField.FindStringSubmatch(sec)[1]
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentRules = []agentrules.Block{{Title: "Someone else's", Text: "Rule."}}
	}); err != nil {
		t.Fatal(err)
	}
	code, sec := agentRulesSend(t, c, srv.URL, url.Values{"action": {"save"}, "v": {v}, "new_title": {"Mine"}, "new_text": {"Rule."}}, false)
	if code != http.StatusConflict || !strings.Contains(sec, "this changed since you opened it") || !strings.Contains(sec, `data-panel="addrule"`) {
		t.Fatalf("stale: %d\n%s", code, sec)
	}
	if got := agentSaved(t, app); len(got.AgentRules) != 1 {
		t.Fatalf("saved: %+v", got.AgentRules)
	}
}

// Show changes lists the lines that are gone and new, says so when the
// documents are too long, and cuts a long list.
func TestLineDiff(t *testing.T) {
	t.Parallel()
	d, cut, _ := lineDiff("a\nb\nc", "a\nB\nc\nd")
	want := []diffLine{{"-", "b"}, {"+", "B"}, {"+", "d"}}
	if cut || len(d) != len(want) {
		t.Fatalf("diff: %v", d)
	}
	for i := range want {
		if d[i] != want[i] {
			t.Fatalf("diff[%d] = %v, want %v", i, d[i], want[i])
		}
	}
	long := strings.Repeat("x\n", diffMaxLines+1)
	if d, cut, note := lineDiff(long, "y"); d != nil || !cut || !strings.Contains(note, "too long") {
		t.Fatalf("long: %v %v %q", d, cut, note)
	}
	var b strings.Builder
	for i := 0; i < diffShown+20; i++ {
		b.WriteString(strconv.Itoa(i) + "\n")
	}
	if d, cut, note := lineDiff("", b.String()); len(d) != diffShown || !cut || note == "" {
		t.Fatalf("cut: %d %v %q", len(d), cut, note)
	}
}

// The repository's Merging page shows the organization's and project's rules
// from above, as agents get them, with where each comes from; under a lock
// above its own rules are "Added before acme locked rules" and nothing new
// can be added. On a public repository someone without write sees
// "(not shown)" and no titles; on a private one they see them.
func TestAgentRulesRepoShowsLevelsAbove(t *testing.T) {
	t.Parallel()
	app, fl, _ := rulesLevelsApp(t, "read")
	setRules(app, fl, &fl.org, levelsOrg, "Org rule", levels.Locked)
	setWorkspaceRules(app, fl, "Project rule", "")
	view := func(canEdit bool) *agentRulesView {
		t.Helper()
		var st settings.Settings
		if _, _, err := app.Settings.Update("acme/app", func(s *settings.Settings) { st = *s }); err != nil {
			t.Fatal(err)
		}
		v := app.agentRulesViewFor(httptest.NewRequest(http.MethodGet, "/r/acme/app/rules", nil), "acme/app", &settingsForm{Settings: st, CanEdit: canEdit})
		if v == nil {
			t.Fatal("no section")
		}
		return v
	}
	titles := func(rows []uiRow) []string {
		var out []string
		for _, r := range rows {
			p := ""
			if r.Pill != nil {
				p = " (" + r.Pill.Text + ")"
			}
			out = append(out, r.Title+p)
		}
		return out
	}
	v := view(true)
	got := strings.Join(titles(v.Above), "|")
	if !strings.Contains(got, "Org rule (from the workspace)|Project rule (from group Mobile app)") || !strings.HasPrefix(got, "Stay inside the task's Paths (from this server)") {
		t.Errorf("admin's rules from above: %s", got)
	}
	if !strings.Contains(v.LockNote, "acme locked rules") || len(v.Rules) != 1 || v.Rules[0].BeforeLock != "Added before acme locked rules" || v.Starter != "" {
		t.Errorf("under the lock: %q %+v %q", v.LockNote, v.Rules, v.Starter)
	}
	app.keepRepoFacts("acme/app", false, 5)
	v = view(false)
	got = strings.Join(titles(v.Above), "|")
	if strings.Contains(got, "Org rule") || strings.Contains(got, "Project rule") ||
		!strings.Contains(got, "From the workspace (not shown)|From group Mobile app (not shown)") {
		t.Errorf("reader on a public repository: %s", got)
	}
	app.keepRepoFacts("acme/app", true, 5)
	if got := strings.Join(titles(view(false).Above), "|"); !strings.Contains(got, "Org rule") || strings.Contains(got, "not shown") {
		t.Errorf("reader on a private repository: %s", got)
	}
}

// With no organization, project or repository rules only the basics show, and
// a way to add one.
func TestAgentRulesStarterOnly(t *testing.T) {
	t.Parallel()
	srv, _, _, _, c := undoSite(t)
	_, sec := agentRulesGet(t, c, srv.URL, "")
	if !strings.Contains(sec, "5 basics") || !strings.Contains(sec, "Add a house rule") || strings.Contains(sec, `id="feature-rule.`) {
		t.Errorf("no starter line:\n%s", sec)
	}
}

// Removing a reference asks first with the same "Looser:" line a move between
// levels shows, saves nothing until the yes button; editing only its title asks
// nothing.
func TestAgentRulesReferenceRemovalSaysLooser(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	ref := agentrules.Reference{Source: "web", Address: "https://docs.example.com/a", Title: "Handbook", AddedBy: "1"}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentReferences = []agentrules.Reference{ref} }); err != nil {
		t.Fatal(err)
	}
	if sec := agentRulesPost(t, c, srv.URL, url.Values{"action": {"save"}, "ref_title.0": {"Handbook v2"}}); !strings.Contains(sec, "Saved: ") || strings.Contains(sec, "Looser:") {
		t.Fatalf("a title edit asked:\n%s", sec)
	}
	rm := url.Values{"action": {"save"}, "ref_remove.0": {"1"}}
	sec := agentRulesPost(t, c, srv.URL, rm)
	want := html.EscapeString(settings.ReferencesNotSentLine("this repository", []string{"Handbook v2"}))
	inOrder(t, sec, "Agents stop getting this document.", ">Remove it</button>", ">Keep the document</a>")
	if !strings.Contains(sec, want) || strings.Contains(sec, ">Use it</button>") || !strings.Contains(sec, `<summary>Details</summary>`) {
		t.Fatalf("no Looser line %q:\n%s", want, sec)
	}
	if got := agentSaved(t, app); len(got.AgentReferences) != 1 {
		t.Fatalf("saved before the yes button: %+v", got.AgentReferences)
	}
	confirm := regexp.MustCompile(`name="confirm" value="([^"]*)"`).FindStringSubmatch(sec)
	v := agentRulesVersionField.FindStringSubmatch(sec)
	if confirm == nil || v == nil {
		t.Fatalf("no confirm or version:\n%s", sec)
	}
	rm.Set("confirm", html.UnescapeString(confirm[1]))
	rm.Set("v", v[1])
	if sec = agentRulesPost(t, c, srv.URL, rm); !strings.Contains(sec, "Saved: ") {
		t.Fatalf("the yes button:\n%s", sec)
	}
	if got := agentSaved(t, app); len(got.AgentReferences) != 0 {
		t.Fatalf("not saved: %+v", got.AgentReferences)
	}
}

// The picker offers only sources that can be read now: a source with no
// connection can only answer "isn't connected".
func TestSourceChoicesOfferOnlyReadableSources(t *testing.T) {
	t.Parallel()
	for _, c := range sourceChoices(nil) {
		src, ok := sources.Default.Lookup(c.Name)
		if !ok || !sources.Readable(src) {
			t.Errorf("the picker offers %s, which can't be read", c.Name)
		}
	}
}

// Confluence is offered on a repository's Rules only while its workspace's
// connection serves that repository, and on a workspace's own Rules only
// while the workspace has one: never server-wide.
func TestSourceChoicesOfferConnectedSourcesWhereConnected(t *testing.T) {
	t.Parallel()
	offered := func(choices []sourceChoice) bool {
		for _, c := range choices {
			if c.Name == "confluence" {
				return true
			}
		}
		return false
	}
	conns := &fakeConnections{}
	app := &Server{Connections: conns}
	ctx := context.Background()
	org := &levelCall{ref: levels.Ref{Kind: levels.Org, ID: "github.com:5"}}
	if offered(repoSourceChoices(ctx, app, "acme/app")) || offered(levelSourceChoices(ctx, app, org)) || offered(sourceChoices(nil)) {
		t.Fatal("offered with no connection")
	}
	conns.rows = map[string]store.Connection{"c-1": {ID: "c-1", Level: "org", LevelID: "github.com:5", Integration: "confluence",
		MayServe: []string{"acme/app"}, SealedSecret: []byte("sealed")}}
	if !offered(repoSourceChoices(ctx, app, "acme/app")) || !offered(levelSourceChoices(ctx, app, org)) {
		t.Error("not offered where it is connected")
	}
	project := &levelCall{ref: levels.Ref{Kind: levels.Group, ID: "github.com:5"}}
	if offered(repoSourceChoices(ctx, app, "acme/other")) || offered(levelSourceChoices(ctx, app, project)) || offered(sourceChoices(nil)) {
		t.Error("offered where it isn't connected")
	}
}

// A Confluence page listed on a repository's Rules that no workspace
// connection covers says so (#1141), and stops saying it once one serves
// the repository; on a workspace's Rules its admin gets a link to
// Settings › Workspace › Documents, anyone else "Ask an admin of the
// workspace."
func TestAgentRulesSaysConfluenceIsNotConnected(t *testing.T) {
	t.Parallel()
	page := agentrules.Reference{Source: "confluence", Address: "https://acme.atlassian.net/wiki/spaces/ENG/pages/1", Title: "Runbook", AddedBy: "1"}
	srv, app, _, _, c := undoSite(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentReferences = []agentrules.Reference{page} }); err != nil {
		t.Fatal(err)
	}
	conns := &fakeConnections{}
	app.Connections = conns
	app.Launch.Store = &fakeRefs{}
	_, sec := agentRulesGet(t, c, srv.URL, "")
	wantIn(t, "not connected", sec, "Confluence isn&#39;t connected for this repository.", "Ask an admin of the workspace.")
	conns.mu.Lock()
	conns.rows = map[string]store.Connection{"c-1": {ID: "c-1", Level: "org", LevelID: "github.com:5", Integration: "confluence",
		MayServe: []string{"acme/app"}, SealedSecret: []byte("sealed")}}
	conns.mu.Unlock()
	_, sec = agentRulesGet(t, c, srv.URL, "")
	wantNotIn(t, "connected", sec, "isn&#39;t connected")

	o := newLevelPageSite(t)
	o.app.Connections = &fakeConnections{}
	o.app.Launch.Store = &refsDB{}
	o.fl.put(apiOrg, levels.References, levels.Entry{Value: []agentrules.Reference{page}})
	_, got := o.get(agentRulesPanel)
	wantIn(t, "workspace admin", agentRulesFold(t, got), "Confluence isn't connected for this workspace.", `<a href="/w/acme/defaults?open=d6">Connect it on Defaults</a>`)
	if len(docconnect.NotConnectedLines(sources.Default.All(), nil, "workspace", []string{"web"}, "")) != 0 {
		t.Error("a line for a source with no document listed")
	}
}
