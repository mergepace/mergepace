package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The confirmations of "Delete this organization's data" and of an admin's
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
		app.render(rec, "stopusing", "layout.html", app.page(httptest.NewRequest(http.MethodGet, "/r/acme/app/stop", nil),
			pageData{Repo: "acme/app", Leave: leave}))
		return rec.Body.String()
	}
	if body := render(&leaveView{Org: &orgDeleteView{Owner: "acme"}}); !strings.Contains(body, "Delete acme's data? For every repository of acme, this goes:</p>\n    <ul>\n      "+own) {
		t.Errorf("Delete this organization's data doesn't list its own settings first:\n%s", body)
	}
	for projects, want := range map[string]bool{projectsGo: true, projectsStay: false, projectsMaybe: false} {
		body := render(&leaveView{AdminRemove: &adminRemoveView{Owner: "acme", Projects: projects}})
		if got := strings.Contains(body, own); got != want {
			t.Errorf("Remove, %s: lists its own settings %v, want %v", projects, got, want)
		}
	}
}
