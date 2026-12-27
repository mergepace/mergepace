package settings

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// A version before these four choices can't read a saved row that names one
// (docs/hosting.md, "Upgrade notes"), so a repository that never turned one
// on, or turned it off again, has none in its row.
func TestSwitchesThatAreOffArentSaved(t *testing.T) {
	t.Parallel()
	base := config.Default()
	st := From("acme/app", base)
	keys := []string{"rerun_stopped_on_pulls", "rerun_reported_flaky_on_pulls", "flaky_issues", "open_pull_requests"}
	in := func(when string, want bool) {
		t.Helper()
		b, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range keys {
			if strings.Contains(string(b), `"`+k+`"`) != want {
				t.Errorf("%s: %s in the row is %v, want %v", when, k, !want, want)
			}
		}
	}
	in("never set", false)
	st.RerunStopped, st.RerunFlaky, st.FlakyIssues, st.OpenPulls = true, true, true, true
	in("on", true)
	st.RerunStopped, st.RerunFlaky, st.FlakyIssues, st.OpenPulls = false, false, false, false
	in("off again", false)
}
