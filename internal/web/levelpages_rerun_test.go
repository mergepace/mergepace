package web

import (
	"net/http"
	"strings"
	"testing"
)

// The organization's and a project's Rules show "Run main's failed jobs
// again once" (off unless set), and an admin turns it on and off (#29).
// Anything but a choice is refused and saves nothing.
func TestLevelPagesRerunFailedOnMain(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/o/acme/rules", projectPage + "/rules"} {
		o, _ := newProjectPageSite(t)
		_, page := o.get(path)
		wantIn(t, path, page, "Run main's failed jobs again once", `id="row-ci-rerun_failed_on_main"`, "Actions: Read and write")
		// On writes to the repository's CI: "Looser:" first, nothing saved yet.
		code, page := o.post(path, form("setting", "ci.rerun_failed_on_main", "act", "set", "value", "on", "v", "0"))
		if code != http.StatusOK || len(o.fl.savesMade()) != 0 || !strings.Contains(page, "Looser:") {
			t.Fatalf("%s: on: %d, %d saves\n%s", path, code, len(o.fl.savesMade()), page)
		}
		if code, page := o.post(path, form("setting", "ci.rerun_failed_on_main", "act", "set", "value", "on", "v", "0", "confirm", confirmOf(t, page))); code != http.StatusOK || len(o.fl.savesMade()) != 1 {
			t.Fatalf("%s: Use it: %d, %d saves\n%s", path, code, len(o.fl.savesMade()), page)
		} else if got, ok := o.fl.savesMade()[0].changes[0].Value.(bool); !ok || !got {
			t.Errorf("%s: saved %+v, want true", path, o.fl.savesMade()[0].changes)
		}
		o2, _ := newProjectPageSite(t)
		if code, _ := o2.post(path, form("setting", "ci.rerun_failed_on_main", "act", "set", "value", "sometimes", "v", "0")); code != http.StatusUnprocessableEntity || len(o2.fl.savesMade()) != 0 {
			t.Errorf("%s: a word that isn't a choice: %d, %d saves", path, code, len(o2.fl.savesMade()))
		}
		_, page = o2.get(path)
		if strings.Contains(page, "row-ci-rerun_failed_on_main") && !strings.Contains(page, "Off") {
			t.Errorf("%s: the row doesn't say it is off", path)
		}
	}
}
