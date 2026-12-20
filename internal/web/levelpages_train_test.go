package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// The organization's and a project's Rules show the merge train and its
// size, and an admin changes both (#5872).
func TestLevelPagesMergeTrain(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/w/acme/rules", projectPage + "/rules"} {
		o, _ := newProjectPageSite(t)
		_, page := o.get(path)
		wantIn(t, path, page, "Merge train", `id="row-merge-train"`, `id="row-merge-train_size"`, "Most pull requests in a train",
			"Automatic", "6 pull requests")
		code, page := o.post(path, form("setting", "merge.train_size", "act", "set", "value", "4", "v", "0"))
		saves := o.fl.savesMade()
		if code != http.StatusOK || len(saves) != 1 {
			t.Fatalf("%s: set the size: %d, %d saves\n%s", path, code, len(saves), page)
		}
		if got, ok := saves[0].changes[0].Value.(int); !ok || got != 4 {
			t.Errorf("%s: saved %+v, want 4", path, saves[0].changes)
		}
		// A size out of range saves nothing and says the range.
		o2, _ := newProjectPageSite(t)
		code, page = o2.post(path, form("setting", "merge.train_size", "act", "set", "value", "99", "v", "0"))
		if code != http.StatusUnprocessableEntity || len(o2.fl.savesMade()) != 0 ||
			!strings.Contains(page, "must be a whole number from 2 to 20") {
			t.Errorf("%s: size 99: %d, %d saves", path, code, len(o2.fl.savesMade()))
		}
		// Off is stricter: saved at once; a word that isn't a choice is refused.
		o3, _ := newProjectPageSite(t)
		if code, _ := o3.post(path, form("setting", "merge.train", "act", "set", "value", "sometimes", "v", "0")); code != http.StatusUnprocessableEntity || len(o3.fl.savesMade()) != 0 {
			t.Errorf("%s: a word that isn't a choice: %d", path, code)
		}
		if code, page := o3.post(path, form("setting", "merge.train", "act", "set", "value", config.TrainOff, "v", "0")); code != http.StatusOK || len(o3.fl.savesMade()) != 1 {
			t.Errorf("%s: train off: %d, %d saves\n%s", path, code, len(o3.fl.savesMade()), page)
		}
	}
}
