package web

import (
	"context"
	"crypto/tls"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/notifier/email"
	"github.com/mergepace/mergepace/internal/notifier/email/emailtest"
	"github.com/mergepace/mergepace/internal/notify"
)

// alertKeys is the database's event_once keys in memory: one claim per
// key, shared by every "server copy" given it.
type alertKeys struct {
	mu   sync.Mutex
	keys map[string]bool
	err  error // every call fails with it
}

func (k *alertKeys) ClaimEventOnce(_ context.Context, repo, key string, _ time.Time) (bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.err != nil {
		return false, k.err
	}
	if k.keys == nil {
		k.keys = map[string]bool{}
	}
	id := strings.ToLower(repo) + "|" + key
	if k.keys[id] {
		return false, nil
	}
	k.keys[id] = true
	return true, nil
}

func (k *alertKeys) ForgetEventOnce(_ context.Context, repo, key string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.keys, strings.ToLower(repo)+"|"+key)
	return k.err
}

// alertSite is notifySite with acme/app and acme/web seen by its admin an
// hour before now, the clock at now, and alert emails going to
// ops@example.com through a fake mail server (no real mail is sent).
func alertSite(t *testing.T) (*Server, *emailtest.Server, *alertKeys, *time.Time) {
	t.Helper()
	_, app, _, st := notifySite(t)
	now := time.Now().UTC().Truncate(time.Second)
	app.Now = func() time.Time { return now }
	for _, repo := range []string{"acme/app", "acme/web"} {
		if err := st.SeeRepo(context.Background(), notify.Viewer{Person: 1, Login: "octo", Repo: repo, Access: "admin", Seen: now.Add(-time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	fake := emailtest.New(t)
	port := fake.Start(t)
	n := email.New(func(k string) string {
		if k == email.EnvURL {
			return "smtp://127.0.0.1:" + port
		}
		return ""
	}, "mergepace.example.com")
	n.TLS = &tls.Config{RootCAs: fake.RootCAs()}
	n.Timeout = 10 * time.Second
	keys := &alertKeys{}
	app.AlertEmail = &AlertEmail{Notifier: n, To: "ops@example.com", Keys: keys}
	return app, fake, keys, &now
}

// mainRedEmails are the emails the fake got that say main is red (pull
// request #42 is open on the test site, so "nothing has merged" may come
// too).
func mainRedEmails(fake *emailtest.Server) []string {
	msgs, _, _ := fake.Seen()
	var out []string
	for _, m := range msgs {
		if strings.Contains(m, "failing on main") {
			out = append(out, m)
		}
	}
	return out
}

// tickAlerts runs one notifications pass that looks at Stuck now items
// too (the pass alert emails run in), as a fresh server copy would.
func tickAlerts(app *Server) {
	app.notifyTick(context.Background(), newNotifyWatch(app.Now()))
}

// #6495: main red for over an hour emails the alert address once: not
// before the hour, not again on the next round, after a restart or from a
// second server copy sharing the database. The email holds Mergepace's own
// words and the repository's link, never the failing run's details.
func TestAlertEmailMainRedOnce(t *testing.T) {
	t.Parallel()
	app, fake, keys, now := alertSite(t)
	red := *now
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainRed, Detail: "run-77", At: red})

	*now = red.Add(50 * time.Minute)
	tickAlerts(app)
	if msgs, _, _ := fake.Seen(); len(msgs) != 0 {
		t.Fatalf("emailed before the hour: %d", len(msgs))
	}

	*now = red.Add(61 * time.Minute)
	tickAlerts(app)
	// A second server copy (or the same one after a restart) with the
	// same saved keys.
	_, other, _, _ := notifySite(t)
	other.Now, other.Events, other.AlertEmail = app.Now, app.Events, &AlertEmail{Notifier: app.AlertEmail.Notifier, To: "ops@example.com", Keys: keys}
	if err := other.Notify.SeeRepo(context.Background(), notify.Viewer{Person: 1, Login: "octo", Repo: "acme/app", Access: "admin", Seen: red}); err != nil {
		t.Fatal(err)
	}
	*now = red.Add(3 * time.Hour)
	tickAlerts(app)
	tickAlerts(other)

	msgs := mainRedEmails(fake)
	if len(msgs) != 1 {
		t.Fatalf("%d emails, want exactly one for the incident", len(msgs))
	}
	m := msgs[0]
	for _, want := range []string{"To: ops@example.com", "Subject: Mergepace: tests failing on main in acme/app", "Tests have been failing on main in acme/app for 1 h", "Nothing merges until they pass.", "See what failed: ", "To stop them, ask whoever runs this Mergepace server."} {
		if !strings.Contains(m, want) {
			t.Errorf("email lacks %q:\n%s", want, m)
		}
	}
	if strings.Contains(m, "run-77") {
		t.Errorf("the event's detail is in the email:\n%s", m)
	}
	for _, got := range fake.Recipients() {
		if got != "ops@example.com" {
			t.Errorf("sent to %q, want only the alert address", got)
		}
	}

	// A new break after main passed again is a new incident.
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainGreen, Detail: "run-78", At: red.Add(3*time.Hour + time.Minute)})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainRed, Detail: "run-79", At: red.Add(4 * time.Hour)})
	*now = red.Add(5*time.Hour + time.Minute)
	tickAlerts(app)
	if msgs := mainRedEmails(fake); len(msgs) != 2 {
		t.Fatalf("%d emails after a second break, want 2", len(msgs))
	}
}

// #6495: no email when main passes again within the hour, when email
// isn't set up on the server, or when the sent keys can't be read (never
// risk sending twice).
func TestAlertEmailNotSent(t *testing.T) {
	t.Parallel()

	t.Run("green within the hour", func(t *testing.T) {
		t.Parallel()
		app, fake, _, now := alertSite(t)
		red := *now
		app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainRed, Detail: "r1", At: red})
		app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainGreen, Detail: "r2", At: red.Add(40 * time.Minute)})
		*now = red.Add(2 * time.Hour)
		tickAlerts(app)
		if msgs := mainRedEmails(fake); len(msgs) != 0 {
			t.Fatalf("emailed though main passed again: %q", msgs)
		}
	})

	t.Run("email not set up", func(t *testing.T) {
		t.Parallel()
		app, fake, _, now := alertSite(t)
		app.AlertEmail.Notifier = email.New(func(string) string { return "" }, "h") // MERGEPACE_SMTP_URL unset
		red := *now
		app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainRed, Detail: "r1", At: red})
		*now = red.Add(2 * time.Hour)
		tickAlerts(app)
		app.AlertEmail = nil // alertEmailFrom's answer then
		tickAlerts(app)
		if _, conns, _ := fake.Seen(); conns != 0 {
			t.Fatalf("%d connections to the mail server", conns)
		}
	})

	t.Run("no database", func(t *testing.T) {
		t.Parallel()
		app, fake, keys, now := alertSite(t)
		keys.err = ErrNoDatabase
		red := *now
		app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainRed, Detail: "r1", At: red})
		*now = red.Add(2 * time.Hour)
		tickAlerts(app)
		keys.mu.Lock()
		keys.err = errors.New("database timed out")
		keys.mu.Unlock()
		tickAlerts(app)
		if _, conns, _ := fake.Seen(); conns != 0 {
			t.Fatalf("sent without knowing what was sent: %d connections", conns)
		}
	})
}

// #6495: many repositories in one round make one email; a send that fails
// gives its problems back, so the next round sends them.
func TestAlertEmailOneForMany(t *testing.T) {
	t.Parallel()
	app, fake, keys, now := alertSite(t)
	red := *now
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainRed, Detail: "a1", At: red})
	app.Events.Add(events.Event{Repo: "acme/web", Kind: events.MainRed, Detail: "w1", At: red})
	*now = red.Add(2 * time.Hour)

	working := app.AlertEmail.Notifier
	app.AlertEmail.Notifier = email.New(func(k string) string {
		if k == email.EnvURL {
			return "smtp://127.0.0.1:1" // nothing listens: the send fails
		}
		return ""
	}, "h")
	tickAlerts(app)
	keys.mu.Lock()
	left := len(keys.keys)
	keys.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d problems kept as sent after the send failed", left)
	}

	app.AlertEmail.Notifier = working
	tickAlerts(app)
	tickAlerts(app)
	msgs, _, _ := fake.Seen()
	if len(msgs) != 1 {
		t.Fatalf("%d emails, want one for both repositories", len(msgs))
	}
	for _, want := range []string{"Subject: Mergepace: 3 things need you", "main in acme/app", "main in acme/web"} {
		if !strings.Contains(msgs[0], want) {
			t.Errorf("email lacks %q:\n%s", want, msgs[0])
		}
	}
}

// #6495: nothing merged for two hours while a task is claimed emails once;
// a merge since, or nothing waiting, doesn't.
func TestAlertEmailNoMerges(t *testing.T) {
	t.Parallel()
	app, fake, _, now := alertSite(t)
	start := *now
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 3, At: start})
	if _, err := app.Router.Leases.Grant("acme/app", "builder-1", "#9", []string{"a.go"}, 12*time.Hour, start); err != nil {
		t.Fatal(err)
	}
	*now = start.Add(time.Hour)
	tickAlerts(app)
	if msgs, _, _ := fake.Seen(); len(msgs) != 0 {
		t.Fatalf("emailed an hour after a merge: %d", len(msgs))
	}
	*now = start.Add(2*time.Hour + time.Minute)
	tickAlerts(app)
	tickAlerts(app)
	msgs, _, _ := fake.Seen()
	if len(msgs) != 1 || !strings.Contains(msgs[0], "Nothing has merged in acme/app for 2 h 1 min, while 1 pull request and 1 task an agent is working on wait.") {
		t.Fatalf("emails %q, want one saying nothing merged while a task waits", msgs)
	}
	if strings.Contains(msgs[0], "acme/web") {
		t.Errorf("acme/web has nothing waiting but is in the email:\n%s", msgs[0])
	}
}

// The words and keys of each problem, without a server.
func TestAlertProblems(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	l := notify.Links{Repo: func(repo string) string { return "https://mp.example.com/r/" + repo }}
	evs := []events.Event{ // newest first
		{Repo: "acme/app", Kind: events.CIFailed, PR: 4, At: now.Add(-10 * time.Minute)},
		{Repo: "acme/app", Kind: events.MainRed, Detail: "c9", At: now.Add(-90 * time.Minute)},
		{Repo: "acme/app", Kind: events.PRMerged, PR: 2, At: now.Add(-3 * time.Hour)},
	}
	p, ok := mainRedProblem("acme/app", evs, now, l)
	if !ok || p.Key != notify.KindMainRed+":c9" || p.Link != "https://mp.example.com/r/acme/app" || p.Text != "Tests have been failing on main in acme/app for 1 h 30 min. Nothing merges until they pass." {
		t.Fatalf("main red: %+v %v", p, ok)
	}
	if _, ok := mainRedProblem("acme/app", append([]events.Event{{Kind: events.MainFixed, At: now}}, evs...), now, l); ok {
		t.Error("main fixed still counts as red")
	}
	if since, part := lastMergeOf(evs); !since.Equal(now.Add(-3*time.Hour)) || part != "1797238800" {
		t.Errorf("last merge %v %q", since, part)
	}
	if since, part := lastMergeOf(evs[:2]); !since.Equal(now.Add(-90*time.Minute)) || part != "none" {
		t.Errorf("no merge kept: %v %q", since, part)
	}
	m := alertMessage([]alertProblem{{Repo: "acme/app", Text: "One.", Link: "/r/acme/app"}})
	if strings.Contains(m.Body, "Open:") {
		t.Errorf("a link that isn't a full address is in the email:\n%s", m.Body)
	}
}
