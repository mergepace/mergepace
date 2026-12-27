package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/setupcheck"
)

// #4720: Setup's "Fix it" (an unpinned check) offers the same admin bypass
// choice as "Require it", from the same code: off, with its "Looser:" line,
// and the press counts it only with that line sent back.
func TestSetupFixItOffersBypass(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ problem, button string }{{"unpinned", "Fix it"}, {"ready", "Require it"}} {
		d := setupRows("https://github.com", "acme/app", "", []setupcheck.Row{requireRow(tc.problem)}, setupCan{Edit: true, Require: true}, nil)
		var got []setupLink
		for _, r := range d.Todo {
			got = append(got, r.Links...)
		}
		if len(got) != 1 || got[0].Text != tc.button || got[0].Action != "/r/acme/app/setup/require" || got[0].Bypass != setupcheck.AdminBypassLooser() {
			t.Fatalf("%s: links %+v", tc.problem, got)
		}
	}

	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{requireRow("unpinned")}}}
	srv, _, _, c := setupSite(t, f)
	_, body := get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
	inOrder(t, body, `action="/r/acme/app/setup/require"`, "Fix it", `name="admin_bypass" value="1">`,
		"Let admins merge by hand if Mergepace is down", "Looser: repository admins can merge without Mergepace&#39;s check.")
	if strings.Contains(body, `name="admin_bypass" value="1" checked`) {
		t.Fatalf("the bypass choice is on by default:\n%s", body)
	}

	// Asked for without the Looser: line: refused, nothing written.
	code, _, out := pressForm(t, c, srv.URL, "require", url.Values{"admin_bypass": {"1"}}, "")
	if code != http.StatusUnprocessableEntity || !strings.Contains(out, "Nothing was changed") {
		t.Fatalf("unconfirmed: %d\n%s", code, out)
	}
}
