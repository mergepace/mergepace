// Package linear is the task source for Linear: an adapter that registers
// itself in sources.Default. It reads the open issues of one team that carry
// a label, and moves one to the team's first "completed" state when its pull
// request merges.
//
// Everything it calls goes through integration.Client, and the "Paths:" line
// and the priority scale are the shared helpers in taskhelp. Linear's API is
// GraphQL over one address, so both calls are POSTs; reading is safe to send
// again, and so is setting a state.
package linear

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
	"github.com/mergepace/mergepace/internal/taskform"
)

// Name is the source's name: its Spec's, and Task.SourceName.
const Name = "linear"

// The options, as the Spec names them.
const (
	OptTeam  = "team"
	OptLabel = "label"
	SecKey   = "api_key"
)

// DefaultLabel is what a person doesn't have to type.
const DefaultLabel = "agent-ready"

// Endpoint is Linear's API address.
const Endpoint = "https://api.linear.app/graphql"

// teamExpr is a Linear team key: letters and digits, starting with a letter.
// Linear shows it in capitals ("ABC" in "ABC-123").
const teamExpr = `[A-Z][A-Z0-9]{0,9}`

// RefPattern is the form of ref this source owns: the team key, a dash and
// the issue's number ("ABC-123"), as Linear writes it.
const RefPattern = teamExpr + `-[1-9][0-9]{0,8}`

var (
	teamRe = regexp.MustCompile(`^` + teamExpr + `$`)
	refRe  = regexp.MustCompile(`^(` + teamExpr + `)-([1-9][0-9]{0,8})$`)
	refOwn = taskhelp.MustPattern(RefPattern)
)

// splitRef is the team key of a ref this source owns.
func splitRef(ref string) (team string, ok bool) {
	m := refRe.FindStringSubmatch(ref)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// cleanTeam checks a team key as a person typed it and returns it in
// capitals.
func cleanTeam(v string) (string, error) {
	k := strings.ToUpper(strings.TrimSpace(v))
	if !teamRe.MatchString(k) {
		return "", fmt.Errorf("the team is its key in Linear, such as ENG: it is the letters before the dash in an issue's ID (ENG-123)")
	}
	return k, nil
}

// Spec describes the source: what a person sets, and the one secret.
func Spec() integration.Spec {
	return integration.Spec{
		Name:  Name,
		Title: "Linear",
		Area:  integration.AreaTaskSource,
		Docs:  "docs/tasks/linear.md",
		Options: []integration.Option{
			{Key: OptTeam, Label: "Team", Kind: integration.OptionText,
				Help:     "The team's key, such as ENG: the letters before the dash in an issue's ID (ENG-123).",
				Validate: func(v string) error { _, err := cleanTeam(v); return err }},
			{Key: OptLabel, Label: "Label", Kind: integration.OptionText, Default: DefaultLabel,
				Help: "Open issues of the team with this label are the tasks agents can take."},
		},
		Secrets: []integration.SecretSpec{{Key: SecKey, Label: "API key", Page: "https://linear.app/settings/account/security",
			Help: "A personal API key from Linear (Settings, then Security & access). It needs the Read and Write permissions: Linear has no key that can only move issues."}},
	}
}

// Source is the registered kind of this source.
func Source() sources.Source {
	s := sources.Tracker(Spec(), refOwn, []string{"ABC-123", "ENG-1"}, New)
	s.Keyed, s.Place, s.Label = true, OptTeam, OptLabel
	s.Places = func(ctx context.Context, _, secrets map[string]string, client *integration.Client) ([]taskhelp.Place, error) {
		t := &Tracker{client: client, endpoint: Endpoint}
		if err := t.setKey(secrets[SecKey]); err != nil {
			return nil, err
		}
		return t.teams(ctx)
	}
	return s
}

func init() { sources.Default.Register(Source()) }

// Tracker is the Linear task source for one team.
type Tracker struct {
	client   *integration.Client
	endpoint string
	team     string
	label    string
	key      string
}

// New makes the source from the options and secrets (keyed as the Spec
// names them), calling Linear through client. It reaches nothing yet. It
// fails, in plain words, on a missing team or key and on a value it can't
// use.
func New(opts, secrets map[string]string, client *integration.Client) (*Tracker, error) {
	for k := range opts {
		if k != OptTeam && k != OptLabel {
			return nil, fmt.Errorf("the Linear task source has no option %q: remove it", k)
		}
	}
	for k := range secrets {
		if k != SecKey {
			return nil, fmt.Errorf("the Linear task source has no secret %q: remove it", k)
		}
	}
	t := &Tracker{client: client, endpoint: Endpoint, label: strings.TrimSpace(opts[OptLabel])}
	if t.label == "" {
		t.label = DefaultLabel
	}
	if !taskhelp.PlainText(t.label) || len(t.label) > 255 {
		return nil, fmt.Errorf("the label can't hold invisible characters or be over 255 characters long: type the label's name as Linear shows it")
	}
	if strings.TrimSpace(opts[OptTeam]) == "" {
		return nil, fmt.Errorf("say which Linear team to read, by its key, such as ENG")
	}
	var err error
	if t.team, err = cleanTeam(opts[OptTeam]); err != nil {
		return nil, err
	}
	if err := t.setKey(secrets[SecKey]); err != nil {
		return nil, err
	}
	return t, nil
}

func (t *Tracker) setKey(key string) error {
	if key == "" || strings.ContainsAny(key, "\r\n \t") {
		return fmt.Errorf("paste a Linear API key: create one in Linear under Settings, then Security & access")
	}
	t.key = key
	return nil
}

// Name is the source's name.
func (*Tracker) Name() string { return Name }

// Owns says whether ref is a Linear ref ("ABC-123").
func (*Tracker) Owns(ref string) bool {
	_, ok := splitRef(ref)
	return ok
}

// graphql sends one query to Linear and reads its data into out. Linear
// answers 200 with an "errors" list for a query it refused; that is an error
// here, in plain words, and never carries Linear's text.
func (t *Tracker) graphql(ctx context.Context, query string, vars map[string]any, out any) error {
	var resp struct {
		Data   json.RawMessage   `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	_, err := t.client.JSON(ctx, integration.Request{
		Method: http.MethodPost, URL: t.endpoint, Idempotent: true,
		Header: http.Header{"Authorization": {t.key}},
	}, map[string]any{"query": query, "variables": vars}, &resp)
	if err != nil {
		return err
	}
	if len(resp.Errors) > 0 {
		return fmt.Errorf("Linear refused the request. Check that the API key is valid and has the Read and Write permissions, and that the team's key is right.")
	}
	if len(resp.Data) == 0 || string(resp.Data) == "null" {
		return fmt.Errorf("Linear answered with something Mergepace can't read. Try again later.")
	}
	if err := json.Unmarshal(resp.Data, out); err != nil {
		return fmt.Errorf("Linear answered with something Mergepace can't read. Try again later.")
	}
	return nil
}

// pageSize is the issues asked for at a time; Linear allows up to 250.
const pageSize = 100

// Reading stops at the same bounds integration.Pages uses.
const (
	maxItems = integration.DefaultMaxItems
	maxPages = 100
)

// listQuery reads one page of the team's open issues with the label,
// oldest first. "Open" is any state that isn't completed or canceled.
const listQuery = `query($team: String!, $label: String!, $after: String, $first: Int!) {
  issues(first: $first, after: $after, orderBy: createdAt, filter: {
    team: {key: {eq: $team}}
    labels: {name: {eq: $label}}
    state: {type: {nin: ["completed", "canceled", "duplicate"]}}
  }) {
    nodes { identifier title description url createdAt priority inverseRelations { nodes { type issue { identifier } } } }
    pageInfo { hasNextPage endCursor }
  }
}`

// issue is what Tasks reads of a Linear issue.
type issue struct {
	Identifier  string    `json:"identifier"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	URL         string    `json:"url"`
	CreatedAt   time.Time `json:"createdAt"`
	Priority    int       `json:"priority"`
	// InverseRelations are the relations other issues have to this one:
	// type "blocks" with the blocker in issue.
	InverseRelations struct {
		Nodes []struct {
			Type  string `json:"type"`
			Issue struct {
				Identifier string `json:"identifier"`
			} `json:"issue"`
		} `json:"nodes"`
	} `json:"inverseRelations"`
}

// blockedBy is the issues that block this one, read from the list's own answer.
func (is issue) blockedBy() []string {
	var out []string
	for _, r := range is.InverseRelations.Nodes {
		if r.Type == "blocks" && r.Issue.Identifier != "" {
			out = append(out, r.Issue.Identifier)
		}
	}
	return out
}

// Tasks reads the team's open issues with the label, oldest first. repo (the
// Mergepace repository) isn't used: the team is the option's. Linear pages
// with a cursor in the request, so the pages are read here and not by
// integration.Pages, which follows a next address with GET.
func (t *Tracker) Tasks(ctx context.Context, repo string) ([]route.Task, error) {
	var out []route.Task
	seen := map[string]bool{}
	after := ""
	for page := 0; page < maxPages && len(out) < maxItems; page++ {
		vars := map[string]any{"team": t.team, "label": t.label, "first": pageSize, "after": nil}
		if after != "" {
			vars["after"] = after
		}
		var data struct {
			Issues struct {
				Nodes    []issue `json:"nodes"`
				PageInfo struct {
					HasNextPage bool   `json:"hasNextPage"`
					EndCursor   string `json:"endCursor"`
				} `json:"pageInfo"`
			} `json:"issues"`
		}
		if err := t.graphql(ctx, listQuery, vars, &data); err != nil {
			return nil, err
		}
		for _, is := range data.Issues.Nodes {
			team, ok := splitRef(is.Identifier)
			if !ok || team != t.team || seen[is.Identifier] || len(out) >= maxItems {
				continue
			}
			seen[is.Identifier] = true
			title := is.Title
			if title == "" || !taskhelp.PlainText(title) {
				title = is.Identifier
			}
			form := taskform.Read(is.Description)
			paths, unread := form.PathNames(), taskhelp.PathsUnread(form.PathsUnread)
			task := route.Task{
				Ref: is.Identifier, Title: title, URL: is.URL, DoneWhen: form.DoneWhenText(route.BuiltinDoneWhenMax), CheckText: route.CutCheckText(is.Description),
				Paths: paths, PathsUnread: unread, Order: is.CreatedAt, Priority: priority(is.Priority), SourceName: Name,
			}
			task.SetAfter(is.Description)
			task.SetBlockedBy(is.blockedBy())
			out = append(out, task)
		}
		pi := data.Issues.PageInfo
		if !pi.HasNextPage || pi.EndCursor == "" || pi.EndCursor == after {
			break
		}
		after = pi.EndCursor
	}
	return out, nil
}

// priority maps Linear's scale (0 none, 1 urgent, 2 high, 3 medium, 4 low)
// to 0 to 3. Medium counts 1, high 2, urgent 3; low and none are 0, and a
// number off the scale is 0 so it never raises a task.
func priority(p int) int {
	if p < 1 || p > 4 {
		return 0
	}
	return taskhelp.Priority(p, 1, 4, true)
}

// lookupQuery reads an issue by its ID ("ABC-123"), its state's kind and its
// team's key and states.
const lookupQuery = `query($id: String!) {
  issue(id: $id) {
    id
    state { type }
    team {
      key
      states { nodes { id type position } }
    }
  }
}`

// stateQuery reads the state of one issue of a team by its number, the
// archived ones too, and whether the key sees the team at all. It asks by
// team and number, not by ID: for an ID it doesn't have Linear refuses the
// whole query, which reads the same as a key that is no good.
const stateQuery = `query($team: String!, $number: Float!) {
  issues(first: 1, includeArchived: true, filter: {team: {key: {eq: $team}}, number: {eq: $number}}) {
    nodes { identifier trashed state { type } }
  }
  teams(first: 1, filter: {key: {eq: $team}}) { nodes { key } }
}`

// RefState says whether the issue ref names is open, completed or canceled
// (a duplicate counts as canceled). One in Linear's trash, or not there, is
// missing, but only while the key sees the team: an issue of a team it can't
// see looks the same. A ref of another team than the one set is not this
// source's.
func (t *Tracker) RefState(ctx context.Context, repo, ref string) (string, error) {
	team, ok := splitRef(ref)
	if !ok || team != t.team {
		return "", route.ErrRefNotHere
	}
	number, err := strconv.Atoi(strings.TrimPrefix(ref, team+"-"))
	if err != nil {
		return "", route.ErrRefNotHere
	}
	var data struct {
		Issues *struct {
			Nodes []struct {
				Identifier string `json:"identifier"`
				Trashed    bool   `json:"trashed"`
				State      struct {
					Type string `json:"type"`
				} `json:"state"`
			} `json:"nodes"`
		} `json:"issues"`
		Teams struct {
			Nodes []struct {
				Key string `json:"key"`
			} `json:"nodes"`
		} `json:"teams"`
	}
	if err := t.graphql(ctx, stateQuery, map[string]any{"team": t.team, "number": number}, &data); err != nil {
		return "", err
	}
	if len(data.Teams.Nodes) == 0 || !strings.EqualFold(data.Teams.Nodes[0].Key, t.team) || data.Issues == nil {
		return "", fmt.Errorf("this key can't see a Linear team with the key %s. Give it access to the team in Linear, or paste another key", t.team)
	}
	if len(data.Issues.Nodes) == 0 || data.Issues.Nodes[0].Trashed {
		return "", route.ErrRefMissing
	}
	is := data.Issues.Nodes[0]
	if is.Identifier != ref {
		return "", fmt.Errorf("Linear answered with something Mergepace can't read. Try again later.")
	}
	switch is.State.Type {
	case "completed":
		return route.RefClosed, nil
	case "canceled", "duplicate":
		return route.RefCanceled, nil
	}
	return route.RefOpen, nil
}

// teamsQuery reads the teams the key can see, and the one with a key among
// them, which the list may be too long to hold.
const teamsQuery = `query($team: String!, $first: Int!) {
  place: teams(first: 1, filter: {key: {eq: $team}}) { nodes { key name } }
  teams(first: $first) { nodes { key name } }
}`

type teamNodes struct {
	Nodes []struct {
		Key  string `json:"key"`
		Name string `json:"name"`
	} `json:"nodes"`
}

// teams are the teams the key can see, by their key.
func (t *Tracker) teams(ctx context.Context) ([]taskhelp.Place, error) {
	_, all, err := t.readTeams(ctx)
	return all, err
}

func (t *Tracker) readTeams(ctx context.Context) (set *taskhelp.Place, all []taskhelp.Place, err error) {
	var data struct {
		Place teamNodes `json:"place"`
		Teams teamNodes `json:"teams"`
	}
	if err := t.graphql(ctx, teamsQuery, map[string]any{"team": t.team, "first": sources.MaxPlaces}, &data); err != nil {
		return nil, nil, err
	}
	for _, n := range data.Teams.Nodes {
		if teamRe.MatchString(n.Key) {
			all = append(all, taskhelp.Place{Key: n.Key, Name: n.Name})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Key < all[j].Key })
	if p := data.Place.Nodes; len(p) > 0 && strings.EqualFold(p[0].Key, t.team) {
		set = &taskhelp.Place{Key: t.team, Name: p[0].Name}
	}
	return set, all, nil
}

// Place is the team's name, or which teams the key can see when not this one:
// Linear lists no issues for a team the key can't see, and no error.
func (t *Tracker) Place(ctx context.Context) (string, error) {
	set, all, err := t.readTeams(ctx)
	if err != nil {
		return "", err
	}
	if set == nil {
		return "", fmt.Errorf("this key can't see a Linear team with the key %s. %s Give the key access to %s in Linear, or choose another team.", t.team, taskhelp.CanSee("team", all), t.team)
	}
	return set.String(), nil
}

const moveMutation = `mutation($id: String!, $state: String!) {
  issueUpdate(id: $id, input: {stateId: $state}) { success }
}`

// Done moves the issue ref names to the team's first "completed" state (the
// one that comes first in the team's workflow). A ref it doesn't own, one of
// another team than the one set, or an issue that is already completed or
// canceled, is left alone: the key may reach more than the team it was given
// for.
func (t *Tracker) Done(ctx context.Context, repo, ref string) error {
	team, ok := splitRef(ref)
	if !ok || team != t.team {
		return nil
	}
	var data struct {
		Issue *struct {
			ID    string `json:"id"`
			State struct {
				Type string `json:"type"`
			} `json:"state"`
			Team struct {
				Key    string `json:"key"`
				States struct {
					Nodes []struct {
						ID       string  `json:"id"`
						Type     string  `json:"type"`
						Position float64 `json:"position"`
					} `json:"nodes"`
				} `json:"states"`
			} `json:"team"`
		} `json:"issue"`
	}
	if err := t.graphql(ctx, lookupQuery, map[string]any{"id": ref}, &data); err != nil {
		return err
	}
	is := data.Issue
	if is == nil || is.ID == "" || !strings.EqualFold(is.Team.Key, t.team) {
		return nil
	}
	if is.State.Type == "completed" || is.State.Type == "canceled" {
		return nil
	}
	var done []struct {
		id  string
		pos float64
	}
	for _, s := range is.Team.States.Nodes {
		if s.Type == "completed" && s.ID != "" {
			done = append(done, struct {
				id  string
				pos float64
			}{s.ID, s.Position})
		}
	}
	if len(done) == 0 {
		return fmt.Errorf("team %s has no \"completed\" state in Linear, so Mergepace can't finish %s: add one under the team's workflow settings", t.team, ref)
	}
	sort.SliceStable(done, func(i, j int) bool { return done[i].pos < done[j].pos })
	var res struct {
		IssueUpdate struct {
			Success bool `json:"success"`
		} `json:"issueUpdate"`
	}
	if err := t.graphql(ctx, moveMutation, map[string]any{"id": is.ID, "state": done[0].id}, &res); err != nil {
		return err
	}
	if !res.IssueUpdate.Success {
		return fmt.Errorf("Linear didn't move %s to done. Check that the API key has the Write permission, then try again.", ref)
	}
	return nil
}
