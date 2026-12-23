package web

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/store"
)

// withFindings gives app a sealer and one high finding of acme/app (and
// one of acme/other) kept in memory.
func withFindings(t *testing.T, app *Server) *findingsMem {
	t.Helper()
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	app.Launch.Sealer = sealer
	mem := &findingsMem{}
	for _, f := range []store.SecurityFinding{
		{ID: "F1", Repo: "acme/app", Severity: "high", Files: []string{"web/hook.go"}, At: time.Now().Add(-time.Hour)},
		{ID: "F9", Repo: "acme/other", Severity: "low", At: time.Now().Add(-time.Hour)},
	} {
		f.SealedTitle = sealer.Seal(store.SecurityFindingSealID(f.ID, "title"), findingTitle)
		f.SealedDetails = sealer.Seal(store.SecurityFindingSealID(f.ID, "details"), findingDetails)
		mem.rows = append(mem.rows, f)
	}
	app.SecurityFindings = mem
	return mem
}

// securityGet opens acme/app's Security page with c, with an access key
// when key is set.
func securityGet(t *testing.T, c *http.Client, site, key string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, site+"/r/acme/app/security", nil)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, html.UnescapeString(string(b))
}

// pressDismiss posts Dismiss for id from site's own pages.
func pressDismiss(t *testing.T, c *http.Client, site, id string) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/security/dismiss", strings.NewReader(url.Values{"id": {id}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), html.UnescapeString(string(b))
}

// #5352: an admin sees the findings (severity, title, files, details to
// copy, Dismiss) and the link from Rules › More; only that repository's.
func TestSecurityPageForAdmins(t *testing.T) {
	t.Parallel()
	srv, app, c, _ := heldSite(t, "admin")
	withFindings(t, app)
	code, body := securityGet(t, c, srv.URL, "")
	if code != http.StatusOK {
		t.Fatalf("admin: %d\n%s", code, body)
	}
	for _, want := range []string{"Security", findingTitle, "High", "web/hook.go", findingDetails, "Title: " + findingTitle,
		`data-copy="finding-F1-text"`, ">Copy<", `action="/r/acme/app/security/dismiss"`, ">Dismiss<", "Only admins see this page"} {
		if !strings.Contains(body, want) {
			t.Errorf("admin's page lacks %q", want)
		}
	}
	if strings.Contains(body, "F9") {
		t.Error("another repository's finding is listed")
	}
	if _, rules := get(t, c, srv.URL+"/r/acme/app/rules?open=more"); !strings.Contains(rules, `href="/r/acme/app/security"`) {
		t.Error("Rules › More doesn't link an admin to Security")
	}
}

// #5352: anyone but an admin gets the "no access" page and no link, and
// can't dismiss: a person with write access, someone signed out, a key.
// Nothing of the finding shows in any refusal.
func TestSecurityPageRefusesOthers(t *testing.T) {
	t.Parallel()
	srv, app, c, _ := heldSite(t, "write")
	mem := withFindings(t, app)
	code, body := securityGet(t, c, srv.URL, "")
	if code != http.StatusForbidden || !strings.Contains(body, "Only the admins of acme/app can open its Security page") {
		t.Errorf("a writer: %d\n%s", code, body)
	}
	noFindingText(t, "a writer's page", body)
	if _, rules := get(t, c, srv.URL+"/r/acme/app/rules?open=more"); strings.Contains(rules, "/r/acme/app/security") {
		t.Error("Rules links a writer to Security")
	}
	if code, _, body := pressDismiss(t, c, srv.URL, "F1"); code != http.StatusForbidden {
		t.Errorf("a writer dismissing: %d %q", code, body)
	}
	// Signed out.
	code, body = securityGet(t, noFollowT(t), srv.URL, "")
	if code == http.StatusOK {
		t.Errorf("signed out: %d", code)
	}
	noFindingText(t, "signed out", body)
	if code, _, _ := pressDismiss(t, noFollowT(t), srv.URL, "F1"); code == http.StatusSeeOther {
		t.Errorf("signed out dismissing: %d", code)
	}
	// A key, even alongside an admin's sign-in.
	code, body = securityGet(t, c, srv.URL, "tok")
	if code != http.StatusForbidden {
		t.Errorf("with a key: %d", code)
	}
	noFindingText(t, "with a key", body)
	if len(mem.all()) != 2 {
		t.Errorf("refusals dismissed a finding: %+v", mem.all())
	}
	if got := app.Events.Recent("acme/app", 10); len(got) != 0 {
		t.Errorf("refusals recorded: %+v", got)
	}
}

// #5352: with sign-in off, the page follows the repository's other
// settings (the projects design, "Without sign-in with GitHub"): whoever
// runs the server sees it; a key still doesn't.
func TestSecurityPageWithoutSignIn(t *testing.T) {
	t.Parallel()
	srv, app, _ := mergeSite(t)
	withFindings(t, app)
	code, body := securityGet(t, srv.Client(), srv.URL, "")
	if code != http.StatusOK || !strings.Contains(body, findingTitle) {
		t.Errorf("sign-in off: %d\n%s", code, body)
	}
	if code, body := securityGet(t, srv.Client(), srv.URL, "tok"); code != http.StatusForbidden {
		t.Errorf("sign-in off, with a key: %d\n%s", code, body)
	}
}

// #5352: Dismiss removes the finding for everyone and records who, with
// its severity and ID only, in Recent changes; pressing it again says it's
// gone and records nothing more.
func TestSecurityDismiss(t *testing.T) {
	t.Parallel()
	srv, app, c, _ := heldSite(t, "admin")
	mem := withFindings(t, app)
	code, loc, body := pressDismiss(t, c, srv.URL, "F1")
	if code != http.StatusSeeOther || loc != "/r/acme/app/security?done=dismissed" {
		t.Fatalf("dismiss: %d %q %q", code, loc, body)
	}
	if rows := mem.all(); len(rows) != 1 || rows[0].ID != "F9" {
		t.Fatalf("after dismiss: %+v", rows)
	}
	_, body = get(t, c, srv.URL+loc)
	body = html.UnescapeString(body)
	if strings.Contains(body, findingTitle) || !strings.Contains(body, "Dismissed.") || !strings.Contains(body, "No security findings") {
		t.Errorf("page after dismiss:\n%s", body)
	}
	evs := app.Events.Recent("acme/app", 10)
	if len(evs) != 1 || evs[0].Kind != events.SettingChanged || evs[0].Agent != "octo" || !strings.Contains(evs[0].Detail, "Security finding dismissed: high finding F1") {
		t.Fatalf("audit: %+v", evs)
	}
	noFindingText(t, "the audit line", evs[0].Detail)
	rc := app.withEventChanges("acme/app", nil)
	if len(rc) != 1 || rc[0].What != securityDismissedName || rc[0].Who != "octo" || rc[0].Change != "high finding F1" || rc[0].Restore != "" {
		t.Errorf("Recent changes: %+v", rc)
	}
	if p := undoPathOf(securityDismissedName + ": high finding F1"); p != "/security" {
		t.Errorf("the line leads to %q", p)
	}
	if code, _, body := pressDismiss(t, c, srv.URL, "F1"); code != http.StatusConflict || !strings.Contains(body, "already dismissed") {
		t.Errorf("again: %d %q", code, body)
	}
	if code, _, body := pressDismiss(t, c, srv.URL, ""); code != http.StatusBadRequest || !strings.Contains(body, "didn't know which") {
		t.Errorf("no ID: %d %q", code, body)
	}
	if got := app.Events.Recent("acme/app", 10); len(got) != 1 {
		t.Errorf("refused dismissals recorded: %+v", got)
	}
}

// #5352: a store that can't be read, or no sealer, says so and shows no
// finding; a finding whose seal won't open says so and can be dismissed.
func TestSecurityPageProblems(t *testing.T) {
	t.Parallel()
	srv, app, c, _ := heldSite(t, "admin")
	mem := withFindings(t, app)
	other, err := secret.NewSealer("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	mem.rows[0].SealedDetails = other.Seal(store.SecurityFindingSealID("F1", "details"), findingDetails)
	_, body := securityGet(t, c, srv.URL, "")
	if !strings.Contains(body, msgSecurityTitleBad) || !strings.Contains(body, "can't open this finding") || !strings.Contains(body, ">Dismiss<") {
		t.Errorf("a finding that won't open:\n%s", body)
	}
	noFindingText(t, "a finding that won't open", body)
	mem.mu.Lock()
	mem.err = context.DeadlineExceeded
	mem.mu.Unlock()
	if _, body := securityGet(t, c, srv.URL, ""); !strings.Contains(body, msgSecurityUnread) {
		t.Errorf("store down:\n%s", body)
	}
	if code, _, _ := pressDismiss(t, c, srv.URL, "F1"); code != http.StatusServiceUnavailable {
		t.Errorf("dismiss with the store down: %d", code)
	}
}

// #5352: a saved finding notifies the repository's admins, and only
// them: "A security reviewer found something in acme/app. Open it to read more.", leading to the
// page, with nothing of the finding in it.
func TestSecurityFindingNotifiesAdminsOnly(t *testing.T) {
	t.Parallel()
	for _, perm := range []string{"admin", "write"} {
		_, app, _, _ := heldSite(t, perm)
		withFindings(t, app)
		st := notify.NewMemory()
		app.Notify = st
		ctx := context.Background()
		if err := st.SeeRepo(ctx, notify.Viewer{Person: 1, Login: "octo", Repo: "acme/app", Access: "admin", Seen: time.Now().Add(-time.Hour)}); err != nil {
			t.Fatal(err)
		}
		code, _, msg := app.saveSecurityFinding(ctx, "acme/app", "s-00000000e1",
			securityFindingReq{Title: findingTitle, Severity: "critical", Files: []string{"web/hook.go"}, Details: findingDetails})
		if code != http.StatusCreated {
			t.Fatalf("%s: save %d %q", perm, code, msg)
		}
		items, err := st.Items(ctx, 1, time.Time{}, 10)
		if err != nil {
			t.Fatal(err)
		}
		if perm == "write" {
			if len(items) != 0 {
				t.Errorf("a writer got %+v", items)
			}
			continue
		}
		if len(items) != 1 || items[0].Kind != notify.KindSecurity || items[0].Text != "A security reviewer found something in acme/app. Open it to read more." ||
			!strings.HasSuffix(items[0].Link, "/r/acme/app/security") {
			t.Fatalf("the admin's notice: %+v", items)
		}
		noFindingText(t, "the notice", items[0].Text+items[0].Link+items[0].Key)
	}
}

// #5787: the Details box is the shared copy box, and a finding with markup
// stays text in it, with Copy pointing at it.
func TestSecurityDetailsAreEscapedCopyBox(t *testing.T) {
	t.Parallel()
	srv, app, c, _ := heldSite(t, "admin")
	mem := withFindings(t, app)
	sealer := app.Launch.Sealer
	mem.rows[0].SealedDetails = sealer.Seal(store.SecurityFindingSealID("F1", "details"), "<script>alert(1)</script>")
	resp, err := c.Get(srv.URL + "/r/acme/app/security")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	body := string(b)
	if strings.Contains(body, "<script>alert(1)") {
		t.Error("a finding's markup was not escaped")
	}
	for _, want := range []string{`&lt;script&gt;alert(1)&lt;/script&gt;`, `<span class="copyline"><textarea readonly rows="10" id="finding-F1-text"`, `data-copy="finding-F1-text"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}
