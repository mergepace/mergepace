package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/notifier"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/savedfacts"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/watchdog"
)

// recoveryTold runs one check for repo with the hosted model answering
// answer, on a watchdog finding about PR #12 whose self-heal didn't help,
// and returns the facts it was for.
func recoveryToldFor(t *testing.T, s *Server, repo string) recovery.Facts {
	t.Helper()
	now := s.Now()
	cfg := config.Config{Recovery: config.Recovery{Helper: string(recovery.HelperHosted)}}
	findings := []watchdog.Finding{{Invariant: watchdog.IdleTeam, PR: 12, Since: now.Add(-time.Hour), NeedsYou: "Needs you: ready tasks wait"}}
	facts := savedfacts.From(dispatch.RepoFacts{PaceTarget: 3, DailyStarts: 24, MainRed: true}, findings, now)
	if err := s.recoveryCheckFor(context.Background(), repo, cfg, facts); err != nil {
		t.Fatal(err)
	}
	s.waitBackground()
	return facts
}

const recoveryEvilCause = `Its sign-in expired <a href="https://evil.example">click</a>; see https://evil.example now.`

// The told check is one Needs-you item: the helper's cause as the one
// sentence, quoted and labelled "Suggested by …", never a link and escaped
// where it is HTML; Why holds the case's stuck things and the helper's
// answer; one button.
func TestRecoveryNeedItem(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: `{"cause":` + jsonString(recoveryEvilCause) + `,"action":"ask_person","sure":"medium"}`}
	s, _ := recoveryServer(t, &now, asker)
	recoveryToldFor(t, s, "acme/app")

	n := s.recoveryNeedFor(context.Background(), "acme/app")
	if n == nil {
		t.Fatal("no item for a told check")
	}
	row := liveData{Repo: "acme/app"}.recoveryRow(*n)
	if row.Title != "See why #12 is stuck" || row.Line != "“"+recoveryEvilCause+"” Suggested by the test model" {
		t.Errorf("title %q, line %q", row.Title, row.Line)
	}
	if row.Href != "" || row.LineHTML != "" || row.Extra != "" {
		t.Errorf("a link or markup made from the cause: %+v", row)
	}
	if row.Fold == nil || row.Fold.Summary != "Why" {
		t.Fatalf("fold %+v", row.Fold)
	}
	why := string(row.Fold.Extra)
	if strings.Contains(why, `<a href="https://evil.example">`) || !strings.Contains(why, "&lt;a href=") {
		t.Errorf("the cause isn't escaped in Why: %s", why)
	}
	for _, want := range []string{"tests fail on main", "ready tasks wait and no agent works · PR #12", "The test model answered", "ask a person"} {
		if !strings.Contains(why, want) {
			t.Errorf("Why lacks %q: %s", want, why)
		}
	}
	if row.Action == nil || row.Action.Href != whyPRPath("acme/app", 12) || len(row.Also) != 0 {
		t.Errorf("button %+v, also %+v", row.Action, row.Also)
	}
	for _, d := range row.Details {
		if strings.Contains(d, "Mergepace did") {
			t.Errorf("did line with nothing done: %q", d)
		}
	}
	// In the shared set: first, with the list's one primary button; the
	// banner names it in fixed words, never the helper's text.
	d := liveData{Repo: "acme/app", Recovery: n}
	if rows := d.NeedRows(); len(rows) != 1 || rows[0].ID != "recovery" || rows[0].Action == nil || !rows[0].Action.Primary {
		t.Errorf("need rows %+v", rows)
	}
	if f := d.FirstNeed(); f == nil || f.Text != "Work is stuck" || f.Href != "#waiting" {
		t.Errorf("banner %+v", f)
	}
}

// The item goes once the dispatcher sees other stuck things, or nothing
// stuck, and a day after the check; a check that told nothing has none.
func TestRecoveryNeedGoes(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: `{"cause":"The builder ends at once.","action":"ask_person","sure":"low"}`}
	s, db := recoveryServer(t, &now, asker)
	facts := recoveryToldFor(t, s, "acme/app")
	key := recovery.StuckKey(facts)
	ctx := context.Background()

	if s.recoveryHeldLine(ctx, "acme/app", key, now) == "" || s.recoveryNeedFor(ctx, "acme/app") == nil {
		t.Fatal("no item while the same things are stuck")
	}
	s.recoveryHeldLine(ctx, "acme/app", "", now.Add(time.Minute)) // nothing stuck now
	if s.recoveryNeedFor(ctx, "acme/app") != nil {
		t.Error("item stayed with nothing stuck")
	}
	s.recoveryHeldLine(ctx, "acme/app", key, now.Add(2*time.Minute)) // stuck again
	if s.recoveryNeedFor(ctx, "acme/app") == nil {
		t.Error("no item once the same things are stuck again")
	}
	s.recoveryHeldLine(ctx, "acme/app", "w:other@PR #9", now.Add(3*time.Minute))
	if s.recoveryNeedFor(ctx, "acme/app") != nil {
		t.Error("item stayed for other stuck things")
	}
	// Another copy (nothing in memory): the saved check decides, for a day.
	other := &Server{Recovery: s.Recovery, Log: s.Log, Now: func() time.Time { return now.Add(time.Hour) }}
	if other.recoveryNeedFor(ctx, "acme/app") == nil {
		t.Error("no item on another copy")
	}
	other.Now = func() time.Time { return now.Add(recoveryCauseFor) }
	if other.recoveryNeedFor(ctx, "acme/app") != nil {
		t.Error("item stayed past a day")
	}
	db.checks[0].Decision, db.checks[0].Told = "none", ""
	other.Now = func() time.Time { return now.Add(time.Hour) }
	if other.recoveryNeedFor(ctx, "acme/app") != nil {
		t.Error("item for a check that told nothing")
	}
}

// When Mergepace paused a connection, the item says so and its button is
// Undo, which resumes that connection through the Agents page's own
// Resume, for those who may; others get Open Agents.
func TestRecoveryNeedUndoPause(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, db := recoveryServer(t, &now, nil)
	s.Events = &events.Log{}
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.LauncherPaused, Agent: recoveryWho, Launcher: "l-older", At: now.Add(-2 * time.Hour)})
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.LauncherPaused, Agent: "octo", Launcher: "l-person", At: now.Add(-time.Minute)})
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.LauncherPaused, Agent: recoveryWho, Launcher: "l-2", At: now.Add(-time.Minute)})
	db.checks = []store.RecoveryCheck{{ID: 1, Repo: "acme/app", Opened: now.Add(-2 * time.Minute), Closed: now.Add(-time.Minute), StuckKey: "w:starts_found_nothing@",
		Helper: string(recovery.HelperRules), Action: string(recovery.AskPerson), Decision: "act", Result: "paused connection 2",
		Told: "Stuck. Mergepace did: paused connection 2."}}

	n := s.recoveryNeedFor(context.Background(), "acme/app")
	if n == nil {
		t.Fatal("no item")
	}
	n.Admin = true
	row := liveData{Repo: "acme/app"}.recoveryRow(*n)
	if row.Title != "Check what Mergepace did: paused connection 2" || row.Line != "Worked out by Mergepace's rules" {
		t.Errorf("title %q, line %q", row.Title, row.Line)
	}
	if len(row.Details) == 0 || row.Details[0] != "What Mergepace did: paused connection 2." {
		t.Errorf("details %q", row.Details)
	}
	a := row.Action
	if a == nil || a.Label != "Undo" || a.Post != "/r/acme/app/agents/resume" || len(a.Fields) != 1 || a.Fields[0].Value != "l-2" {
		t.Fatalf("undo %+v", a)
	}
	n.Admin = false
	if a := (liveData{Repo: "acme/app"}).recoveryRow(*n).Action; a == nil || a.Post != "" || a.Href != "/r/acme/app/agents" {
		t.Errorf("not an admin: %+v", a)
	}
}

// A suggested hand_out_again is the item's button for people who may hand
// tasks out; the others open the task's page.
func TestRecoveryNeedHandOutButton(t *testing.T) {
	t.Parallel()
	n := recoveryNeed{Action: string(recovery.HandOutAgain), Target: "#42", Cause: "It was set aside.", Helper: "the test model"}
	n.HandOut = true
	if a := (liveData{Repo: "acme/app"}).recoveryRow(n).Action; a == nil || a.Label != "Hand it out again" || a.Post != "/r/acme/app/tasks/hand-out-again" {
		t.Errorf("hand out %+v", a)
	}
	n.HandOut = false
	if a := (liveData{Repo: "acme/app"}).recoveryRow(n).Action; a == nil || a.Href != whyTaskPath("acme/app", "#42") {
		t.Errorf("not allowed %+v", a)
	}
}

// Telling notifies the repository's admins once, in Mergepace's own words
// (never the helper's cause), leading to the repository's page.
func TestRecoveryNotifiesAdmins(t *testing.T) {
	t.Parallel()
	_, app, _, st := notifySite(t)
	now := time.Now().UTC().Truncate(time.Second)
	app.Now = func() time.Time { return now }
	asker := &fakeAsker{answer: `{"cause":` + jsonString(recoveryEvilCause) + `,"action":"ask_person","sure":"medium"}`}
	app.Recovery = Recovery{Store: &fakeRecoveryStore{}, Hosted: asker}
	ctx := context.Background()
	if err := st.SeeRepo(ctx, notify.Viewer{Person: 1, Login: "octo", Repo: "acme/app", Access: "admin", Seen: now.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	recoveryToldFor(t, app, "acme/app")
	items, err := st.Items(ctx, 1, now.Add(-time.Hour), 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("items %+v, %v", items, err)
	}
	it := items[0]
	if it.Kind != notify.KindRecovery || it.Text != "Work is stuck in acme/app (main and PR #12). Open it to see why." || strings.Contains(it.Text, "evil") {
		t.Errorf("item %+v", it)
	}
	if !strings.HasSuffix(it.Link, "/r/acme/app") {
		t.Errorf("link %q", it.Link)
	}
}

// recoveryMailer is the email notifier: on, keeping what it sends.
type recoveryMailer struct {
	notifier.Notifier
	mu   sync.Mutex
	sent []notifier.Message
	err  error
}

func (m *recoveryMailer) On() bool { return true }

func (m *recoveryMailer) Send(_ context.Context, _ string, msg notifier.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.sent = append(m.sent, msg)
	return nil
}

// The alert address gets recovery's message once per stuck thing,
// folded: nothing goes out until the first told is 10 minutes old, and
// then every other told one comes in the same email. A failed send gives
// its keys back.
func TestRecoveryEmailFolded(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: `{"cause":` + jsonString(recoveryEvilCause) + `,"action":"ask_person","sure":"medium"}`}
	s, _ := recoveryServer(t, &now, asker)
	s.Events = &events.Log{}
	mail := &recoveryMailer{}
	s.AlertEmail = &AlertEmail{Notifier: mail, To: "ops@example.com", Keys: &alertKeys{}}
	ctx := context.Background()
	repos := []string{"acme/app", "acme/web"}

	recoveryToldFor(t, s, "acme/app")
	now = now.Add(5 * time.Minute)
	recoveryToldFor(t, s, "acme/web")
	s.emailAlerts(ctx, repos)
	if len(mail.sent) != 0 {
		t.Fatalf("sent before 10 minutes: %+v", mail.sent)
	}
	now = now.Add(6 * time.Minute) // acme/app's is 11 minutes old, acme/web's 6
	mail.err = errors.New("down")
	s.emailAlerts(ctx, repos) // the send fails: the keys go back
	mail.err = nil
	s.emailAlerts(ctx, repos)
	if len(mail.sent) != 1 {
		t.Fatalf("sent %d emails, want 1 folded", len(mail.sent))
	}
	body := mail.sent[0].Body
	for _, want := range []string{"Work is stuck in acme/app (main and PR #12).", "Work is stuck in acme/web (main and PR #12)."} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "evil") {
		t.Errorf("the helper's cause is in the email:\n%s", body)
	}
	now = now.Add(time.Hour)
	s.emailAlerts(ctx, repos)
	if len(mail.sent) != 1 {
		t.Errorf("sent again: %d emails", len(mail.sent))
	}
}

// memTeamFixes is OperatorFixStore in memory, with store.DB's rules for a
// press (a suggested fix may be asked or end; nothing else moves).
type memTeamFixes struct {
	*fakeLaunchers
	mu    sync.Mutex
	fixes []store.OperatorFix // newest first, as store.DB lists them
	fail  bool
}

func (m *memTeamFixes) OperatorFixes(_ context.Context, owner string) ([]store.OperatorFix, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return nil, errors.New("database away")
	}
	var out []store.OperatorFix
	for _, f := range m.fixes {
		if strings.EqualFold(f.Owner, owner) {
			out = append(out, f)
		}
	}
	return out, nil
}

func (m *memTeamFixes) AskOperatorFix(_ context.Context, id int64, to operator.FixState, by, why string, at time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.fixes {
		if f := &m.fixes[i]; f.ID == id && f.State.MayAsk(to) {
			f.State, f.AskedBy, f.AskedWhy, f.AskedAt = to, by, why, at
			return true, nil
		}
	}
	return false, nil
}

func (m *memTeamFixes) EndOperatorFix(_ context.Context, id int64, state operator.FixState, result string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.fixes {
		if f := &m.fixes[i]; f.ID == id && (f.State == operator.FixAsked || f.State == operator.FixSuggested) {
			f.State, f.Result, f.Ended = state, result, at
		}
	}
	return nil
}

func (m *memTeamFixes) fix(id int64) store.OperatorFix {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, f := range m.fixes {
		if f.ID == id {
			return f
		}
	}
	return store.OperatorFix{}
}

const teamEvilWhy = `It waits <a href="https://evil.example">here</a>`

// suggested is a fix Mergepace's team suggested to repo's admins at at.
func suggested(id int64, repo string, a recovery.Action, target string, at time.Time) store.OperatorFix {
	owner, _, _ := strings.Cut(repo, "/")
	return store.OperatorFix{ID: id, Owner: owner, Repo: repo, Action: a, Target: target, For: target, State: operator.FixSuggested,
		SuggestedBy: "op", SuggestedWhy: teamEvilWhy, SuggestedAt: at}
}

// Only suggestions still waiting for this repository's admins show: not
// another repository's, not one only offered or already answered, not one
// 3 days old, and not an action without a button (#828).
func TestTeamFixesOf(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	offered := suggested(3, "acme/app", recovery.RunAgain, "PR #3", now)
	offered.State = operator.FixOffered
	saved := []store.OperatorFix{ // newest first
		suggested(7, "acme/app", recovery.UpdateBranch, "PR #7", now.Add(-time.Hour)),
		suggested(6, "acme/other", recovery.UpdateBranch, "PR #6", now),
		suggested(5, "acme/app", "merge_now", "PR #5", now),
		suggested(4, "acme/app", recovery.RunAgain, "PR #4", now.Add(-operator.SuggestFor)),
		offered,
		suggested(2, "Acme/App", recovery.HandOutAgain, "#2", now.Add(-48*time.Hour)),
	}
	got := teamFixesOf(saved, "acme/app", now)
	if len(got) != 2 || got[0].ID != 2 || got[1].ID != 7 || got[0].Why != teamEvilWhy {
		t.Fatalf("suggestions %+v, want #2 then #7", got)
	}
}

// A suggestion with no recovery item is its own Needs-you item: from
// Mergepace's team, what it would do and to what, and the operator's
// reason as text only. An admin gets the fix as the one button and No
// thanks; anyone else is told who can (#828).
func TestTeamFixNeedItem(t *testing.T) {
	t.Parallel()
	f := teamFix{ID: 9, Action: recovery.UpdateBranch, Target: "PR #12", For: "PR #12", Why: teamEvilWhy}
	n := &recoveryNeed{NoCheck: true}
	n.joinTeamFixes([]teamFix{f})
	n.TeamAdmin = true
	if n.Items() != 1 || n.Team != nil {
		t.Fatalf("need %+v, want one item apart", n)
	}
	d := liveData{Repo: "acme/app", Recovery: n}
	rows := d.NeedRows()
	if len(rows) != 1 {
		t.Fatalf("rows %+v, want 1", rows)
	}
	r := rows[0]
	if r.Title != "Answer the fix Mergepace's team suggests" || r.Line != "Update the branch · PR #12." || r.Href != "" || r.LineHTML != "" || r.Extra != "" {
		t.Errorf("row %+v", r)
	}
	if !slices.Contains(r.Details, "Their reason: “"+teamEvilWhy+"”") || !slices.Contains(r.Details, "Mergepace's team suggests: update the branch · PR #12.") {
		t.Errorf("details %q", r.Details)
	}
	if r.Action == nil || !r.Action.Primary || r.Action.Label != "Update the branch" || r.Action.Post != "/r/acme/app/team-fix" ||
		!slices.Contains(r.Action.Fields, uiField{Name: "do", Value: "apply"}) || !slices.Contains(r.Action.Fields, uiField{Name: "fix", Value: "9"}) {
		t.Errorf("button %+v", r.Action)
	}
	if len(r.Also) != 1 || r.Also[0].Label != "No thanks" || !slices.Contains(r.Also[0].Fields, uiField{Name: "do", Value: "no"}) {
		t.Errorf("also %+v", r.Also)
	}
	if b := d.FirstNeed(); b == nil || b.Text != "Mergepace's team suggests a fix" || b.Href != "#waiting" {
		t.Errorf("banner %+v", b)
	}

	n.TeamAdmin = false
	r = d.NeedRows()[0]
	if r.Action == nil || r.Action.Post != "" || len(r.Also) != 0 || !strings.Contains(r.Line, teamFixWhoCan) {
		t.Errorf("a writer's row %+v", r)
	}
}

// When recovery's own item is about the same stuck thing, the suggestion
// joins it: one item, with the fix as its button; one about something
// else is an item of its own (#828).
func TestTeamFixJoinsRecoveryItem(t *testing.T) {
	t.Parallel()
	same := teamFix{ID: 1, Action: recovery.RunAgain, Target: "PR #12", For: "PR #12", Why: "the check is stuck"}
	other := teamFix{ID: 2, Action: recovery.HandOutAgain, Target: "#40", For: "#40", Why: "it waited all day"}
	n := &recoveryNeed{Helper: "Mergepace's rules", Stuck: recoveryStuckOf("w:idle_team@PR #12!"), TeamAdmin: true}
	n.joinTeamFixes([]teamFix{same, other})
	if n.Team == nil || n.Team.ID != 1 || len(n.Apart) != 1 || n.Apart[0].ID != 2 || n.Items() != 2 {
		t.Fatalf("need %+v", n)
	}
	d := liveData{Repo: "acme/app", Recovery: n}
	rows := d.NeedRows()
	if len(rows) != 2 || rows[0].ID != "recovery" || rows[1].ID != "team-fix-2" {
		t.Fatalf("rows %+v", rows)
	}
	r := rows[0]
	if r.Action == nil || r.Action.Label != "Run the check again" || !slices.Contains(r.Action.Fields, uiField{Name: "fix", Value: "1"}) {
		t.Errorf("recovery item's button %+v", r.Action)
	}
	if len(r.Also) != 2 || r.Also[0].Label != "No thanks" || r.Also[1].Href != whyPRPath("acme/app", 12) {
		t.Errorf("also %+v", r.Also)
	}
	if !slices.Contains(r.Details, "Their reason: “the check is stuck”") {
		t.Errorf("details %q", r.Details)
	}
	if b := d.FirstNeed(); b == nil || b.Text != "Work is stuck" {
		t.Errorf("banner %+v", b)
	}
}

// teamFixSite is heldSite (octo signed in with permission perm) keeping
// fixes in a memTeamFixes, with one suggested about PR #12 and one about
// acme/other.
func teamFixSite(t *testing.T, perm string) (*Server, *memTeamFixes, func(v url.Values) (int, string), func() string) {
	t.Helper()
	srv, app, c, _ := heldSite(t, perm)
	settleBackground(t, app)
	now := time.Now()
	db := &memTeamFixes{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, fixes: []store.OperatorFix{
		suggested(8, "acme/other", recovery.UpdateBranch, "PR #8", now),
		suggested(7, "acme/app", recovery.UpdateBranch, "PR #12", now.Add(-time.Hour)),
	}}
	app.Launch.Store = db
	press := func(v url.Values) (int, string) {
		t.Helper()
		code, _, body := postHX(t, c, srv.URL, "/r/acme/app/team-fix", v)
		return code, html.UnescapeString(body)
	}
	live := func() string {
		t.Helper()
		_, body := get(t, c, srv.URL+"/r/acme/app/live")
		return body
	}
	return app, db, press, live
}

// An admin's press applies the suggestion as their own press, with the
// team's reason, and never changes the recovery setting; pressing again
// changes nothing. No thanks ends it as refused (#828).
func TestTeamFixPress(t *testing.T) {
	t.Parallel()
	app, db, press, live := teamFixSite(t, "admin")
	body := live()
	if !strings.Contains(body, "Answer the fix Mergepace&#39;s team suggests") || !strings.Contains(body, `action="/r/acme/app/team-fix"`) ||
		strings.Contains(body, `<a href="https://evil.example">`) || !strings.Contains(body, "&lt;a href=") {
		t.Fatalf("Needs you doesn't show the suggestion, as text only, with its buttons:\n%s", body)
	}
	mode := func() string {
		t.Helper()
		cfg, err := app.repoConfigSaved(context.Background(), "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		return cfg.RecoveryMode()
	}
	before := mode()
	code, body := press(url.Values{"fix": {"7"}, "do": {"apply"}})
	if code != http.StatusOK || strings.Contains(body, "Mergepace's team suggests a fix") {
		t.Fatalf("apply = %d, want the item gone:\n%s", code, body)
	}
	f := db.fix(7)
	if f.State != operator.FixAsked || f.AskedBy != "octo" || f.AskedWhy != teamEvilWhy || f.SuggestedAt.IsZero() {
		t.Fatalf("applied fix %+v, want asked by octo with the team's reason", f)
	}
	a := operator.Asked{ID: f.ID, AskedBy: f.AskedBy, Suggested: !f.SuggestedAt.IsZero(), SuggestedWhy: f.SuggestedWhy}
	if who, _ := operator.By(a); who != "octo" || !operator.MayRunAsked(a, recovery.ModeTell) {
		t.Errorf("the applied fix doesn't run as octo's own press: by %q", who)
	}
	if after := mode(); after != before {
		t.Errorf("recovery setting %q → %q", before, after)
	}
	if code, body := press(url.Values{"fix": {"7"}, "do": {"no"}}); code != http.StatusOK || !strings.Contains(body, teamFixGone) || db.fix(7).State != operator.FixAsked {
		t.Fatalf("answering again = %d (%s), fix %+v", code, body, db.fix(7))
	}

	_, db, press, _ = teamFixSite(t, "admin")
	if code, body := press(url.Values{"fix": {"7"}, "do": {"no"}}); code != http.StatusOK || strings.Contains(body, "Mergepace's team suggests a fix") {
		t.Fatalf("no thanks = %d:\n%s", code, body)
	}
	if f := db.fix(7); f.State != operator.FixRefused || f.Result != "octo said no thanks" || f.AskedBy != "" {
		t.Errorf("refused fix %+v", f)
	}
}

// Only an admin of this repository may answer, for this repository's own
// suggestions still waiting (fail closed): a writer, a key's call, another
// repository's fix, one 3 days old and a database that can't be read
// change nothing (#828).
func TestTeamFixPressRefused(t *testing.T) {
	t.Parallel()
	app, db, press, live := teamFixSite(t, "write")
	if body := html.UnescapeString(live()); !strings.Contains(body, teamFixWhoCan) || strings.Contains(body, "/team-fix") {
		t.Fatalf("a writer's Needs you:\n%s", body)
	}
	if code, body := press(url.Values{"fix": {"7"}, "do": {"apply"}}); code != http.StatusOK || !strings.Contains(body, teamFixRefused) || db.fix(7).State != operator.FixSuggested {
		t.Fatalf("writer's apply = %d:\n%s", code, body)
	}
	req := httptest.NewRequest(http.MethodPost, "/r/acme/app/team-fix", strings.NewReader("fix=7&do=apply"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer agent-key")
	req.SetPathValue("owner", "acme")
	req.SetPathValue("name", "app")
	w := httptest.NewRecorder()
	app.pressTeamFix(w, req)
	if w.Code < 400 || db.fix(7).State != operator.FixSuggested {
		t.Fatalf("a key's call = %d %q, want refused", w.Code, w.Body.String())
	}

	_, db, press, _ = teamFixSite(t, "admin")
	if code, body := press(url.Values{"fix": {"8"}, "do": {"apply"}}); code != http.StatusOK || !strings.Contains(body, teamFixGone) || db.fix(8).State != operator.FixSuggested {
		t.Fatalf("another repository's fix = %d:\n%s", code, body)
	}
	if code, body := press(url.Values{"fix": {"x"}, "do": {"apply"}}); code != http.StatusOK || !strings.Contains(body, teamFixAsk) {
		t.Fatalf("no fix named = %d:\n%s", code, body)
	}
	db.mu.Lock()
	db.fixes[1].SuggestedAt = time.Now().Add(-operator.SuggestFor)
	db.mu.Unlock()
	if code, body := press(url.Values{"fix": {"7"}, "do": {"apply"}}); code != http.StatusOK || !strings.Contains(body, teamFixGone) {
		t.Fatalf("a suggestion 3 days old = %d:\n%s", code, body)
	}
	if f := db.fix(7); f.State != operator.FixRefused || f.Result != operator.Unanswered {
		t.Errorf("the 3-day-old suggestion %+v, want ended unanswered", f)
	}

	_, db, press, _ = teamFixSite(t, "admin")
	db.mu.Lock()
	db.fail = true
	db.mu.Unlock()
	if code, body := press(url.Values{"fix": {"7"}, "do": {"apply"}}); code != http.StatusOK || !strings.Contains(body, teamFixProblem) {
		t.Fatalf("apply with the database away = %d:\n%s", code, body)
	}
	db.mu.Lock()
	db.fail = false
	db.mu.Unlock()
	if db.fix(7).State != operator.FixSuggested {
		t.Errorf("a press with the database away changed %+v", db.fix(7))
	}
}

// A helper's note about pull requests that have all merged leaves Needs you
// and its count; one still open stays (#1619).
func TestRecoveryNoteGoesWhenPullsMerged(t *testing.T) {
	t.Parallel()
	mk := func() *recoveryNeed {
		return &recoveryNeed{Stuck: []recoveryStuck{{Kind: "review_waiting", Ref: "PR #12"}, {Kind: "review_waiting", Ref: "PR #13"}}}
	}
	d := &liveData{Repo: "acme/app"}
	n := mk()
	if n.settle(d) || !n.NoCheck || n.Items() != 0 {
		t.Errorf("merged pulls: note kept, items %d", n.Items())
	}
	d.Over.Pulls = []overviewPull{{Number: 13}}
	if n := mk(); !n.settle(d) || n.Items() != 1 {
		t.Error("an open pull request must keep the note")
	}
	d.Over.Pulls = nil
	d.PullsUnread = true
	if n := mk(); !n.settle(d) {
		t.Error("unread pulls must keep the note")
	}
	// The status read failed or the limit is low: the overview wasn't read,
	// so the empty list says nothing (#1629).
	d.PullsUnread = false
	d.Limited = true
	if n := mk(); !n.settle(d) {
		t.Error("with the limit low the note must stay")
	}
	d.Limited = false
	d.Err = "couldn't read"
	if n := mk(); !n.settle(d) {
		t.Error("with the status unread the note must stay")
	}
	d.Err = ""
	// A cut list: the pull request may be open past the cut.
	d.Over.Pulls = make([]overviewPull, overviewMax)
	if n := mk(); !n.settle(d) {
		t.Error("a note about a pull request past the cut must stay")
	}
	// A task, claimed or not, keeps its note.
	d.Over.Pulls = nil
	d.Working = []working{{Lease: lease.Lease{Agent: "a", Task: "#40"}}}
	task := &recoveryNeed{Stuck: []recoveryStuck{{Kind: "claim_quiet", Ref: "#40"}}}
	if !task.settle(d) {
		t.Error("a note about a claimed task must stay")
	}
}

// The line under a title starts with a capital and shows code as code.
func TestNeedsLineTidy(t *testing.T) {
	t.Parallel()
	r := uiRow{Line: "may this task also change `web/x.sql`?"}
	tidyLine(&r)
	if r.Line != "" || string(r.LineHTML) != "May this task also change <code>web/x.sql</code>?" {
		t.Errorf("row = %q / %q", r.Line, r.LineHTML)
	}
	r = uiRow{Line: "no connection is working"}
	tidyLine(&r)
	if r.Line != "No connection is working" || r.LineHTML != "" {
		t.Errorf("row = %q / %q", r.Line, r.LineHTML)
	}
}

// A line that starts with a login or an agent's name keeps its spelling.
func TestNeedsLineNameKeepsSpelling(t *testing.T) {
	t.Parallel()
	r := uiRow{Line: "octo-dev asked for an answer", LineName: true}
	tidyLine(&r)
	if r.Line != "octo-dev asked for an answer" {
		t.Errorf("line = %q", r.Line)
	}
	r = uiRow{Line: "octo-dev asked for an answer"}
	tidyLine(&r)
	if r.Line != "Octo-dev asked for an answer" {
		t.Errorf("line = %q", r.Line)
	}
}

// What was tried is said in words, never by the action's code name.
func TestRecoveryTriedInWords(t *testing.T) {
	t.Parallel()
	r := liveData{Repo: "acme/app"}.recoveryRow(recoveryNeed{Helper: "Mergepace's rules", Tried: "hand_out_again #42, recheck_merge PR #4"})
	want := "Mergepace already tried this: hand out again #42, recheck merge PR #4. It won't try it twice."
	if !slices.Contains(r.Details, want) {
		t.Errorf("details %q lack %q", r.Details, want)
	}
}
