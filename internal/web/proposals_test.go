package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/proposals"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// proposalsMem keeps proposals in memory as the database does
// (proposals.Store): the same change skipped within SkipFor or already new
// is refused.
type proposalsMem struct {
	mu   sync.Mutex
	next int64
	rows []store.Proposal
}

func (m *proposalsMem) SaveProposal(_ context.Context, p store.Proposal, opts store.ProposalSave, now time.Time) (store.Proposal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, r := range m.rows {
		if r.Repo != p.Repo || r.Key != p.Key {
			continue
		}
		if r.State == store.ProposalNew && opts.ReplaceNew && r.AgreedAt.IsZero() {
			m.rows = slices.Delete(m.rows, i, i+1)
			return m.save(p, now), nil
		}
		if r.State == store.ProposalNew {
			return store.Proposal{}, store.ErrProposalExists
		}
		if r.State == store.ProposalSkipped && now.Sub(r.DecidedAt) < opts.SkipFor {
			return store.Proposal{}, store.ErrProposalSkipped
		}
	}
	return m.save(p, now), nil
}

// save keeps p as a new row (m.mu held).
func (m *proposalsMem) save(p store.Proposal, now time.Time) store.Proposal {
	m.next++
	p.ID, p.State, p.Created = m.next, store.ProposalNew, now
	m.rows = append(m.rows, p)
	return p
}

func (m *proposalsMem) NewProposals(_ context.Context, repo string, limit int) ([]store.Proposal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.Proposal
	for _, r := range m.rows {
		if r.Repo == repo && r.State == store.ProposalNew && len(out) < limit {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *proposalsMem) DecideProposal(_ context.Context, repo string, id int64, state, by string, _ bool, now time.Time) (store.Proposal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, r := range m.rows {
		if r.Repo == repo && r.ID == id {
			if r.State != store.ProposalNew {
				return store.Proposal{}, store.ErrProposalDecided
			}
			switch state {
			case store.ProposalAgreed:
				if r.Kind != "split" || !r.AgreedAt.IsZero() {
					return store.Proposal{}, store.ErrProposalDecided
				}
				m.rows[i].AgreedAt = now
				return m.rows[i], nil
			case store.ProposalDropped:
				m.rows = slices.Delete(m.rows, i, i+1)
				return r, nil
			}
			m.rows[i].State, m.rows[i].DecidedBy, m.rows[i].DecidedAt = state, by, now
			return m.rows[i], nil
		}
	}
	return store.Proposal{}, store.ErrProposalNotFound
}

func (m *proposalsMem) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.rows)
}

// proposalsApp is startInfoApp with proposals kept in memory and these
// starts in acme/app: an improver start (s-00000000f1) octo took with
// start_info, one nobody took (f2), and one that ended (f3).
func proposalsApp(t *testing.T) (string, *Server, *proposalsMem) {
	t.Helper()
	site, app, db, _ := startInfoApp(t)
	addTakenFreeEndedStarts(db, launcher.RoleImprover, "improver", "s-00000000f1", "s-00000000f2", "s-00000000f3")
	mem := &proposalsMem{}
	app.Proposals = &proposals.Keeper{Store: mem}
	return site.URL, app, mem
}

// startKeyFor is a start key of role for start id in acme/app, made by
// octo.
func startKeyFor(t *testing.T, app *Server, role, id string) string {
	t.Helper()
	now := time.Now()
	_, wc, err := app.Tokens.MakeWorker([]string{"acme/app"}, role, "octo", 1, now)
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(wc, now)
	tok, sc, err := app.Tokens.MakeStart(wc, "acme/app", id, now)
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(sc, now)
	return tok
}

// sendJSON sends body to url with key (none when "") and returns the
// status and the answer.
func sendJSON(t *testing.T, method, url, key, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

const issueProposal = `{"title":"Split the web tests","why":"20 of 22 failed jobs were web tests.","change":{"kind":"issue","issue_title":"Split web tests","issue_body":"Run them in more parts."}}`

// #3408: an improver's start key sends a proposal through the API and
// through /mcp; a builder's or reviewer's start key, an access key from the
// Agents tab or no key is refused with a reason that says who can, and
// keeps nothing. Any key for the repository lists the new proposals.
func TestProposeWithKeys(t *testing.T) {
	t.Parallel()
	site, app, mem := proposalsApp(t)
	improver := startKeyFor(t, app, agenttoken.RoleImprover, "s-00000000f1")
	builder := startKeyFor(t, app, agenttoken.RoleBuilder, "s-00000000b1")
	reviewer := startKeyFor(t, app, agenttoken.RoleReviewer, "s-00000000a1")
	access, kc, err := app.Tokens.Make("acme/app", "octo", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(kc, time.Now())
	addr := site + "/api/v1/repos/acme/app/proposals"

	for name, c := range map[string]struct {
		key  string
		code int
		want string
	}{
		"builder start key":  {builder, http.StatusForbidden, "This is a builder's start key. Only an improver run"},
		"reviewer start key": {reviewer, http.StatusForbidden, "This is a reviewer's start key. Only an improver run"},
		"access key":         {access, http.StatusForbidden, "isn't an improver or planner run's start key. Only an improver run"},
		"no key":             {"", http.StatusUnauthorized, ""},
	} {
		code, out := sendJSON(t, http.MethodPost, addr, c.key, issueProposal)
		if code != c.code || !strings.Contains(asString(out["error"]), c.want) {
			t.Errorf("%s: %d %v, want %d %q", name, code, out, c.code, c.want)
		}
	}
	for name, c := range map[string]struct{ key, want string }{
		"builder start key": {builder, "This is a builder's start key. Only an improver run"},
		"access key":        {access, "Only an improver run Mergepace started sends proposals"},
	} {
		if _, isErr, text := keyTool(t, site, c.key, "propose_change", map[string]any{"title": "t", "change": map[string]any{"kind": "issue", "issue_title": "x"}}); !isErr || !strings.Contains(text, c.want) {
			t.Errorf("%s on /mcp: %v %s, want %q", name, isErr, text, c.want)
		}
	}
	if n := mem.count(); n != 0 {
		t.Fatalf("refused proposals kept %d rows", n)
	}

	// The improver's start key: the API, then /mcp.
	code, out := sendJSON(t, http.MethodPost, addr, improver, issueProposal)
	if code != http.StatusCreated || out["status"] != "proposed" || out["note"] != msgProposalNote {
		t.Fatalf("improver start key: %d %v", code, out)
	}
	// Another start's ID with this key is refused.
	if code, out := sendJSON(t, http.MethodPost, addr, improver, `{"start_id":"s-00000000f2","title":"t","change":{"kind":"issue","issue_title":"y"}}`); code != http.StatusForbidden {
		t.Errorf("another start's ID: %d %v", code, out)
	}
	sc, isErr, text := keyTool(t, site, improver, "propose_change", map[string]any{"title": "Shorter claims", "why": "Claims sat idle.",
		"change": map[string]any{"kind": "setting", "setting": "claim_minutes", "value": 60}})
	if isErr || sc["status"] != "proposed" {
		t.Fatalf("improver start key on /mcp: %v %s", sc, text)
	}

	// The list, for any key for the repository; an access key reads it.
	code, out = sendJSON(t, http.MethodGet, addr, access, "")
	list, _ := out["proposals"].([]any)
	if code != http.StatusOK || len(list) != 2 {
		t.Fatalf("list: %d %v", code, out)
	}
	first := list[0].(map[string]any)
	if first["title"] != "Split the web tests" || first["state"] != "new" || first["change"].(map[string]any)["kind"] != "issue" {
		t.Errorf("first proposal: %v", first)
	}
	if code, _ := sendJSON(t, http.MethodGet, site+"/api/v1/repos/other/secret/proposals", access, ""); code != http.StatusForbidden {
		t.Errorf("another repository's list: %d, want 403", code)
	}
}

// #3408: a number setting sent as JSON is read into the setting's own
// type: accepted when valid, refused when out of range or not a whole
// number. A skipped change sent again within 30 days is refused in plain
// words.
func TestProposeSettingValueAndSkip(t *testing.T) {
	t.Parallel()
	site, app, mem := proposalsApp(t)
	improver := startKeyFor(t, app, agenttoken.RoleImprover, "s-00000000f1")
	addr := site + "/api/v1/repos/acme/app/proposals"
	setting := func(v string) string {
		return `{"title":"Claims","why":"w","change":{"kind":"setting","setting":"claim_minutes","value":` + v + `}}`
	}
	for _, v := range []string{"1", "100000", "60.5", `"60"`} {
		if code, out := sendJSON(t, http.MethodPost, addr, improver, setting(v)); code != http.StatusUnprocessableEntity {
			t.Errorf("claim_minutes %s: %d %v, want 422", v, code, out)
		}
	}
	if code, out := sendJSON(t, http.MethodPost, addr, improver, `{"title":"x","change":{"kind":"setting","setting":"no_such","value":1}}`); code != http.StatusUnprocessableEntity ||
		!strings.Contains(asString(out["error"]), `There's no setting "no_such"`) {
		t.Errorf("unknown setting: %d %v", code, out)
	}
	if n := mem.count(); n != 0 {
		t.Fatalf("refused values kept %d rows", n)
	}
	code, out := sendJSON(t, http.MethodPost, addr, improver, setting("60"))
	if code != http.StatusCreated {
		t.Fatalf("claim_minutes 60: %d %v", code, out)
	}
	list, err := app.Proposals.New(context.Background(), "acme/app")
	if err != nil || len(list) != 1 {
		t.Fatalf("new: %v %v", list, err)
	}
	if v, ok := list[0].Change.Value.(int); !ok || v != 60 {
		t.Fatalf("value kept as %T %v, want int 60", list[0].Change.Value, list[0].Change.Value)
	}
	if code, out := sendJSON(t, http.MethodPost, addr, improver, setting("60")); code != http.StatusConflict || out["error"] != proposals.ErrExists.Error() {
		t.Errorf("the same change again: %d %v", code, out)
	}
	if _, err := app.Proposals.Skip(context.Background(), "acme/app", list[0].ID, "octo"); err != nil {
		t.Fatal(err)
	}
	if code, out := sendJSON(t, http.MethodPost, addr, improver, setting("60")); code != http.StatusConflict || out["error"] != proposals.ErrSkipped.Error() {
		t.Errorf("a skipped change again: %d %v, want 409 %q", code, out, proposals.ErrSkipped)
	}
}

// #3408: through the connector, only the improver run that took its start
// with start_info proposes, while the start is open; a builder's start, a
// start nobody took, one that ended or no start ID is refused with who
// can, and keeps nothing. Without a database, nothing is kept.
func TestProposeThroughTheConnector(t *testing.T) {
	t.Parallel()
	_, app, mem := proposalsApp(t)
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	propose := mcpTool(t, app, "propose_change")
	args := func(start string) string {
		return `{"start_id":"` + start + `","title":"t","change":{"kind":"instructions","role":"builder","text":"Run the web tests in parts."}}`
	}
	for name, c := range map[string]struct{ args, want string }{
		"no start ID":        {`{"title":"t","change":{"kind":"issue","issue_title":"x"}}`, "Only an improver run Mergepace started sends proposals"},
		"a builder start":    {args("s-00000000b1"), "This run was started as a builder (start s-00000000b1). Only an improver run"},
		"a start not taken":  {args("s-00000000f2"), "Only the run that took this start"},
		"a start that ended": {args("s-00000000f3"), "This start has ended"},
		"an unknown start":   {args("s-00000000ff"), "No start with that ID"},
	} {
		if _, err := propose(octo, c.args); !strings.Contains(userErr(err), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	if n := mem.count(); n != 0 {
		t.Fatalf("refused proposals kept %d rows", n)
	}
	out, err := propose(octo, args("s-00000000f1"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	if !strings.Contains(string(b), `"status":"proposed"`) || !strings.Contains(string(b), `"role":"builder"`) {
		t.Fatalf("answer: %s", b)
	}
	if _, err := propose(octo, `{"start_id":"s-00000000f1","title":"t","change":{"kind":"setting","setting":"claim_minutes","value":5000000}}`); !strings.Contains(userErr(err), "A claim lasts 10 to 1440 minutes.") {
		t.Errorf("out of range through the connector: %v", err)
	}
	app.Proposals = nil
	if _, err := propose(octo, args("s-00000000f1")); userErr(err) != msgProposalsOff {
		t.Errorf("without a database: %v", err)
	}
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

// asideBook is a roundBook whose set-aside tasks name their pull request
// and reviews, as the database does (#4972).
type asideBook struct{ *roundBook }

func (b asideBook) TasksSetAside(ctx context.Context, repo string, most, limit int) ([]store.TaskRoundState, error) {
	got, err := b.roundBook.TasksSetAside(ctx, repo, most, limit)
	for i := range got {
		got[i].PR, got[i].ReviewIDs = 40, []string{"rev@2026-11-25T09:00:00Z", "rev@2026-11-24T09:00:00Z"}
	}
	return got, err
}

const splitProposal = `{"title":"Split #5","why":"3 rounds on one file","change":{"kind":"split","task":"#5","close_pr":40,"new_tasks":[` +
	`{"title":"Part one","body":"Paths: a.go\n\n## Done when\n- a"},{"title":"Part two","body":"Paths: b.go\n\n## Done when\n- b"}]}}`

// #4972: a planner start sends a split for a set-aside task, through the
// API and the connector; other roles and tasks that aren't set aside are
// refused in words that say what to do; a second split replaces the first.
func TestProposeSplit(t *testing.T) {
	t.Parallel()
	site, app, mem := proposalsApp(t)
	book := newRoundBook()
	book.set("#5", 3) // set aside, and a ready task
	book.set("#6", 1) // under the limit
	app.TaskRounds = asideBook{book}
	now := time.Now()
	db := app.Launch.Store.(*startsDB)
	db.starts = append(db.starts, launcher.Start{ID: "s-00000000e1", Repo: "acme/app", Role: launcher.RolePlanner, Rule: "planner", At: now.Add(-time.Minute), Result: launcher.ResultPending, BoundTo: lease.AccountHolder(1)})
	planner := startKeyFor(t, app, agenttoken.RolePlanner, "s-00000000e1")
	improver := startKeyFor(t, app, agenttoken.RoleImprover, "s-00000000f1")
	addr := site + "/api/v1/repos/acme/app/proposals"
	change := func(task string, pr int) string {
		return strings.NewReplacer(`"task":"#5"`, `"task":"`+task+`"`, `"close_pr":40`, `"close_pr":`+strconv.Itoa(pr)).Replace(splitProposal)
	}

	sendRefusals(t, addr, map[string]refusal{
		"an improver":       {improver, splitProposal, http.StatusForbidden, msgSplitWho},
		"not set aside":     {planner, change("#6", 40), http.StatusUnprocessableEntity, "#6 isn't set aside, so there's nothing to split. Send a split only for a task in start_info's set_aside list."},
		"not a ready task":  {planner, change("#99", 40), http.StatusUnprocessableEntity, "#99 isn't set aside"},
		"another pull":      {planner, change("#5", 41), http.StatusUnprocessableEntity, "The pull request of #5 is #40, not #41. Send close_pr #40"},
		"one new task":      {planner, `{"title":"t","change":{"kind":"split","task":"#5","close_pr":40,"new_tasks":[{"title":"a","body":"b"}]}}`, http.StatusUnprocessableEntity, "2 to 5 new tasks"},
		"a planner's issue": {planner, issueProposal, http.StatusForbidden, msgPlannerSplitOnly},
	})
	if n := mem.count(); n != 0 {
		t.Fatalf("refused splits kept %d rows", n)
	}

	code, out := sendJSON(t, http.MethodPost, addr, planner, splitProposal)
	if code != http.StatusCreated || out["status"] != "proposed" {
		t.Fatalf("planner's split: %d %v", code, out)
	}
	// A second split of the same task replaces the first.
	again := strings.Replace(splitProposal, "Part one", "Part uno", 1)
	if code, out := sendJSON(t, http.MethodPost, addr, planner, again); code != http.StatusCreated {
		t.Fatalf("second split: %d %v", code, out)
	}
	list, _ := app.Proposals.New(context.Background(), "acme/app")
	if len(list) != 1 || list[0].Change.Kind != proposals.KindSplit || list[0].Change.NewTasks[0].Title != "Part uno" || list[0].Change.ClosePR != 40 {
		t.Fatalf("kept: %+v", list)
	}

	// The connector: the planner start octo took.
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	propose := mcpTool(t, app, "propose_change")
	args := `{"start_id":"s-00000000e1","title":"t","change":{"kind":"split","task":"#5","close_pr":40,"new_tasks":[{"title":"x","body":"y"},{"title":"z","body":"w"}]}}`
	if out, err := propose(octo, args); err != nil || !strings.Contains(fmt.Sprint(out), "proposed") {
		t.Fatalf("connector split: %v %v", out, err)
	}
	if _, err := propose(octo, strings.Replace(args, `"#5"`, `"#6"`, 1)); !strings.Contains(userErr(err), "#6 isn't set aside") {
		t.Errorf("connector, not set aside: %v", err)
	}
	if _, err := propose(octo, strings.Replace(args, "s-00000000e1", "s-00000000f1", 1)); !strings.Contains(userErr(err), msgSplitWho) {
		t.Errorf("connector, improver start: %v", err)
	}
	// Rounds that can't be read keep nothing (fail closed).
	book.mu.Lock()
	book.err = errors.New("database down")
	book.mu.Unlock()
	if code, out := sendJSON(t, http.MethodPost, addr, planner, splitProposal); code != http.StatusServiceUnavailable || asString(out["error"]) != msgSplitReadFail {
		t.Errorf("rounds unread: %d %v", code, out)
	}
}

// A planner's set_aside lists the task builders gave back and leaves out the
// one whose runs stopped: no builder gave that one back (#1664).
func TestGivenBackPlannerRowsLeaveOutStoppedTasks(t *testing.T) {
	t.Parallel()
	_, app, _ := stoppedSite(t)
	at := app.Now().Add(-time.Hour)
	app.Router.GiveBacks = &giveBackBook{saved: map[string][]route.GiveBack{"#56": {{At: at.Add(20 * time.Minute)}, {At: at}}}}
	if w := waitsFor(t, app, "#55"); w != route.GivenBackWaits {
		t.Fatalf("#55: waits for %q, want set aside", w)
	}
	got := app.givenBackRows(context.Background(), "acme/app", nil)
	if len(got) != 1 || got[0].Task != "#56" || !got[0].GivenBack {
		t.Fatalf("set_aside rows: %+v, want only #56 (#55's runs stopped)", got)
	}
}
