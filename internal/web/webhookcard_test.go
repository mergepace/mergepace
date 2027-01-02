package web

import (
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/web/reviewkindsui"
)

// webhookCardSite is a signed-in site (octo, an admin of acme/app) whose
// repositories can connect kinds, kept in the returned connections, with
// secrets sealed.
func webhookCardSite(t *testing.T, kinds ...integration.Connectable) (srv string, app *Server, h *prHost, c *http.Client, db *fakeConnections) {
	t.Helper()
	site, app, h, c := signedInMergeSite(t)
	db = &fakeConnections{}
	app.Connectables = &integration.Registry[integration.Connectable]{}
	for _, k := range kinds {
		integration.RegisterConnectableIn(app.Connectables, k)
	}
	app.Connections = db
	sealer, err := secret.NewSealer("webhook card test key: at least thirty-two characters")
	if err != nil {
		t.Fatal(err)
	}
	app.Launch.Sealer = sealer
	app.Log = slog.New(slog.DiscardHandler)
	return site.URL, app, h, c, db
}

// pressWebhookCard presses action on the card at path (/r/acme/app/<id>),
// with the page's script (hx) or without.
func pressWebhookCard(t *testing.T, c *http.Client, site, path, action string, hx bool) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+path, strings.NewReader("action="+action))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	if hx {
		req.Header.Set("HX-Request", "true")
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// #1734: the preview webhook's card says a tool that reports its deploys to
// GitHub needs none of it; Connect makes the connection and shows the
// signing secret once, with the address to post to, in an answer that is
// never kept (so never compressed); the card never shows the secret again;
// Remove deletes it, and the secret with it. A press without script makes
// nothing.
func TestPreviewWebhookCard(t *testing.T) {
	t.Parallel()
	site, _, _, c, db := webhookCardSite(t, deploy.Webhook{})
	const at = "/r/acme/app/preview-webhook"
	leadsTo(t, c, site, at, "/r/acme/app/agents?open="+reviewkindsui.ID(reviewkinds.TryItName))
	_, card := getHX(t, c, site+at)
	wantIn(t, "card", card, `id="preview-webhook"`, "Preview webhook", "reports its deploys to GitHub needs none of this", `value="connect"`, `href="/docs/qa#previews"`)
	if resp, _ := pressWebhookCard(t, c, site, at, "connect", false); resp.StatusCode != http.StatusBadRequest || len(db.rows) != 0 {
		t.Fatalf("a press without script made %d rows (status %d)", len(db.rows), resp.StatusCode)
	}
	resp, b := pressWebhookCard(t, c, site, at, "connect", true)
	if !isPartialAnswer(resp, b, `<section class="card" id="preview-webhook"`) || len(db.rows) != 1 {
		t.Fatalf("connect: %d, %d rows\n%s", resp.StatusCode, len(db.rows), b)
	}
	wantIn(t, "connect", b, "only this once", `id="preview-webhook-secret"`, "/api/v1/previews/acme/app", `value="remove"`)
	secretShown := db.only(t).SealedSecret
	if len(secretShown) == 0 {
		t.Fatal("connect saved no sealed secret")
	}
	if _, card = getHX(t, c, site+at); strings.Contains(card, `id="preview-webhook-secret"`) || !strings.Contains(card, "shown once") || !strings.Contains(card, `value="remove"`) {
		t.Fatalf("the card, connected, shows the secret again or offers no Remove:\n%s", card)
	}
	resp, b = pressWebhookCard(t, c, site, at, "remove", true)
	if !isPartialAnswer(resp, b, `<section class="card" id="preview-webhook"`) || len(db.rows) != 0 || !strings.Contains(b, "disconnected") {
		t.Fatalf("remove: %d, %d rows\n%s", resp.StatusCode, len(db.rows), b)
	}
}

// Someone who may only read the repository sees each card with no button,
// and a press (made by hand) connects nothing, removes nothing and never
// answers a secret: the integrations API's own checks hold.
func TestWebhookCardsRefuseAReader(t *testing.T) {
	t.Parallel()
	site, app, h, c, db := webhookCardSite(t, deploy.Webhook{}, apperrors.Webhook{})
	app.Config.AppErrors.Orgs = []string{"acme"}
	for i, id := range []string{"preview-webhook", "error-tool"} {
		at := "/r/acme/app/" + id
		if _, b := pressWebhookCard(t, c, site, at, "connect", true); len(db.rows) != i+1 || !strings.Contains(b, `-secret"`) {
			t.Fatalf("%s: the admin couldn't connect:\n%s", id, b)
		}
	}
	h.mu.Lock()
	h.octo = "read"
	h.mu.Unlock()
	app.perms = permsFrom(nil) // octo is read afresh
	for _, id := range []string{"preview-webhook", "error-tool"} {
		at := "/r/acme/app/" + id
		_, card := getHX(t, c, site+at)
		wantIn(t, id+" card", card, "Only the repository's admins can change it.")
		if strings.Contains(card, `value="remove"`) || strings.Contains(card, `-secret"`) {
			t.Errorf("%s: a reader's card offers Remove or the secret:\n%s", id, card)
		}
		for _, action := range []string{"remove", "connect"} {
			_, b := pressWebhookCard(t, c, site, at, action, true)
			if strings.Contains(b, `-secret"`) || strings.Contains(b, "only this once") {
				t.Errorf("%s %s: a reader got a secret:\n%s", id, action, b)
			}
		}
	}
	if len(db.rows) != 2 {
		t.Errorf("a reader changed the connections: %d left, want 2", len(db.rows))
	}
}
