package web

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/emailchoice"
	"github.com/mergepace/mergepace/internal/notifier/email"
	"github.com/mergepace/mergepace/internal/notifier/email/emailtest"
	"github.com/mergepace/mergepace/internal/notify"
)

// emailChoiceSite is notifySite with a mail server and a store that keeps
// the email choices too, as the database does.
func emailChoiceSite(t *testing.T) (*httptest.Server, *Server, *http.Client, *emailtest.Server) {
	t.Helper()
	srv, app, c, st := notifySite(t)
	app.Notify = struct {
		*notify.Memory
		emailchoice.Store
	}{st, &emailchoice.Memory{}}
	fake := emailtest.New(t)
	port := fake.Start(t)
	n := email.New(func(k string) string {
		if k == email.EnvURL {
			return "smtp://127.0.0.1:" + port
		}
		return ""
	}, "mergepace.example.com")
	n.TLS = &tls.Config{RootCAs: fake.RootCAs()}
	app.AlertEmail = &AlertEmail{Notifier: n}
	return srv, app, c, fake
}

// #45: "Email me" on Notifications. Nothing is picked by default; a choice
// with a new address sends one link; opening the link changes nothing until
// Confirm is pressed, and then it works no more.
func TestEmailMe(t *testing.T) {
	t.Parallel()
	srv, _, c, fake := emailChoiceSite(t)
	page := func() string { _, b := get(t, c, srv.URL+"/settings?open=told"); return b }
	if b := page(); !strings.Contains(b, `name="choice" value="nothing" checked`) || strings.Contains(b, "Check your inbox") {
		t.Fatalf("the default:\n%s", b)
	}
	resp, b := hxPost(t, c, srv.URL, "/notifications/email", url.Values{"choice": {"needs"}})
	if resp.StatusCode != http.StatusOK || strings.Contains(b, "<html") || !strings.Contains(b, "Type the email address") || strings.Contains(b, "Saved ✓") {
		t.Fatalf("no address: %d\n%s", resp.StatusCode, b)
	}
	_, b = hxPost(t, c, srv.URL, "/notifications/email", url.Values{"choice": {"needs"}, "address": {"me@example.com"}})
	if !strings.Contains(b, `id="email-me"`) || !strings.Contains(b, "Saved ✓") || !strings.Contains(b, "Check your inbox") || !strings.Contains(b, "Send again") {
		t.Fatalf("saved:\n%s", b)
	}
	msgs, _, _ := fake.Seen()
	if to := fake.Recipients(); len(msgs) != 1 || !slices.Equal(to, []string{"me@example.com"}) {
		t.Fatalf("%d emails, to %q", len(msgs), to)
	}
	if strings.Contains(msgs[0], "octo") {
		t.Errorf("the email names the account:\n%s", msgs[0])
	}
	_, rest, _ := strings.Cut(strings.ReplaceAll(msgs[0], "\r\n", "\n"), "Confirm this address: ")
	line, _, _ := strings.Cut(rest, "\n")
	u, err := url.Parse(line)
	if err != nil || u.Path != emailConfirmPath || u.Query().Get("link") == "" {
		t.Fatalf("the link %q: %v", line, err)
	}
	if _, b = hxPost(t, c, srv.URL, "/notifications/email", url.Values{"again": {"1"}}); !strings.Contains(b, "less than a minute ago") {
		t.Fatalf("Send again at once:\n%s", b)
	}

	if _, b = get(t, c, srv.URL+u.RequestURI()); !strings.Contains(b, "me@example.com") || !strings.Contains(b, ">Confirm</button>") {
		t.Fatalf("the link's page:\n%s", b)
	}
	if b := page(); !strings.Contains(b, "Check your inbox") {
		t.Fatalf("opening the link confirmed the address:\n%s", b)
	}
	press := func() (int, string) {
		resp, b := hxPost(t, c, srv.URL, emailConfirmPath, url.Values{"link": {u.Query().Get("link")}})
		return resp.StatusCode, b
	}
	if code, b := press(); code != http.StatusSeeOther {
		t.Fatalf("confirm: %d\n%s", code, b)
	}
	if b := page(); strings.Contains(b, "Check your inbox") || !strings.Contains(b, `value="me@example.com"`) || !strings.Contains(b, `name="choice" value="needs" checked`) {
		t.Fatalf("after confirming:\n%s", b)
	}
	if code, b := press(); code != http.StatusOK || !strings.Contains(b, "This link doesn&#39;t work any more") {
		t.Fatalf("a second time: %d\n%s", code, b)
	}
}

// A link older than a day says it has expired, and Send again sends a new
// one.
func TestEmailMeExpiredLink(t *testing.T) {
	t.Parallel()
	srv, app, c, fake := emailChoiceSite(t)
	st := app.Notify.(emailchoice.Store)
	if err := st.AskEmailAddress(t.Context(), 1, "me@example.com", "x", app.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, b := get(t, c, srv.URL+"/settings?open=told"); !strings.Contains(b, "has expired") || strings.Contains(b, "Check your inbox") {
		t.Fatalf("expired:\n%s", b)
	}
	if _, b := hxPost(t, c, srv.URL, "/notifications/email", url.Values{"again": {"1"}}); !strings.Contains(b, "Check your inbox") {
		t.Fatalf("Send again:\n%s", b)
	}
	if msgs, _, _ := fake.Seen(); len(msgs) != 1 {
		t.Fatalf("%d emails", len(msgs))
	}
}

// Without a mail server the card is one plain line; signed out, a press is
// refused.
func TestEmailMeOff(t *testing.T) {
	t.Parallel()
	srv, app, c, _ := emailChoiceSite(t)
	app.AlertEmail = nil
	_, b := get(t, c, srv.URL+"/settings?open=told")
	if !strings.Contains(b, "Email isn&#39;t set up on this server.") && !strings.Contains(b, "Email isn't set up on this server.") || strings.Contains(b, `name="choice"`) {
		t.Fatalf("off:\n%s", b)
	}
	if _, b := hxPost(t, c, srv.URL, "/notifications/email", url.Values{"choice": {"needs"}, "address": {"me@example.com"}}); strings.Contains(b, "Saved ✓") {
		t.Fatalf("saved while off:\n%s", b)
	}
	if resp, _ := hxPost(t, http.DefaultClient, srv.URL, "/notifications/email", url.Values{"choice": {"needs"}}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("signed out: %d", resp.StatusCode)
	}
}
