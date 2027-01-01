package operator

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentswitch"
	"github.com/mergepace/mergepace/internal/agentswitch/agentswitchtest"
)

// agentsSite is This server with two agents, pressed by login.
func agentsSite(t *testing.T, login string) (*fake, *agentswitchtest.Facts, string) {
	t.Helper()
	f, facts := twoCases(), &agentswitchtest.Facts{}
	switches := agentswitch.New(facts.Open, func() time.Time { return t0 })
	s := siteWith(t, f, true, login, func(d *Deps) {
		d.Agents = func() AgentSwitches {
			return AgentSwitches{List: []agentswitch.Agent{{Name: "one", Title: "One"}, {Name: "two", Title: "Two"}}, Switches: switches}
		}
		d.Render = func(w http.ResponseWriter, _ *http.Request, v *View) {
			fmt.Fprintf(w, "problem: %s\nnotice: %s\npress %v unread %v\n", v.Problem, v.Notice, v.Agents.Press, v.Agents.Unread)
			for _, a := range v.Agents.Rows {
				fmt.Fprintf(w, "%s off %v [%s] %s\n", a.Title, a.Off, a.Row[0].Pill.Text, a.Row[0].Line)
			}
		}
	})
	return f, facts, s.URL + "/admin/server"
}

func TestTurnAnAgentOffAndOn(t *testing.T) {
	t.Parallel()
	f, _, at := agentsSite(t, "me")
	if _, _, body := do(t, "GET", at, nil); !strings.Contains(body, "press true") || !strings.Contains(body, "One off false [On]") {
		t.Fatalf("before: %s", body)
	}
	code, to, _ := do(t, "POST", at+"/agent/one", url.Values{"to": {"off"}, "why": {"closed"}})
	if code != http.StatusSeeOther || to != "/admin/server?turned=one" {
		t.Fatalf("turn off: %d %q", code, to)
	}
	_, _, body := do(t, "GET", at+"?turned=one", nil)
	for _, want := range []string{"notice: One is off for everyone", "One off true [Off] Off since", "It closed, or is about to.", "Two off false [On]"} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in:\n%s", want, body)
		}
	}
	if code, _, _ := do(t, "POST", at+"/agent/one", url.Values{"to": {"on"}, "why": {"works"}}); code != http.StatusSeeOther {
		t.Fatalf("turn on: %d", code)
	}
	if _, _, body := do(t, "GET", at+"?turned=one", nil); !strings.Contains(body, "notice: One is on for everyone") || !strings.Contains(body, "One off false") {
		t.Errorf("on again:\n%s", body)
	}
	var log []string
	for _, a := range f.acts {
		log = append(log, a.By+": "+a.What+": "+a.Why)
	}
	if got := strings.Join(log, "; "); got != "me: Turned One off for everyone: It closed, or is about to; me: Turned One on for everyone: It works again" {
		t.Errorf("the log: %s", got)
	}
}

// A press without what it needs changes nothing and says what to do.
func TestTurnAnAgentRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, login, agent string
		form               url.Values
		down               bool
		code               int
		want               string
	}{
		{"no reason", "me", "one", url.Values{"to": {"off"}}, false, http.StatusBadRequest, "Pick why you turn One off"},
		{"the other way's reason", "me", "one", url.Values{"to": {"on"}, "why": {"closed"}}, false, http.StatusBadRequest, "Pick why you turn One on"},
		{"neither on nor off", "me", "one", url.Values{"why": {"closed"}}, false, http.StatusBadRequest, "Nothing changed"},
		{"nobody signed in", "", "one", url.Values{"to": {"off"}, "why": {"closed"}}, false, http.StatusForbidden, "needs you signed in"},
		{"no such agent", "me", "three", url.Values{"to": {"off"}, "why": {"closed"}}, false, http.StatusNotFound, "not found"},
		{"no database", "me", "one", url.Values{"to": {"off"}, "why": {"closed"}}, true, http.StatusServiceUnavailable, "couldn't save it just now"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f, facts, at := agentsSite(t, c.login)
			if c.down {
				facts.Err = errors.New("down")
			}
			code, _, body := do(t, "POST", at+"/agent/"+c.agent, c.form)
			if code != c.code || !strings.Contains(body, c.want) {
				t.Errorf("%d, want %d with %q:\n%s", code, c.code, c.want, body)
			}
			if len(facts.Saved) != 0 || len(f.acts) != 0 {
				t.Errorf("something changed: %v %v", facts.Saved, f.acts)
			}
		})
	}
}
