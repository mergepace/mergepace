package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/learn/runner"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/proposals"
	"github.com/mergepace/mergepace/internal/store"
)

// textLevels is historyLevels that keeps trials and the starts' sides, as
// the database does: one open trial per repository, the first side kept.
type textLevels struct {
	*historyLevels
	mu     sync.Mutex
	trials []store.TrialResult
	starts map[string]store.TrialStart // by start ID; ID "" side "" until saved
	ids    map[string]int64
}

func (l *textLevels) OpenTrial(_ context.Context, repo string) (store.TrialResult, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, t := range l.trials {
		if t.Repo == repo && (t.State == "trying" || t.State == "watching") {
			return t, true, nil
		}
	}
	return store.TrialResult{}, false, nil
}

func (l *textLevels) TriedSince(context.Context, string, string, time.Time) (bool, error) {
	return false, nil
}

func (l *textLevels) StartTrial(ctx context.Context, t learn.Trial) (store.TrialResult, error) {
	if _, open, _ := l.OpenTrial(ctx, t.Repo); open {
		return store.TrialResult{}, errors.New("one is open")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	t.ID, t.State = int64(len(l.trials)+1), "trying"
	r := store.TrialResult{Trial: t}
	l.trials = append(l.trials, r)
	return r, nil
}

func (l *textLevels) TrialStarts(_ context.Context, _ string, id int64) ([]store.TrialStart, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []store.TrialStart
	for sid, st := range l.starts {
		if l.ids[sid] == id && st.Side != "" {
			out = append(out, st)
		}
	}
	return out, nil
}

func (l *textLevels) SaveStartTrial(_ context.Context, _, startID string, id int64, side learn.Side) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	st, ok := l.starts[startID]
	if !ok || l.ids[startID] != 0 {
		return nil
	}
	st.ID, st.Side = startID, side
	l.starts[startID], l.ids[startID] = st, id
	return nil
}

func (l *textLevels) StartTrialSide(_ context.Context, _, startID string) (int64, learn.Side, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	st, ok := l.starts[startID]
	return l.ids[startID], st.Side, ok, nil
}

// addStart makes start IDs known, as launcher_starts rows.
func (l *textLevels) addStart(at time.Time, ids ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, id := range ids {
		l.starts[id] = store.TrialStart{At: at}
	}
}

func (l *textLevels) only(t *testing.T) store.TrialResult {
	t.Helper()
	if n := l.count(); n != 1 {
		t.Fatalf("%d trials, want 1", n)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.trials[0]
}

func (l *textLevels) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.trials)
}

// textSite is an apply site offered try in organization acme and set to
// it (instruction trials need no range), with trials kept, the builders
// told "Run the tests.", and proposals and helper suggestions kept in
// memory. Its pages read the fake code host as every Rules page does.
func textSite(t *testing.T) (*applySite, *textLevels) {
	t.Helper()
	x := newApplySite(t)
	x.app.Config.Suggestions.Apply = config.SuggestionsTry
	x.app.Config.Suggestions.TryOrgs = []string{"Acme"}
	x.app.Settings.Base = x.app.Config
	tl := &textLevels{historyLevels: x.hl, starts: map[string]store.TrialStart{}, ids: map[string]int64{}}
	x.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return tl })
	x.app.Proposals = &proposals.Keeper{Store: &proposalsMem{}, Now: func() time.Time { return x.now }}
	x.app.HelperUses = helperuse.Keeper{Store: &memHelperStore{}}
	setOwnRules(t, x.app, agentrules.Block{Title: instructionsTitle("builder"), Text: "Run the tests.", Roles: []string{"builder"}})
	return x, tl
}

// proposeText keeps an agent's proposal of role's new text.
// notTry locks "Apply suggestions" to auto at the organization.
func notTry(x *applySite) {
	x.fl.set(&x.fl.org, levelsOrg, levels.SuggestionsApply, levels.Entry{Value: config.SuggestionsAuto, Lock: levels.Locked})
}

func proposeText(t *testing.T, app *Server, role, text string) proposals.Proposal {
	t.Helper()
	return propose(t, app, "Vet first", proposals.Change{Kind: proposals.KindInstructions, Role: role, Text: text})
}

func pressTry(t *testing.T, x *applySite, id int64) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, x.site.URL+"/r/acme/app/proposals/"+strconv.FormatInt(id, 10)+"/try", strings.NewReader(url.Values{}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", x.site.URL)
	resp, err := x.site.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b strings.Builder
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return resp.StatusCode, html.UnescapeString(b.String())
}

// An agent's proposal that only adds text for builders shows Try it on
// Rules › Rules for agents, and only that press starts its trial: showing
// the page and the helper's weekly run start nothing (#557).
func TestProposalTriedOnlyOnPress(t *testing.T) {
	t.Parallel()
	x, tl := textSite(t)
	p := proposeText(t, x.app, "builder", "Run the tests.\n\nRun go vet before you push.")
	code, body := get(t, x.site.Client(), x.site.URL+"/r/acme/app/knowledge?open=z_suggested")
	body = html.UnescapeString(body)
	if code != http.StatusOK || !strings.Contains(body, "Try it") || !strings.Contains(body, "Run go vet before you push.") {
		t.Fatalf("Rules answered %d without Try it", code)
	}
	learnSource{x.app}.tryPromptSuggestions(context.Background(), "acme/app", x.now)
	if n := tl.count(); n != 0 {
		t.Fatalf("%d trials started without a press", n)
	}
	code, body = pressTry(t, x, p.ID)
	if code != http.StatusOK || !strings.Contains(body, proposalTrying) {
		t.Fatalf("Try it answered %d:\n%s", code, body)
	}
	tr := tl.only(t)
	if tr.Role != "builder" || tr.Source != runner.SourceProposal+":"+strconv.FormatInt(p.ID, 10) || string(tr.New) != `"Run go vet before you push."` {
		t.Fatalf("trial %+v", tr.Trial)
	}
	if left, _ := x.app.Proposals.New(context.Background(), "acme/app"); len(left) != 0 {
		t.Fatalf("the proposal still waits: %+v", left)
	}
	// The builders' own text is left as it was: a trial lays its block
	// over it, never into it.
	if st, _ := x.app.Settings.Get("acme/app"); st.AgentRules[0].Text != "Run the tests." {
		t.Fatalf("the saved text changed: %q", st.AgentRules[0].Text)
	}
}

// A proposal that changes the admins' text, or is for another role, has
// no Try it, and a press anyway starts nothing; nor does one while try
// isn't picked.
func TestProposalTryRefusals(t *testing.T) {
	t.Parallel()
	x, tl := textSite(t)
	edit := proposeText(t, x.app, "builder", "Run only the tests you touched.")
	review := proposeText(t, x.app, "reviewer", "Approve small changes.")
	_, body := get(t, x.site.Client(), x.site.URL+"/r/acme/app/knowledge?open=z_suggested")
	if strings.Contains(body, "/proposals/"+strconv.FormatInt(edit.ID, 10)+"/try") || strings.Contains(body, "/proposals/"+strconv.FormatInt(review.ID, 10)+"/try") {
		t.Fatal("Try it offered for a change that doesn't only add text for builders")
	}
	for _, p := range []proposals.Proposal{edit, review} {
		if code, body := pressTry(t, x, p.ID); code != http.StatusConflict || !strings.Contains(body, proposalTryNot) {
			t.Fatalf("press on %q answered %d:\n%s", p.Change.Text, code, body)
		}
	}
	add := proposeText(t, x.app, "builder", "Run the tests.\n\nRun go vet.")
	notTry(x)
	if code, body := pressTry(t, x, add.ID); code != http.StatusConflict || !strings.Contains(body, proposalTryOff) {
		t.Fatalf("press under auto answered %d:\n%s", code, body)
	}
	if n := tl.count(); n != 0 {
		t.Fatalf("%d trials started", n)
	}
}

// The helper's suggestion that only adds text for builders is tried by
// itself under try and marked applied; one that changes the text, and one
// for the reviewer, still wait for Apply.
func TestHelperAddOnlyTriedByItself(t *testing.T) {
	t.Parallel()
	x, tl := textSite(t)
	ctx := context.Background()
	kept, err := x.app.HelperUses.Keep(ctx, "acme/app", helperuse.PromptSuggestions, []helperuse.Change{
		{Kind: helperuse.KindRoleText, Role: "builder", Text: "Run only the tests you touched."},
		{Kind: helperuse.KindRoleText, Role: "reviewer", Text: "Approve faster."},
		{Kind: helperuse.KindRoleText, Role: "builder", Text: "Run the tests.\nRun go vet."},
	}, x.now)
	if err != nil {
		t.Fatal(err)
	}
	learnSource{x.app}.tryPromptSuggestions(ctx, "acme/app", x.now)
	tr := tl.only(t)
	if tr.Role != "builder" || string(tr.New) != `"Run go vet."` || !strings.HasPrefix(tr.Source, runner.SourceHelper+":") {
		t.Fatalf("trial %+v", tr.Trial)
	}
	// Only a person decides a suggestion: all three still wait, the tried
	// one marked as being tried on Rules.
	left, err := x.app.HelperUses.Waiting(ctx, "acme/app", helperuse.PromptSuggestions)
	if err != nil || len(left) != 3 {
		t.Fatalf("waiting %+v %v", left, err)
	}
	_, body := get(t, x.site.Client(), x.site.URL+"/r/acme/app/knowledge?open=z_suggested")
	if got := strings.Count(html.UnescapeString(body), promptTried); got != 1 {
		t.Fatalf("%d suggestions marked as being tried, want 1 (#%d)", got, kept[2].ID)
	}
	// Run again, nothing more starts: the one trial is open.
	learnSource{x.app}.tryPromptSuggestions(ctx, "acme/app", x.now.Add(7*24*time.Hour))
	tl.only(t)
}

// Under auto, nothing is tried by itself.
func TestHelperNotTriedUnlessTry(t *testing.T) {
	t.Parallel()
	x, tl := textSite(t)
	notTry(x)
	ctx := context.Background()
	if _, err := x.app.HelperUses.Keep(ctx, "acme/app", helperuse.PromptSuggestions, []helperuse.Change{
		{Kind: helperuse.KindRoleText, Role: "builder", Text: "Run the tests.\nRun go vet."}}, x.now); err != nil {
		t.Fatal(err)
	}
	learnSource{x.app}.tryPromptSuggestions(ctx, "acme/app", x.now)
	if n := tl.count(); n != 0 {
		t.Fatalf("%d trials under auto", n)
	}
}
