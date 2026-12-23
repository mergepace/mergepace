package web

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/notifier"
	"github.com/mergepace/mergepace/internal/notify"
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
	if row.Title != "“"+recoveryEvilCause+"”" || row.Line != "Suggested by the test model" {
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
// Resume, for those who may; others get Open Team.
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
	if row.Title != "Mergepace paused connection 2" || row.Line != "Worked out by Mergepace's rules" {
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
	if a := (liveData{Repo: "acme/app"}).recoveryRow(*n).Action; a == nil || a.Post != "" || a.Href != "/r/acme/app/team" {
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
