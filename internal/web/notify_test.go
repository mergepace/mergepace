package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/oauth"
)

// notifySite is signedInMergeSite (octo, account 1, admin on acme/app,
// with pull request #42 open) with notifications kept in memory.
func notifySite(t *testing.T) (*httptest.Server, *Server, *http.Client, *notify.Memory) {
	t.Helper()
	srv, app, _, browser := signedInMergeSite(t)
	st := notify.NewMemory()
	app.Notify = st
	return srv, app, browser, st
}

func pressFollow(t *testing.T, c *http.Client, site, action string, pr string) (int, string) {
	t.Helper()
	return pressFollowIn(t, c, site, "acme/app", action, pr)
}

func pressFollowIn(t *testing.T, c *http.Client, site, repo, action string, pr string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+"/r/"+repo+"/"+action, strings.NewReader(url.Values{"pr": {pr}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	cc := *c
	cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := cc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// #858: "Follow" on the Merging page's pull request rows follows it for the
// signed-in person, once pressed it reads "Following ✓" and unfollows; a
// pull request that isn't open is refused in plain words. Opening the
// repository's pages records the person as a viewer, with their access, and
// every page has the bell.
func TestFollowOnPullRequestRows(t *testing.T) {
	t.Parallel()

	srv, _, c, st := notifySite(t)
	_, b := get(t, c, srv.URL+"/r/acme/app/rules")
	if !strings.Contains(b, `action="/r/acme/app/follow"`) || !strings.Contains(b, ">Follow</button>") {
		t.Fatalf("no Follow on the rows:\n%s", b)
	}
	if !strings.Contains(b, `href="/notifications"`) {
		t.Fatal("no bell in the header")
	}
	if code, _ := pressFollow(t, c, srv.URL, "follow", "42"); code != http.StatusSeeOther {
		t.Fatalf("follow: %d", code)
	}
	fs, _ := st.Follows(context.Background(), 1, time.Now())
	if len(fs) != 1 || fs[0].PR != 42 || fs[0].Repo != "acme/app" || fs[0].Ends.Sub(fs[0].Since) != notify.FollowFor {
		t.Fatalf("follows %+v", fs)
	}
	if _, b := get(t, c, srv.URL+"/r/acme/app/rules"); !strings.Contains(b, "Following ✓") || !strings.Contains(b, `action="/r/acme/app/unfollow"`) {
		t.Fatal("the row doesn't say Following")
	}
	if code, b := pressFollow(t, c, srv.URL, "follow", "999"); code != http.StatusConflict || !strings.Contains(b, "no open pull request #999") {
		t.Fatalf("closed or unknown pull request: %d %s", code, b)
	}
	if code, _ := pressFollow(t, c, srv.URL, "unfollow", "42"); code != http.StatusSeeOther {
		t.Fatalf("unfollow: %d", code)
	}
	if fs, _ := st.Follows(context.Background(), 1, time.Now()); len(fs) != 0 {
		t.Fatalf("still following: %+v", fs)
	}
	vs, _ := st.Viewers(context.Background(), "acme/app", time.Time{})
	if len(vs) != 1 || vs[0].Person != 1 || vs[0].Access != "admin" {
		t.Fatalf("viewers %+v", vs)
	}
}

func TestAPINotifications(t *testing.T) {
	t.Parallel()

	_, app, _, st := notifySite(t)
	now := time.Now()
	_, _ = st.AddItems(context.Background(), []notify.Item{
		{Person: 1, Repo: "acme/app", Kind: notify.KindMainRed, Text: "a", Key: "1", At: now},
		{Person: 1, Repo: "acme/web", Kind: notify.KindMainRed, Text: "b", Key: "2", At: now},
		{Person: 2, Repo: "acme/app", Kind: notify.KindMainRed, Text: "c", Key: "3", At: now},
	})
	call := func(c *agenttoken.Claims, query string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/notifications"+query, nil)
		if c != nil {
			req = req.WithContext(context.WithValue(req.Context(), keyClaimsKey{}, *c))
		}
		rec := httptest.NewRecorder()
		app.apiNotifications(rec, req)
		return rec.Code, rec.Body.String()
	}
	code, b := call(&agenttoken.Claims{Repo: "acme/app", By: "octo", ID: 1}, "")
	var out notificationsAnswer
	if err := json.Unmarshal([]byte(b), &out); err != nil || code != http.StatusOK || len(out.Notifications) != 1 || out.Notifications[0].Text != "a" || !out.Notifications[0].New {
		t.Fatalf("%d %s", code, b)
	}
	if strings.Contains(b, `"Key"`) || strings.Contains(b, `"person"`) {
		t.Fatalf("internal fields in the answer: %s", b)
	}
	// The worker key mergepace login makes reads its repositories' items.
	code, b = call(&agenttoken.Claims{By: "octo", ID: 1, Kind: agenttoken.KindWorker, Role: agenttoken.RoleBuilder, Repos: []string{"acme/web", "acme/other"}}, "")
	out = notificationsAnswer{}
	if err := json.Unmarshal([]byte(b), &out); err != nil || code != http.StatusOK || len(out.Notifications) != 1 || out.Notifications[0].Text != "b" {
		t.Fatalf("access key: %d %s", code, b)
	}
	for _, c := range []*agenttoken.Claims{nil, {Repo: "acme/app", ID: 1, Kind: agenttoken.KindStart}, {Repo: "acme/app"},
		{Repo: "acme/app", By: "octo", ID: 1, Owned: true},
		{By: "octo", ID: 1, Kind: agenttoken.KindWorker, Owned: true, Repos: []string{"acme/app"}},
		{ID: 1, Kind: agenttoken.KindWorker}} {
		if code, _ := call(c, ""); code != http.StatusForbidden {
			t.Errorf("%+v: %d, want 403", c, code)
		}
	}
	if code, _ := call(&agenttoken.Claims{Repo: "acme/app", ID: 1}, "?limit=0"); code != http.StatusUnprocessableEntity {
		t.Fatalf("limit 0: %d", code)
	}
	app.Notify = nil
	if code, _ := call(&agenttoken.Claims{Repo: "acme/app", ID: 1}, ""); code != http.StatusServiceUnavailable {
		t.Fatalf("off: %d", code)
	}
}

func TestMCPFollowPR(t *testing.T) {
	t.Parallel()

	_, app, _, st := notifySite(t)
	var tool mcp.Tool
	for _, tl := range app.mcpTools(httptest.NewRequest(http.MethodPost, "/mcp", nil)) {
		if tl.Name == "follow_pr" {
			tool = tl
		}
	}
	if tool.Call == nil {
		t.Fatal("no follow_pr tool")
	}
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	msg := func(args string) string {
		_, err := tool.Call(octo, json.RawMessage(args))
		var ue *mcp.UserError
		if !errors.As(err, &ue) {
			t.Fatalf("%s: %v, want a user error", args, err)
		}
		return ue.Msg
	}
	if m := msg(`{"repo":"acme/app","pr":42,"agent":"builder-a-s-7f3c01"}`); !strings.Contains(m, "runs Mergepace started can't follow") {
		t.Fatalf("role start: %s", m)
	}
	if m := msg(`{"repo":"acme/app","pr":999}`); !strings.Contains(m, "no open pull request #999") {
		t.Fatalf("not open: %s", m)
	}
	out, err := tool.Call(octo, json.RawMessage(`{"repo":"acme/app","pr":42,"agent":"laptop"}`))
	if err != nil {
		t.Fatal(err)
	}
	if fs, _ := st.Follows(context.Background(), 1, time.Now()); len(fs) != 1 || fs[0].PR != 42 || !strings.Contains(out.(map[string]any)["text"].(string), "Following #42") {
		t.Fatalf("follows %+v, answer %v", fs, out)
	}
	app.Notify = nil
	if m := msg(`{"repo":"acme/app","pr":42}`); !strings.Contains(m, "off on this server") {
		t.Fatalf("off: %s", m)
	}
}

func TestAPINotificationsWorkerKey(t *testing.T) {
	t.Parallel()

	srv, app, _, st := notifySite(t)
	now := time.Now()
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	tok, cl, _ := app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleBuilder, "octo", 1, now)
	app.Issued.Add(cl, now)
	_, _ = st.AddItems(context.Background(), []notify.Item{{Person: 1, Repo: "acme/app", Kind: notify.KindMainRed, Text: "a", Key: "1", At: now}})
	call := func(path string) (int, string) {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, b := call("/api/v1/notifications"); code != http.StatusOK || !strings.Contains(b, `"text": "a"`) {
		t.Fatalf("access key: %d %s", code, b)
	}
	if code, _ := call("/api/v1/repos/acme/app/agent-plan"); code != http.StatusForbidden {
		t.Fatalf("access key on another endpoint: %d, want 403", code)
	}
}

func TestFollowedPullLinksToItsPage(t *testing.T) {
	t.Parallel()

	srv, _, c, _ := notifySite(t)
	if code, _ := pressFollow(t, c, srv.URL, "follow", "42"); code != http.StatusSeeOther {
		t.Fatalf("follow: %d", code)
	}
	_, b := get(t, c, srv.URL+"/notifications")
	if !strings.Contains(b, `<a href="/r/acme/app/pr/42">Pull request #42 in acme/app</a>`) {
		t.Fatalf("no link to the followed pull request's page:\n%s", b)
	}
}
