package web

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
)

// webhookFake is a launcher kind whose secret Mergepace makes and shows
// once, as the webhook kind's: its Spec gives the form's field.
type webhookFake struct{ *launcher.Fake }

func (k webhookFake) Spec() integration.Spec {
	return integration.Spec{Name: k.Name(), Title: "Webhook", Area: integration.AreaLauncher, Docs: "docs/launchers/webhook.md",
		Options: []integration.Option{{Key: "url", Label: "Address", Kind: integration.OptionURL, Help: "Your address.",
			Validate: func(v string) error {
				if !strings.HasPrefix(v, "https://") {
					return errors.New("It starts with https://.")
				}
				return nil
			}}},
		Secrets: []integration.SecretSpec{{Key: "signing_secret", Label: "Signing secret", Made: true, Help: "Your receiver checks each message with it."}},
	}
}

// webhookSite is routineSite with a webhook kind too.
func webhookSite(t *testing.T) (*httptest.Server, *Server, *prHost, *http.Client, *fakeLaunchers, *launcher.Fake) {
	t.Helper()
	srv, app, h, c, db, _ := routineSite(t)
	fake := &launcher.Fake{KindName: "hook"}
	app.Launch.Kinds.Register(webhookFake{fake})
	return srv, app, h, c, db, fake
}

// #3086: a repository admin adds a webhook launcher on the Agents page:
// its address and task size; the roles come from Your team, it runs as
// them, and the signing secret Mergepace makes is shown once, on the page
// that answers Save, and never again (not on reload, not in the logs).
func TestAgentsWebhookForm(t *testing.T) {
	t.Parallel()

	srv, app, _, c, db, fake := webhookSite(t)
	var logs lockedBuffer
	app.Log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	const addr = "https://agents.example.com/start"
	const path = "/r/acme/app/agents/launcher-new"

	_, page := getTeam(t, c, srv.URL+"/r/acme/app/agents?how=launcher-hook")
	has(t, page, `<h3 id="launcher-hook">Webhook</h3>`, `action="/r/acme/app/agents/launcher-new"`, `name="kind" value="hook"`,
		`<label for="launcher-hook-url">Address</label>`, `id="launcher-hook-tier"`,
		"Mergepace makes the Signing secret and shows it once, after you save.")
	if strings.Contains(page, `name="signing_secret"`) {
		t.Error("the form asks for the secret Mergepace makes")
	}
	if strings.Contains(page, "the steps are in the guide") {
		t.Error("the guide line is still there")
	}

	// Refusals: what to fix, nothing added, the address kept.
	for _, tc := range []struct {
		v    url.Values
		code int
		want string
	}{
		{url.Values{"kind": {"hook"}, "url": {"http://agents.example.com/start"}}, http.StatusUnprocessableEntity, "This Address can&#39;t be used. It starts with https://."},
		{url.Values{"kind": {"hook"}, "url": {""}}, http.StatusUnprocessableEntity, "Paste the Address."},
		{url.Values{"kind": {"hook"}, "url": {addr}, "tier": {"huge"}}, http.StatusUnprocessableEntity, "Pick the task size again"},
		// A kind the page has no form for, or none: refused.
		{url.Values{"kind": {"routine"}, "url": {addr}}, http.StatusNotFound, launcherNoKind},
		{url.Values{"kind": {"nope"}, "url": {addr}}, http.StatusNotFound, launcherNoKind},
		{url.Values{"url": {addr}}, http.StatusNotFound, launcherNoKind},
	} {
		code, _, body := postAgentsForm(t, c, srv.URL, path, "", tc.v)
		if code != tc.code || !strings.Contains(body, tc.want) {
			t.Fatalf("%v: %d, want %d with %q\n%s", tc.v, code, tc.code, tc.want, body)
		}
		if tc.code == http.StatusUnprocessableEntity && tc.v.Get("url") != "" && !strings.Contains(body, `value="`+tc.v.Get("url")+`"`) {
			t.Errorf("%v: the address isn't kept", tc.v)
		}
	}
	// A key on the page address; another site's form (CSRF).
	if code, _, _ := postAgentsForm(t, c, srv.URL, path, sharedToken, url.Values{"kind": {"hook"}, "url": {addr}}); code != http.StatusForbidden {
		t.Fatalf("a key on the page address: %d", code)
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(url.Values{"kind": {"hook"}, "url": {addr}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	if resp, err := c.Do(req); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("another site's form: %v %v", resp, err)
	} else {
		resp.Body.Close()
	}
	if len(db.saved) != 0 || len(fake.Calls()) != 0 {
		t.Fatalf("refused saves added %d launchers, started %d", len(db.saved), len(fake.Calls()))
	}

	code, _, body := postAgentsForm(t, c, srv.URL, path, "", url.Values{"kind": {"hook"}, "url": {addr}, "tier": {"strong"}})
	if code != http.StatusOK || len(db.saved) != 1 {
		t.Fatalf("save: %d, %d launchers\n%s", code, len(db.saved), body)
	}
	var l launcher.Launcher
	for _, l = range db.saved {
	}
	if l.Kind != "hook" || l.URL != addr || l.Tier != "strong" || l.RunsAs != "octo" || l.CreatedBy != "octo" ||
		strings.Join(roleNames(l), ",") != "builder,reviewer" {
		t.Fatalf("saved %+v", l)
	}
	made, err := app.Launch.Sealer.Open(l.ID, l.Sealed)
	if err != nil || made == "" {
		t.Fatalf("sealed secret: %q, %v", made, err)
	}
	has(t, body, "Saved. Copy the Signing secret now: it's shown once.", made, "Mergepace sent it a test run")
	if n := strings.Count(body, made); n != 1 {
		t.Errorf("the secret shows %d times on the answer", n)
	}
	calls := fake.Calls()
	if len(calls) != 1 || calls[0].Launcher.ID != l.ID || calls[0].Request.Reason != testReason || calls[0].Secret != made {
		t.Fatalf("calls %+v, want one test start", calls)
	}
	ev := launcherEvents(app)
	if len(ev) != 1 || ev[0].Kind != events.LauncherAdded || strings.Contains(ev[0].Detail, made) {
		t.Fatalf("events %+v", ev)
	}
	// Never again: not on the next page, not on a second Save of the same
	// address (refused), not in the logs.
	_, page = getTeam(t, c, srv.URL+"/r/acme/app/agents")
	has(t, page, statusTesting)
	code, _, body = postAgentsForm(t, c, srv.URL, path, "", url.Values{"kind": {"hook"}, "url": {addr}})
	if code != http.StatusConflict || !strings.Contains(body, "This webhook is already connected") || len(db.saved) != 1 {
		t.Fatalf("the same address again: %d, %d launchers\n%s", code, len(db.saved), body)
	}
	for _, where := range []string{page, body, logs.String()} {
		if strings.Contains(where, made) {
			t.Fatal("the secret shows again")
		}
	}
}

// #3086: only repository admins add a webhook; others don't see the form,
// and their Save is refused with nothing added.
func TestAgentsWebhookFormAdminsOnly(t *testing.T) {
	t.Parallel()

	for _, perm := range []string{"write", "read"} {
		t.Run(perm, func(t *testing.T) {
			t.Parallel()
			srv, app, h, c, db, fake := webhookSite(t)
			h.mu.Lock()
			h.octo = perm
			h.mu.Unlock()
			forgetPerms(app)
			_, page := getTeam(t, c, srv.URL+"/r/acme/app/agents?how=launcher-hook")
			if strings.Contains(page, `action="/r/acme/app/agents/launcher-new"`) {
				t.Errorf("%s access sees the form", perm)
			}
			code, _, body := postAgentsForm(t, c, srv.URL, "/r/acme/app/agents/launcher-new", "", url.Values{"kind": {"hook"}, "url": {"https://agents.example.com/start"}})
			if code != http.StatusForbidden || !strings.Contains(body, "Only the admins of acme/app can connect its webhook.") {
				t.Fatalf("%s access: %d\n%s", perm, code, body)
			}
			if len(db.saved) != 0 || len(fake.Calls()) != 0 {
				t.Fatalf("%s access added %d launchers", perm, len(db.saved))
			}
		})
	}
}
