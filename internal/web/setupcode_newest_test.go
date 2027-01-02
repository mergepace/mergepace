package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
)

// makeLine presses Make the line to copy the way the page does with
// script: an htmx post aimed at the part with the lines.
func makeLine(t *testing.T, c *http.Client, site string, v url.Values) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+"/cli/setup", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", setupLinesID)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return resp, b.String()
}

// setupNewestCase is the shared body: with the codes in memory or in the
// database, only the newest unused line of a choice shows, a code a
// computer used keeps its question, and the answer to the press is only the
// part with the lines, at the new line's heading.
func setupNewestCase(t *testing.T, srv string, c *http.Client, tick func()) {
	t.Helper()
	a := url.Values{"repo": {"acme/app"}, "role": {"builder"}}
	b := url.Values{"repo": {"acme/app"}, "role": {"reviewer"}}

	old := makeSetupCode(t, c, srv, a)
	tick()
	other := makeSetupCode(t, c, srv, b)
	tick()

	// The press with script answers the part only, the new line at its heading.
	resp, part := makeLine(t, c, srv, a)
	if resp.StatusCode != http.StatusOK || strings.Contains(part, "<html") || !strings.Contains(part, `id="setup-rows"`) ||
		!strings.Contains(part, `tabindex="-1" data-focus>Run this on the machine`) {
		t.Fatalf("answer to the press: %d\n%s", resp.StatusCode, part)
	}
	m := setupCodeRe.FindAllStringSubmatch(part, -1)
	if len(m) != 2 {
		t.Fatalf("want one line for each choice, got %d:\n%s", len(m), part)
	}
	if strings.Contains(part, old) || !strings.Contains(part, other) || m[0][1] == old {
		t.Fatalf("the older line of one choice still shows (old %s, other %s):\n%s", old, other, part)
	}
	newest := m[0][1]
	if _, page := get(t, c, srv+"/cli/setup"); strings.Contains(page, old) || !strings.Contains(page, newest) {
		t.Fatalf("the page shows the older line:\n%s", page)
	}

	// A refused press says why next to the button and leaves the lines.
	resp, said := makeLine(t, c, srv, url.Values{"repo": {"acme/app"}})
	if resp.StatusCode != http.StatusOK || resp.Header.Get("HX-Retarget") != "#setup-problem" || !strings.Contains(said, "build, review, or both") ||
		!strings.Contains(said, "data-focus") || strings.Contains(said, "<html") {
		t.Fatalf("refused: %d %q\n%s", resp.StatusCode, resp.Header.Get("HX-Retarget"), said)
	}

	// A computer uses the newest: its question shows, and no unused line
	// of that choice does, not even one older than it.
	tick()
	if st, out := post(t, srv+"/api/v1/cli/setup", "", `{"code":"`+newest+`","machine":"box-1"}`); st != http.StatusOK || out["request"] == nil {
		t.Fatalf("use: %d %v", st, out)
	}
	_, page := get(t, c, srv+"/cli/setup/part")
	if !strings.Contains(page, "A machine named box-1") || !strings.Contains(page, "Approve?") || strings.Contains(page, old) ||
		strings.Contains(page, "Setup code <strong>"+newest) || !strings.Contains(page, other) {
		t.Fatalf("after a computer used it:\n%s", page)
	}
}

func TestSetupCodeNewestOnlyInMemory(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	now := time.Now()
	app.Now = func() time.Time { return now }
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	setupNewestCase(t, srv.URL, c, func() { now = now.Add(time.Second) })
}

func TestSetupCodeNewestOnlyInDatabase(t *testing.T) {
	t.Parallel()

	now := time.Now()
	db := sharedDB(t)
	srv, _ := sharedCopy(t, db, func() time.Time { return now })
	c, _ := signIn(t, srv, "good")
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	setupNewestCase(t, srv.URL, c, func() { now = now.Add(time.Second) })
}

func TestOnlyNewestLines(t *testing.T) {
	t.Parallel()

	at := time.Date(2027, 1, 2, 3, 0, 0, 0, time.UTC)
	mk := func(code, state, role string, min int) setupCodeRow {
		return setupCodeRow{Code: code, State: state, Expires: at.Add(time.Duration(min) * time.Minute),
			Choice: setupChoice{Repos: []string{"Acme/app"}, Roles: []string{role}}}
	}
	got := onlyNewestLines([]setupCodeRow{
		mk("D", setupWaiting, "builder", 5), // newer than the computer: another machine
		mk("C", setupUsed, "builder", 4),
		mk("B", setupWaiting, "builder", 3), // older than a used code: hidden
		mk("A", setupWaiting, "builder", 2), // older: hidden
		mk("R", setupWaiting, "reviewer", 1),
	})
	var codes []string
	for _, r := range got {
		codes = append(codes, r.Code)
	}
	if strings.Join(codes, "") != "DCR" {
		t.Fatalf("got %v, want D C R", codes)
	}
}
