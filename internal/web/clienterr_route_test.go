package web

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
)

type recLog struct {
	mu   sync.Mutex
	logs []string
}

func (h *recLog) Enabled(context.Context, slog.Level) bool { return true }
func (h *recLog) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *recLog) WithGroup(string) slog.Handler            { return h }
func (h *recLog) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder
	b.WriteString(r.Level.String() + " " + r.Message)
	r.Attrs(func(a slog.Attr) bool { b.WriteString(" " + a.Key + "=" + a.Value.String()); return true })
	h.mu.Lock()
	h.logs = append(h.logs, b.String())
	h.mu.Unlock()
	return nil
}
func (h *recLog) all() string { h.mu.Lock(); defer h.mu.Unlock(); return strings.Join(h.logs, "\n") }

func postClientError(t *testing.T, base, body string, hdr map[string]string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", base+"/client-error", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	io.Copy(io.Discard, res.Body)
	return res.StatusCode
}

func TestClientErrorLogsOnlyTheFacts(t *testing.T) {
	t.Parallel()
	rec := &recLog{}
	w := newWebTest(t, func(b *webTestBuild) { b.tune = append(b.tune, func(s *Server) { s.Log = slog.New(rec) }) })
	hdr := map[string]string{"Referer": w.Srv.URL + "/r/octo/secretrepo/today?token=abc"}
	// The message, the address and the stack are sent too: none is logged.
	body := `{"script":"app.js","line":12,"type":"TypeError","message":"SECRETMSG","stack":"SECRETSTACK","url":"/r/octo/secretrepo"}`
	if c := postClientError(t, w.Srv.URL, body, hdr); c != http.StatusNoContent {
		t.Fatalf("status %d", c)
	}
	got := rec.all()
	if !strings.Contains(got, "ERROR error in the browser script=app.js line=12 type=TypeError route=GET /r/{owner}/{name}/today") {
		t.Fatalf("log: %q", got)
	}
	for _, bad := range []string{"SECRET", "secretrepo", "token", "abc"} {
		if strings.Contains(got, bad) {
			t.Errorf("log holds %q: %q", bad, got)
		}
	}
}

func TestClientErrorRefusesWhatIsNotOurs(t *testing.T) {
	t.Parallel()
	rec := &recLog{}
	w := newWebTest(t, func(b *webTestBuild) { b.tune = append(b.tune, func(s *Server) { s.Log = slog.New(rec) }) })
	for name, c := range map[string]struct {
		body string
		hdr  map[string]string
	}{
		"extension":    {`{"script":"chrome-extension://x/c.js","line":1,"type":"Error"}`, nil},
		"unknown file": {`{"script":"nothere.js","line":1,"type":"Error"}`, nil},
		"bad type":     {`{"script":"app.js","line":1,"type":"Click here"}`, nil},
		"too big":      {`{"script":"app.js","line":1,"type":"Error","m":"` + strings.Repeat("a", 2000) + `"}`, nil},
		"other site":   {`{"script":"app.js","line":1,"type":"Error"}`, map[string]string{"Origin": "https://evil.example"}},
	} {
		postClientError(t, w.Srv.URL, c.body, c.hdr)
		if got := rec.all(); strings.Contains(got, "browser") {
			t.Fatalf("%s: logged %q", name, got)
		}
	}
}

func TestClientErrorLimits(t *testing.T) {
	t.Parallel()
	rec := &recLog{}
	w := newWebTest(t, func(b *webTestBuild) { b.tune = append(b.tune, func(s *Server) { s.Log = slog.New(rec) }) })
	for i := 0; i < 15; i++ {
		postClientError(t, w.Srv.URL, `{"script":"app.js","line":3,"type":"Error"}`, nil)
	}
	if n := bytes.Count([]byte(rec.all()), []byte("error in the browser")); n != 10 {
		t.Fatalf("%d logged, want 10", n)
	}
}
