package web

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/settings"
)

// "Resume merging" shows on Today's stop line for an admin, and pressing it
// there ends the stop and comes back to Today (#3927).
func TestResumeMergingFromToday(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.MergeStop = &settings.MergeStop{PR: 41, Since: time.Now().Add(-time.Hour)}
	}); err != nil {
		t.Fatal(err)
	}
	button := `<input type="hidden" name="from" value="today"><button type="submit" name="action" value="resume_merging" class="primary">Resume merging</button>`
	if _, b := get(t, c, srv.URL+"/r/acme/app/live"); !strings.Contains(b, "Merging is paused until about") || !strings.Contains(b, button) {
		t.Fatalf("Today with the stop on:\n%s", b)
	}

	resp, b := sendMerge(t, c, srv.URL, url.Values{"action": {"resume_merging"}, "from": {"today"}})
	if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/r/acme/app?resumed=") {
		t.Fatalf("resume from Today: %d %q %s", resp.StatusCode, loc, b)
	}
	// With htmx (the button's own way): back to Today by HX-Redirect.
	stopAgain := func() {
		t.Helper()
		if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
			st.MergeStop = &settings.MergeStop{PR: 41, Since: time.Now().Add(-time.Hour)}
		}); err != nil {
			t.Fatal(err)
		}
	}
	stopAgain()
	code, h, hb := postHX(t, c, srv.URL, "/r/acme/app/settings/merge", url.Values{"action": {"resume_merging"}, "from": {"today"}})
	if loc := h.Get("HX-Redirect"); !strings.HasPrefix(loc, "/r/acme/app?resumed=") {
		t.Fatalf("htmx resume from Today: %d %q %s", code, loc, hb)
	}
	if st, _ := app.Settings.Get("acme/app"); st.MergeStop.On() || st.MergeStop.EndedBy == "" {
		t.Fatalf("stop after resume: %+v", st.MergeStop)
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/r/acme/app/live", nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Current-URL", srv.URL+resp.Header.Get("Location"))
	lr, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer lr.Body.Close()
	raw, _ := io.ReadAll(lr.Body)
	b = string(raw)
	if !strings.Contains(b, "Merging resumed.") || strings.Contains(b, button) || strings.Contains(b, "Merging is paused") {
		t.Fatalf("Today after resume:\n%s", b)
	}
}
