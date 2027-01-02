package web

import (
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// A question shows its own words and a box, "Send and let it go on", beside
// its buttons; a typed answer is recorded and posted as the person, any
// words, and an empty or too long one isn't.
func TestQuestionHasAReplyBox(t *testing.T) {
	t.Parallel()
	srv, app, c, fake, _, host := answerSite(t, "write", optionsLine)
	page := needsYou(t, c, srv)
	for _, want := range []string{"Send and let it go on", `name="reply"`, "which way?"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q:\n%s", want, page)
		}
	}
	post := func(reply string) (int, string) {
		form := url.Values{"ref": {"#448"}, "reply": {reply}}
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app"+answerPath, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		req.Header.Set("HX-Request", "true")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var b strings.Builder
		buf := make([]byte, 4096)
		for n, _ := resp.Body.Read(buf); n > 0; n, _ = resp.Body.Read(buf) {
			b.Write(buf[:n])
		}
		return resp.StatusCode, html.UnescapeString(b.String())
	}
	app.Now = func() time.Time { return time.Date(2026, 12, 22, 23, 30, 0, 0, time.UTC) }
	if _, body := post(strings.Repeat("x", replyMax+1)); !strings.Contains(body, "longer than") || fake.count() != 0 {
		t.Fatalf("too long: %q, %d recorded", body, fake.count())
	}
	if code, body := post("neither: use the third way"); code != http.StatusOK {
		t.Fatalf("typed answer: %d %q", code, body)
	}
	if fake.count() != 1 || fake.rows[0].Text != "neither: use the third way" {
		t.Fatalf("recorded %+v", fake.rows)
	}
	if got := host.took(); len(got) != 1 || got[0] != "acme/app|448|Answer (owner, 2026-12-22): neither: use the third way|needs-answer|octo|token" {
		t.Fatalf("answer calls: %q", got)
	}
}

// Someone who may not answer gets no box.
func TestReplyBoxOnlyForWriteAccess(t *testing.T) {
	t.Parallel()
	srv, _, c, _, _, _ := answerSite(t, "read", optionsLine)
	if page := needsYou(t, c, srv); strings.Contains(page, "Send and let it go on") {
		t.Fatalf("a reader sees the box:\n%s", page)
	}
}
