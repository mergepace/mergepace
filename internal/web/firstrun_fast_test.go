package web

import (
	"testing"
)

// The first run's edit-only parts don't wait for the git host (#6292): the
// person's access comes from the answer kept, and with none kept it is
// "may not" (fails closed) while one read starts behind the page.
func TestFirstRunFactsDontAskHostForAccess(t *testing.T) {
	t.Parallel()
	srv, app, c, _, _, _ := homeFastSite(t, &memRepoLists{}, &MemoryPageSnaps{})
	app.firstLabels.after = firedAfter // the short wait ends at once
	r := requestAs(t, srv, c)

	if app.firstCanEdit(r.Context(), r, "acme/app") {
		t.Error("with no kept access answer, the first run offers edit-only actions")
	}
	// Asked again at once, the read behind the page is not started twice.
	app.firstCanEdit(r.Context(), r, "acme/app")
	app.firstLabels.mu.Lock()
	n := len(app.firstLabels.accessAt)
	app.firstLabels.mu.Unlock()
	if n != 1 {
		t.Errorf("%d access reads noted for one person and repository, want 1", n)
	}
}
