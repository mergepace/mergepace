package help

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/store"
)

func act(id int64, what, why string, report bool) store.WorkspaceAct {
	return store.WorkspaceAct{ID: id, At: t0.Add(time.Duration(id) * time.Minute), What: what, Why: why, Report: report}
}

func eventTexts(ws FromWorkspace) []string {
	var out []string
	for _, e := range ws.Timeline.Events {
		out = append(out, e.What+" "+e.Why)
	}
	return out
}

// Only a workspace's admins see its lines, asked on each open; anyone
// else sees no sign that there are any, also when they ask for that
// workspace by name (#865).
func TestHelpFromOnlyAdmins(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.acts.Lines = map[string][]store.WorkspaceAct{
		"acme":  {act(1, "Paused the workspace", "Too many failed runs.", false)},
		"other": {act(2, "Blocked the workspace", "Abuse.", false)},
	}
	s.admins = Admins{Owners: []string{"acme"}}
	rec, v := s.get(t, FromPath)
	if rec.Code != http.StatusOK || v == nil || v.Page != PageFrom || v.From == nil {
		t.Fatalf("page: %d %+v", rec.Code, v)
	}
	if len(v.From.Workspaces) != 1 || v.From.Workspaces[0].Name != "acme" || len(v.From.Workspaces[0].Timeline.Events) != 1 {
		t.Fatalf("workspaces: %+v", v.From.Workspaces)
	}
	// Another workspace by name: the page as it is for them, never read.
	rec, _ = s.get(t, FromPath+"?workspace=other")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != FromPath {
		t.Errorf("another workspace: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// No longer an admin: the next open shows nothing, and says nothing
	// about lines.
	s.admins = Admins{}
	_, v = s.get(t, FromPath)
	if !v.From.None || len(v.From.Workspaces) != 0 {
		t.Errorf("not an admin: %+v", v.From)
	}
	if asked := s.acts.Asked(); slices.Contains(asked, "other") || len(asked) != 1 {
		t.Errorf("lines read: %q, want acme's once", asked)
	}
	// Signed out: how to sign in, nothing else.
	s.who = 0
	_, v = s.get(t, FromPath)
	if v == nil || v.Page != PageSignIn || v.From != nil || !strings.Contains(v.SignIn, url.QueryEscape(FromPath)) {
		t.Errorf("signed out: %+v", v)
	}
}

// A line names who did it as the team, never a login; a line about a
// report says only that a report was answered, without its why (#865).
func TestHelpFromWords(t *testing.T) {
	t.Parallel()
	for _, hosted := range []bool{true, false} {
		s := newSite(t)
		s.hosted = hosted
		s.admins = Admins{Owners: []string{"acme"}}
		s.acts.Lines = map[string][]store.WorkspaceAct{"acme": {
			act(1, "Asked Mergepace to unstick it in Repository 2", "Stuck for hours.", false),
			act(2, "Answered a report", "octo said: my secret plan", true),
			act(3, operator.TaskAct, operator.TaskWhy(12), true),
			act(4, "Wrote something new", "about octo's report", true),
		}}
		_, v := s.get(t, FromPath)
		who := "Whoever runs this server"
		if hosted {
			who = "Mergepace's team"
		}
		got := eventTexts(v.From.Workspaces[0])
		want := []string{
			who + " worked on a report. ",
			who + " made a report a Mergepace task. ",
			who + " answered a report. ",
			who + " asked Mergepace to unstick it in Repository 2. “Stuck for hours.”",
		}
		if !slices.Equal(got, want) {
			t.Errorf("hosted %v: lines\n%q\nwant\n%q", hosted, got, want)
		}
		if e := v.From.Workspaces[0].Timeline.Events[3]; !e.At.Equal(t0.Add(time.Minute)) {
			t.Errorf("when: %v", e.At)
		}
	}
}

// With nothing done one line says so; a read that fails says to reload
// instead; admins that couldn't be checked are said too (#865).
func TestHelpFromNothingDone(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.admins = Admins{Owners: []string{"acme"}, Unchecked: true}
	_, v := s.get(t, FromPath)
	ws := v.From.Workspaces[0]
	if ws.Empty != "Whoever runs this server hasn't done anything in acme." || len(ws.Timeline.Events) != 0 || v.From.None || !v.From.Unchecked {
		t.Errorf("nothing done: %+v %+v", v.From, ws)
	}
	s.acts.Err = errors.New("down")
	_, v = s.get(t, FromPath)
	if ws := v.From.Workspaces[0]; !ws.Unread || ws.Empty != "" {
		t.Errorf("unread: %+v", ws)
	}
	// No database: nothing was done anywhere.
	s.acts = nil
	_, v = s.get(t, FromPath)
	if ws := v.From.Workspaces[0]; ws.Empty == "" || ws.Unread {
		t.Errorf("no database: %+v", ws)
	}
}

// Pages are bounded, newest first, and the next one starts below the last
// line shown (#865).
func TestHelpFromPages(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.admins = Admins{Owners: []string{"acme"}}
	var lines []store.WorkspaceAct
	for i := range actsPage + 5 {
		lines = append(lines, act(int64(i+1), fmt.Sprintf("Wrote notice %d", i+1), "", false))
	}
	s.acts.Lines = map[string][]store.WorkspaceAct{"acme": lines}
	_, v := s.get(t, FromPath)
	ws := v.From.Workspaces[0]
	if len(ws.Timeline.Events) != actsPage || !strings.Contains(ws.Timeline.Events[0].What, fmt.Sprintf("notice %d.", actsPage+5)) || ws.Newer != "" {
		t.Fatalf("first page: %d lines, %+v", len(ws.Timeline.Events), ws)
	}
	if want := FromPath + "?workspace=acme&before=6"; ws.Older != want {
		t.Fatalf("older: %q, want %q", ws.Older, want)
	}
	_, v = s.get(t, ws.Older)
	ws = v.From.Workspaces[0]
	if len(ws.Timeline.Events) != 5 || ws.Older != "" || ws.Newer != FromPath+"?workspace=acme" {
		t.Errorf("older page: %d lines, %+v", len(ws.Timeline.Events), ws)
	}
}

// The page works with reports off, and links to the person's reports
// while they are on (#865).
func TestHelpFromReportsLink(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.admins = Admins{Owners: []string{"acme"}}
	if _, v := s.get(t, FromPath); v.From.Reports != "/support" {
		t.Errorf("reports on: link %q", v.From.Reports)
	}
	s.on = false
	if rec, v := s.get(t, FromPath); rec.Code != http.StatusOK || v.From.Reports != "" || len(v.From.Workspaces) != 1 {
		t.Errorf("reports off: %d %+v", rec.Code, v.From)
	}
}

// WorkspacesOf groups repositories by owner, by name, with the first
// repository of each, and checks at most WorkspacesMax.
func TestWorkspacesOf(t *testing.T) {
	t.Parallel()
	got := WorkspacesOf([]string{"Acme/web", "acme/app", "zeta/x", "bad", "a/b/c", "/x", "beta/y"})
	want := []Workspace{{"acme", "acme/app"}, {"beta", "beta/y"}, {"zeta", "zeta/x"}}
	if !slices.Equal(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	var many []string
	for i := range WorkspacesMax + 3 {
		many = append(many, fmt.Sprintf("o%02d/r", i))
	}
	if n := len(WorkspacesOf(many)); n != WorkspacesMax {
		t.Errorf("%d workspaces, want %d", n, WorkspacesMax)
	}
}
