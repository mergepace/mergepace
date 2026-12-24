package operator

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	op "github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/store"
)

// fixFake is wsFake with saved fixes.
type fixFake struct {
	*fake
	fmu       sync.Mutex
	fixes     []store.OperatorFix
	fixesDown bool
	askDown   bool
}

func (f *fixFake) OperatorFixes(_ context.Context, owner string) ([]store.OperatorFix, error) {
	f.fmu.Lock()
	defer f.fmu.Unlock()
	if f.fixesDown {
		return nil, errDown
	}
	var out []store.OperatorFix
	for _, x := range f.fixes {
		if x.Owner == owner {
			out = append(out, x)
		}
	}
	return out, nil
}

func (f *fixFake) AskOperatorFix(_ context.Context, id int64, to op.FixState, by, why string, at time.Time) (bool, error) {
	f.fmu.Lock()
	defer f.fmu.Unlock()
	if f.askDown {
		return false, errDown
	}
	for i := range f.fixes {
		x := &f.fixes[i]
		if x.ID != id || !x.State.MayAsk(to) {
			continue
		}
		x.State = to
		if to == op.FixAsked {
			x.AskedBy, x.AskedWhy, x.AskedAt = by, why, at
		} else {
			x.SuggestedBy, x.SuggestedWhy, x.SuggestedAt = by, why, at
		}
		return true, nil
	}
	return false, nil
}

func (f *fixFake) state(id int64) op.FixState {
	f.fmu.Lock()
	defer f.fmu.Unlock()
	for _, x := range f.fixes {
		if x.ID == id {
			return x.State
		}
	}
	return ""
}

func (f *fixFake) logged() []store.OperatorAct {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]store.OperatorAct(nil), f.acts...)
}

// fixesFake is acme stuck in acme/secret-app (#4, Repository 2) with a
// safe fix on offer for it, and another place with none.
func fixesFake() *fixFake {
	f := &fixFake{fake: wsFake()}
	f.cases[0].Places = append(f.cases[0].Places, store.OperatorPlace{Repo: "acme/first", Ref: "#9", Since: t0.Add(-time.Hour)})
	f.fixes = []store.OperatorFix{
		{ID: 11, Owner: "acme", Repo: "acme/secret-app", Action: recovery.HandOutAgain, Target: "#4", For: "#4", State: op.FixOffered, Offered: t0.Add(-time.Hour)},
	}
	return f
}

// modes answers each repository's mode, and counts the fresh reads.
type modes struct {
	mu    sync.Mutex
	by    map[string]recovery.Mode
	down  bool
	fresh int
	woken []string
}

func (m *modes) tune(d *Deps) {
	wsTune(uses{}, nil, "")(d)
	d.Mode = func(_ context.Context, repo string, fresh bool) (recovery.Mode, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if fresh {
			m.fresh++
		}
		if m.down {
			return "", errDown
		}
		return m.by[repo], nil
	}
	d.Wake = func(_ context.Context, repo string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.woken = append(m.woken, repo)
	}
}

func (m *modes) set(mode recovery.Mode) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.by["acme/secret-app"] = mode
}

// press posts to fix id with htmx, as the page does.
func press(t *testing.T, base string, id string, form url.Values, hx bool, auth string) (int, string, string) {
	t.Helper()
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequest("POST", base+"/admin/workspace/acme/fix/"+id, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if hx {
		req.Header.Set("HX-Request", "true")
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

// served is f's pages, run by the server's admin signed in as login, with
// the fixes in its store.
func served(t *testing.T, f *fixFake, m *modes, login string) string {
	t.Helper()
	return siteWithStore(t, f, true, login, m.tune)
}

func siteWithStore(t *testing.T, f *fixFake, admin bool, login string, tune func(*Deps)) string {
	t.Helper()
	return siteWith(t, f.fake, admin, login, func(d *Deps) {
		tune(d)
		d.Store = func() Store { return f }
	}).URL
}

func newModes(mode recovery.Mode) *modes {
	return &modes{by: map[string]recovery.Mode{"acme/secret-app": mode, "acme/first": recovery.ModeFix}}
}

// Where the repository is on "Fix what's safe" the button names the
// action; elsewhere it reads "Suggest it"; a stuck thing with no fix says
// a person there decides; beside the button it says the workspace sees it.
func TestWorkspaceShowsEachStuckThingsSafeFix(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		mode         recovery.Mode
		button, line string
	}{
		{recovery.ModeFix, ">Hand out again<", "This workspace lets Mergepace fix what's safe, so you can too."},
		{recovery.ModeTell, ">Suggest it<", "so a fix you suggest goes to its admins to apply."},
		{recovery.ModeOff, ">Suggest it<", "so a fix you suggest goes to its admins to apply."},
	} {
		_, _, body := do(t, "GET", served(t, fixesFake(), newModes(c.mode), "me")+"/admin/workspace/acme", nil)
		for _, want := range []string{c.button, fixSeen, "Why? (saved in the log, and shown to them)", "stuck: [Repository 1 Requested changes not made 1 hour " + NoFix + "]", c.line} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: no %q:\n%s", c.mode, want, body)
			}
		}
	}
	m := newModes(recovery.ModeFix)
	m.down = true // unknown counts as not "Fix what's safe"
	if _, _, body := do(t, "GET", served(t, fixesFake(), m, "me")+"/admin/workspace/acme", nil); !strings.Contains(body, ">Suggest it<") || strings.Contains(body, ">Hand out again<") {
		t.Errorf("mode unread:\n%s", body)
	}
	f := fixesFake()
	f.fixesDown = true
	if _, _, body := do(t, "GET", served(t, f, m, "me")+"/admin/workspace/acme", nil); !strings.Contains(body, "couldn&#39;t read its fixes just now") || !strings.Contains(body, "stuck: [Repository 2") {
		t.Errorf("fixes unread:\n%s", body)
	}
}

// A press needs a reason, asks the fix to run where the repository is on
// "Fix what's safe" (read fresh), wakes its run, writes a line in the log,
// and answers with the row saying how it goes, reading itself again.
func TestPressingAFixAsksItWithAReasonAndLogsIt(t *testing.T) {
	t.Parallel()
	f, m := fixesFake(), newModes(recovery.ModeFix)
	base := served(t, f, m, "me")
	code, _, body := press(t, base, "11", url.Values{"do": {"run"}, "why": {"  "}}, true, "")
	if code != http.StatusOK || !strings.Contains(body, "Say why") || f.state(11) != op.FixOffered || len(f.logged()) != 2 {
		t.Fatalf("no reason: %d %s, state %s, log %v", code, body, f.state(11), f.logged())
	}
	code, _, body = press(t, base, "11", url.Values{"do": {"run"}, "why": {"Waited all day"}}, true, "")
	if code != http.StatusOK || f.state(11) != op.FixAsked {
		t.Fatalf("press: %d %s, state %s", code, body, f.state(11))
	}
	for _, want := range []string{`id="fix-11"`, "Asked by me just now: hand out again.", `hx-get="/admin/workspace/acme/fix/11?back=0"`, `hx-trigger="every 10s"`} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in the row:\n%s", want, body)
		}
	}
	acts := f.logged()
	if last := acts[len(acts)-1]; last.By != "me" || last.Owner != "acme" || last.Why != "Waited all day" || last.What != "Asked Mergepace to hand out again in Repository 2" {
		t.Errorf("log line %+v", last)
	}
	if m.fresh == 0 || len(m.woken) != 1 || m.woken[0] != "acme/secret-app" {
		t.Errorf("fresh reads %d, woken %v", m.fresh, m.woken)
	}
	// A second press asks nothing more and says so.
	code, _, body = press(t, base, "11", url.Values{"do": {"run"}, "why": {"Again"}}, true, "")
	if code != http.StatusOK || !strings.Contains(body, "Someone pressed this already") || len(f.logged()) != len(acts) {
		t.Errorf("second press: %d %s, log %d", code, body, len(f.logged()))
	}
}

// A run is asked only while the repository is on "Fix what's safe", read
// fresh at the press: changed since the page drew, or unknown, nothing is
// asked. Suggest it sends the fix to the workspace's admins instead.
func TestAFixRunsOnlyWhereTheWorkspaceLetsIt(t *testing.T) {
	t.Parallel()
	f, m := fixesFake(), newModes(recovery.ModeFix)
	base := served(t, f, m, "me")
	m.set(recovery.ModeTell) // changed after the page drew "Hand out again"
	code, _, body := press(t, base, "11", url.Values{"do": {"run"}, "why": {"Stuck"}}, true, "")
	if code != http.StatusOK || !strings.Contains(body, `isn&#39;t on &#34;Fix what&#39;s safe&#34; now, so nothing ran`) || f.state(11) != op.FixOffered || !strings.Contains(body, ">Suggest it<") {
		t.Errorf("mode changed: %d %s, state %s", code, body, f.state(11))
	}
	m.set(recovery.ModeFix)
	m.down = true
	if press(t, base, "11", url.Values{"do": {"run"}, "why": {"Stuck"}}, true, ""); f.state(11) != op.FixOffered {
		t.Errorf("mode unread: asked anyway")
	}
	m.down = false
	m.set(recovery.ModeTell)
	_, _, body = press(t, base, "11", url.Values{"do": {"suggest"}, "why": {"Stuck"}}, true, "")
	if f.state(11) != op.FixSuggested || !strings.Contains(body, "Suggested by me just now: hand out again. Its admins apply it with one press.") || strings.Contains(body, "hx-get") {
		t.Errorf("suggest: state %s\n%s", f.state(11), body)
	}
	acts := f.logged()
	if last := acts[len(acts)-1]; last.What != "Suggested to its admins: hand out again in Repository 2" || last.Why != "Stuck" {
		t.Errorf("log line %+v", last)
	}
	if len(m.woken) != 0 {
		t.Errorf("a suggestion woke the run: %v", m.woken)
	}
}

// Only a person signed in on the page can press: not a key, the API or an
// agent (a request with its own credentials), and nobody who doesn't run
// the server.
func TestOnlyAPersonSignedInOnThePageCanPress(t *testing.T) {
	t.Parallel()
	f, m := fixesFake(), newModes(recovery.ModeFix)
	form := url.Values{"do": {"run"}, "why": {"Stuck"}}
	if code, _, _ := press(t, served(t, f, m, ""), "11", form, true, ""); code != http.StatusForbidden {
		t.Errorf("nobody signed in: %d", code)
	}
	if code, _, _ := press(t, served(t, f, m, "me"), "11", form, true, "Bearer mp_key"); code != http.StatusForbidden {
		t.Errorf("with a key: %d", code)
	}
	if code, _, _ := press(t, siteWithStore(t, f, false, "me", m.tune), "11", form, true, ""); code != http.StatusNotFound {
		t.Errorf("someone who doesn't run the server: %d", code)
	}
	if f.state(11) != op.FixOffered || len(f.logged()) != 2 || len(m.woken) != 0 {
		t.Errorf("something was asked: %s, log %v, woken %v", f.state(11), f.logged(), m.woken)
	}
	// Another workspace's address finds nothing.
	c := &http.Client{}
	req, _ := http.NewRequest("POST", served(t, f, m, "me")+"/admin/workspace/other/fix/11", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || f.state(11) != op.FixOffered {
		t.Errorf("another workspace's fix: %d, %s", resp.StatusCode, f.state(11))
	}
}

// Without script a press goes back to the page it was on; a refusal says
// why.
func TestPressingWithoutScriptGoesBack(t *testing.T) {
	t.Parallel()
	f, m := fixesFake(), newModes(recovery.ModeFix)
	base := served(t, f, m, "me")
	if code, _, body := press(t, base, "11", url.Values{"do": {"run"}}, false, ""); code != http.StatusBadRequest || !strings.Contains(body, "Say why") {
		t.Errorf("no reason: %d %s", code, body)
	}
	if code, loc, _ := press(t, base, "11", url.Values{"do": {"run"}, "why": {"Stuck"}, "back": {"1"}}, false, ""); code != http.StatusSeeOther || loc != "/admin/case/1" || f.state(11) != op.FixAsked {
		t.Errorf("from the case: %d %q %s", code, loc, f.state(11))
	}
}

// The row says how it goes: asked, done with what was done, or refused
// with why, and reads itself again only while it is asked.
func TestAFixSaysHowItWent(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		fix  store.OperatorFix
		want string
		poll bool
	}{
		{store.OperatorFix{State: op.FixAsked, AskedBy: "me", AskedAt: t0.Add(-2 * time.Minute)}, "Asked by me 2 minutes ago: hand out again.", true},
		{store.OperatorFix{State: op.FixDone, Result: "handed #4 out again", Ended: t0}, "Done: Handed #4 out again.", false},
		{store.OperatorFix{State: op.FixRefused, Result: "didn't hand_out_again #4: it no longer applies", Ended: t0}, "Refused: Didn&#39;t hand_out_again #4: it no longer applies.", false},
		{store.OperatorFix{State: op.FixGone, Ended: t0}, "Not needed: it moved on before Mergepace did it.", false},
	} {
		f, m := fixesFake(), newModes(recovery.ModeFix)
		x := &f.fixes[0]
		x.State, x.AskedBy, x.AskedAt, x.Result, x.Ended = c.fix.State, c.fix.AskedBy, c.fix.AskedAt, c.fix.Result, c.fix.Ended
		base := served(t, f, m, "me")
		req, _ := http.NewRequest("GET", base+"/admin/workspace/acme/fix/11", nil)
		req.Header.Set("HX-Request", "true")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if got := string(raw); !strings.Contains(got, c.want) || strings.Contains(got, "hx-get") != c.poll || strings.Contains(got, "<form") {
			t.Errorf("%s: want %q, poll %v:\n%s", c.fix.State, c.want, c.poll, got)
		}
		if _, _, page := do(t, "GET", base+"/admin/workspace/acme", nil); !strings.Contains(page, c.want) {
			t.Errorf("%s: the page doesn't say %q:\n%s", c.fix.State, c.want, page)
		}
	}
	// An ended fix older than a day no longer shows on its stuck thing.
	f := fixesFake()
	f.fixes[0].State, f.fixes[0].Ended = op.FixDone, t0.Add(-25*time.Hour)
	if _, _, page := do(t, "GET", served(t, f, newModes(recovery.ModeFix), "me")+"/admin/workspace/acme", nil); !strings.Contains(page, "stuck: [Repository 2 Requested changes not made 4 hours "+NoFix+"]") {
		t.Errorf("an old fix still shows:\n%s", page)
	}
}

// A case of stuck work shows each place's safe fix, pressed from the case.
func TestACaseShowsItsSafeFixes(t *testing.T) {
	t.Parallel()
	f, m := fixesFake(), newModes(recovery.ModeFix)
	_, _, body := do(t, "GET", served(t, f, m, "me")+"/admin/case/1", nil)
	for _, want := range []string{"Repository 2, #4: stuck since 4 hours ago.\nfix: <div id=\"fix-11\">", ">Hand out again<", `name="back" value="1"`, "Repository 1, #9: stuck since 1 hours ago.\nfix: " + NoFix} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q:\n%s", want, body)
		}
	}
	if _, _, body := do(t, "GET", served(t, f, m, "me")+"/admin/case/2", nil); strings.Contains(body, "fix: ") {
		t.Errorf("a server error's case shows fixes:\n%s", body)
	}
}

// A live fix that no stuck thing on the page is for still shows, on its
// own row.
func TestAFixWithNoStuckThingHasItsOwnRow(t *testing.T) {
	t.Parallel()
	f := fixesFake()
	f.fixes = append(f.fixes, store.OperatorFix{ID: 12, Owner: "acme", Repo: "acme/first", Action: recovery.PauseConnection, Target: "connection 1", For: "connection 1", State: op.FixOffered, Offered: t0.Add(-3 * time.Hour)})
	_, _, body := do(t, "GET", served(t, f, newModes(recovery.ModeFix), "me")+"/admin/workspace/acme", nil)
	if !strings.Contains(body, "stuck: [Repository 1 Stuck work with a safe fix 3 hours <div id=\"fix-12\">") || !strings.Contains(body, ">Pause the connection<") {
		t.Errorf("no row of its own:\n%s", body)
	}
}

// Every safe action but asking a person has a button; anything else none.
func TestEveryFixHasAButton(t *testing.T) {
	t.Parallel()
	for _, a := range recovery.SafeList {
		if (fixLabel(a) == "") != (a == recovery.AskPerson) {
			t.Errorf("%s: label %q", a, fixLabel(a))
		}
	}
	if fixLabel("delete_everything") != "" {
		t.Error("an unknown action has a button")
	}
}
