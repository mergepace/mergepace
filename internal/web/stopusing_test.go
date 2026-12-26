package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The confirmations of "Delete this account's data" and of an admin's
// Remove list the organization's own settings among what goes (#39): an
// asked deletion leaves nothing of the organization behind. The admin's
// lists them only when its projects go too, as they need the same code
// host.
func TestStopUsingConfirmationListsOwnSettings(t *testing.T) {
	t.Parallel()
	_, app, _, _, _, _, _ := stopSite(t)
	const own = "<li>Its own settings and their history</li>"
	render := func(leave *leaveView) string {
		rec := httptest.NewRecorder()
		renderStopPart(t, app, rec, pageData{Repo: "acme/app", Leave: leave})
		return rec.Body.String()
	}
	if body := render(&leaveView{Org: &orgDeleteView{Owner: "acme"}}); !strings.Contains(body, "Delete acme's data? For every repository of acme, this goes:</p>\n    <ul>\n      "+own) {
		t.Errorf("Delete this account's data doesn't list its own settings first:\n%s", body)
	}
	for projects, want := range map[string]bool{projectsGo: true, projectsStay: false, projectsMaybe: false} {
		body := render(&leaveView{AdminRemove: &adminRemoveView{Owner: "acme", Projects: projects}})
		if got := strings.Contains(body, own); got != want {
			t.Errorf("Remove, %s: lists its own settings %v, want %v", projects, got, want)
		}
	}
}

// renderStopPart draws what the panel "Stop using Mergepace here" holds.
func renderStopPart(t *testing.T, app *Server, w io.Writer, d pageData) {
	t.Helper()
	body, err := app.partial("stopusing", "stopblock", d)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(w, string(body))
}

// pressOrgDelete presses "Delete this account's data" on octo/app: the
// status without script, and what the panel shows with it (the fake code
// host has no octo/app, whose Settings no one can open).
func pressOrgDelete(app *Server, req func(method, body string) *http.Request) (int, string) {
	plain, part := httptest.NewRecorder(), httptest.NewRecorder()
	app.deleteOrgData(plain, req(http.MethodPost, "delete=org"), "octo/app")
	r := req(http.MethodPost, "delete=org")
	r.Header.Set("HX-Request", "true")
	app.deleteOrgData(part, r, "octo/app")
	return plain.Code, part.Body.String()
}
