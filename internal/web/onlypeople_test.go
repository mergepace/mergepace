package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// Only people approve, where nobody but whoever opens a pull request can
// approve one (#1579): every place that saves it says so first.

const (
	nothingMerges = "Nobody else here can approve, so nothing will merge."
	giveAccess    = `/acme/app/settings/access"`
)

func approversAre(logins ...string) func(context.Context, string, string) ([]string, error) {
	return func(context.Context, string, string) ([]string, error) { return logins, nil }
}

func approversUnread(context.Context, string, string) ([]string, error) {
	return nil, errors.New("down")
}

func peopleApprove(t *testing.T) mergerule.Policy {
	t.Helper()
	p, ok := mergerule.Preset("people_approve")
	if !ok {
		t.Fatal("no people_approve")
	}
	return p
}

func TestOnlyPeopleApproveAsksWhereNobodyElseCan(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.approversFn = approversAre("octo")
	send := func(form url.Values) string {
		t.Helper()
		code, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/level", form)
		if code != http.StatusOK {
			t.Fatalf("%d\n%s", code, panelText(body))
		}
		return body
	}
	form := panelForm(p.open("level"))
	form.Set("merge", "people_approve")
	body := send(form)
	inOrder(t, body, "Nobody else here can approve, so every change will wait.", nothingMerges, giveAccess, ">Add someone</a>", ">Save anyway</button>", ">Keep it as it is</a>")
	if strings.Contains(body, "Looser:") || p.saved(levels.Merge) != nil {
		t.Fatalf("saved, or called looser\n%s", panelText(body))
	}
	has(t, send(panelUseIt(body)), "Saved: ")
	if got, _ := p.saved(levels.Merge).(mergerule.Policy); got.Default.PeopleNeeded() != 1 {
		t.Fatalf("Save anyway saved %+v", got.Default)
	}
	// Once it is in force, nothing asks it again.
	form = panelForm(p.open("level"))
	lacks(t, send(form), nothingMerges)
}

func TestOnlyPeopleApproveSavesWhereSomebodyElseCan(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.approversFn = approversAre("octo", "dana")
	form := panelForm(p.open("level"))
	form.Set("merge", "people_approve")
	_, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/level", form)
	has(t, body, "Saved: ")
	lacks(t, body, "ui-looser", "who can approve")
}

// Who can approve can't be read: it saves as before, and says it can't tell.
func TestOnlyPeopleApproveUnread(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.approversFn = approversUnread
	form := panelForm(p.open("level"))
	form.Set("merge", "people_approve")
	_, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/level", form)
	has(t, body, "Saved: ", "Mergepace can't read on GitHub who can approve here just now. If nobody else can, nothing will merge.")
	lacks(t, body, "ui-looser")
}

// Without settings at levels the panel saves in the repository's own settings,
// and asks the same.
func TestOnlyPeopleApproveAsksWithoutLevels(t *testing.T) {
	t.Parallel()
	site, app := settingsSite(t)
	app.approversFn = approversAre("octo")
	p := &panelSite{t: t, srv: site, app: app, c: noFollow()}
	form := panelForm(p.open("level"))
	form.Set("merge", "people_approve")
	_, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/level", form)
	has(t, body, nothingMerges, ">Save anyway</button>")
	if st, _ := app.Settings.Get("acme/app"); st.Merge != nil {
		t.Fatal("saved before the yes")
	}
}

func TestOnlyPeopleApproveOnTheFirstRun(t *testing.T) {
	t.Parallel()
	s, _, page, press := newLandSite(t)
	s.approversFn = approversAre("octo")
	s.Settings.Base.Merge = peopleApprove(t)
	form := formAfter(t, page(landScreen), `id="first-land"`)
	_, body := press(form)
	inOrder(t, body, nothingMerges, giveAccess, ">Add someone</a>", ">Save anyway</button>", ">Not now</a>")
	if n := len(filledButton.FindAllString(body, -1)); n != 1 {
		t.Errorf("%d filled buttons, want 1", n)
	}
	if m, _ := s.modeOf("acme/app"); m != settings.ModeWatch {
		t.Fatalf("turned on before the yes: %q", m)
	}
	resp, body := press(formAfter(t, body, `<form method="post" action="/r/acme/app/start/land" class="ui-act">`))
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("Save anyway: %d\n%s", resp.StatusCode, body)
	}
	if m, _ := s.modeOf("acme/app"); m != settings.ModeFull {
		t.Errorf("not turned on: %q", m)
	}
}

func TestFirstRunSaysWhenItCantReadWhoApproves(t *testing.T) {
	t.Parallel()
	s, _, page, _ := newLandSite(t)
	s.approversFn = approversUnread
	lacks(t, page(landScreen), "who can approve here just now")
	s.Settings.Base.Merge = peopleApprove(t)
	has(t, page(landScreen), "who can approve here just now")
}

// The pick on the first run's How careful, the way every pick of Change who
// may merge is saved.
func TestOnlyPeopleApproveAsAnAnswer(t *testing.T) {
	t.Parallel()
	site, s, h, _, _ := firstApp(t)
	h.installed.Store(true)
	s.approversFn = approversAre("octo")
	browser, _ := signIn(t, site, "good")
	c := keepJar(browser)
	pick := url.Values{"action": {"answer:people_approve"}, "page": {firstRunPage}, "v": {carefulVersion(t, pageOK(t, browser, site.URL+"/start?repo=acme/app&step=careful"))}}
	_, body := sendMerge(t, c, site.URL, pick)
	inOrder(t, body, "Nobody else here can approve, so only risky files that a reviewer agent approves will merge.", giveAccess, ">Add someone</a>", ">Save anyway</button>")
	if st, _ := s.Settings.Get("acme/app"); st.Merge != nil {
		t.Fatal("saved before the yes")
	}
	pick.Set("confirm", "1")
	if resp, _ := sendMerge(t, c, site.URL, pick); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("Save anyway: %d", resp.StatusCode)
	}
	if st, _ := s.Settings.Get("acme/app"); st.Merge == nil || st.Merge.Default.PeopleNeeded() != 1 {
		t.Error("Save anyway saved nothing")
	}
}

func TestOnlyPeopleApproveAsAWorkspaceDefault(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	o.app.approversFn = approversAre("octo")
	body := o.pickDefault("/w/acme", "level", "merge", "people_approve", "0")
	inOrder(t, body, "Nobody else can approve in acme/app, so nothing will merge there.", giveAccess, ">Add someone</a>", ">Save anyway</button>")

	// A repository with rules of its own doesn't follow the workspace.
	own, _ := mergerule.Preset("tests_pass")
	o.fl.put(apiRepo, levels.Merge, levels.Entry{Value: own})
	o.app.LevelsChanged()
	lacks(t, o.pickDefault("/w/acme", "level", "merge", "people_approve", "0"), "Nobody else")
}

func TestWorkspaceDefaultSaysWhatItCantRead(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	o.app.approversFn = approversUnread
	has(t, o.pickDefault("/w/acme", "level", "merge", "people_approve", "0"), "Saved: ", "who can approve in acme/app just now")
}

func TestOnlyPeopleApproveInTheAPIsAnswer(t *testing.T) {
	t.Parallel()
	const at = "/api/v1/levels/settings/merge?repo=acme%2Fapp"
	for name, tc := range map[string]struct {
		approvers func(context.Context, string, string) ([]string, error)
		want      string
	}{
		"nobody else":   {approversAre("octo"), "Saved. " + nothingMerges},
		"somebody else": {approversAre("octo", "dana"), "Saved."},
		"unread":        {approversUnread, "Saved. Mergepace can't read on GitHub who can approve here just now. If nobody else can, nothing will merge."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := newLevelPageSite(t)
			o.app.approversFn = tc.approvers
			code, out, _ := levelsCall(t, o.h, http.MethodPut, at, putBody(t, peopleApprove(t), 0), o.signedIn)
			if code != http.StatusOK || out["message"] != tc.want {
				t.Errorf("%d %v, want %q", code, out, tc.want)
			}
		})
	}
}
