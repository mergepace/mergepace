package web

import (
	"html"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/settings"
)

func TestPostedRoles(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"none is every role", nil, nil},
		{"all four is every role", []string{"improver", "planner", "reviewer", "builder"}, nil},
		{"some, in the list's order", []string{"reviewer", "builder"}, []string{"builder", "reviewer"}},
		{"an unknown name stays so the save is refused", []string{"builder", "boss"}, []string{"builder", "boss"}},
		{"only an unknown name never means every role", []string{"boss"}, []string{"boss"}},
	}
	for _, c := range cases {
		if got := postedRoles(c.in); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// The Add and edit forms have a "For" choice, saved as the rule's roles, and
// the list shows them; changing them asks first ("Looser:") like editing the
// text does.
func TestAgentRulesChooseRoles(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	sec := agentRulesPost(t, c, srv.URL, url.Values{"action": {"save"}, "new_title": {"Small steps"}, "new_text": {"One change per pull request."},
		"new_role": {"builder", "reviewer"}})
	if st := agentSaved(t, app); len(st.AgentRules) != 1 || !slices.Equal(st.AgentRules[0].Roles, []string{"builder", "reviewer"}) {
		t.Fatalf("new rule: %+v", st.AgentRules)
	}
	if _, sec = agentRulesGet(t, c, srv.URL, ""); !strings.Contains(sec, "For builders and reviewers.") {
		t.Errorf("the list doesn't show the roles:\n%s", sec)
	}
	// Change the roles to the planner only: it asks first, then saves.
	ed := url.Values{"action": {"save"}, "rule_title.0": {"Small steps"}, "rule_text.0": {"One change per pull request."},
		"rule_roles.0": {"1"}, "rule_role.0": {"planner"}}
	sec = agentRulesPost(t, c, srv.URL, ed)
	confirm := regexp.MustCompile(`name="confirm" value="([^"]*)"`).FindStringSubmatch(sec)
	v := agentRulesVersionField.FindStringSubmatch(sec)
	if confirm == nil || v == nil {
		t.Fatalf("changing the roles asks nothing:\n%s", sec)
	}
	if st := agentSaved(t, app); !slices.Equal(st.AgentRules[0].Roles, []string{"builder", "reviewer"}) {
		t.Fatalf("saved before the question was answered: %+v", st.AgentRules)
	}
	ed.Set("confirm", html.UnescapeString(confirm[1]))
	ed.Set("v", v[1])
	agentRulesPost(t, c, srv.URL, ed)
	if st := agentSaved(t, app); !slices.Equal(st.AgentRules[0].Roles, []string{"planner"}) {
		t.Fatalf("after the change: %+v", st.AgentRules)
	}
	// A form that doesn't show the roles keeps them.
	agentRulesPost(t, c, srv.URL, url.Values{"action": {"save"}, "new_title": {"Another"}, "new_text": {"Text."}})
	st := agentSaved(t, app)
	if len(st.AgentRules) != 2 || !slices.Equal(st.AgentRules[0].Roles, []string{"planner"}) || len(st.AgentRules[1].Roles) != 0 {
		t.Fatalf("roles after an unrelated save: %+v", st.AgentRules)
	}
}

// A role Mergepace doesn't know is refused, never saved as every role.
func TestAgentRulesRefuseUnknownRole(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentRules = []agentrules.Block{{Title: "Keep", Text: "Text."}}
	}); err != nil {
		t.Fatal(err)
	}
	agentRulesPost(t, c, srv.URL, url.Values{"action": {"save"}, "new_title": {"Boss rule"}, "new_text": {"Text."}, "new_role": {"boss"}})
	if st := agentSaved(t, app); len(st.AgentRules) != 1 {
		t.Fatalf("saved a rule for an unknown role: %+v", st.AgentRules)
	}
}
