package web

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/integration/secret"
	signature "github.com/mergepace/mergepace/internal/integration/sign"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/testdb"
)

// appErrorsDB is the task webhook's store, which also keeps errors, on a
// test database (cmd/mergepace's taskHooksDB does the same).
type appErrorsDB struct{ *store.DB }

func (d appErrorsDB) FirstRequest(ctx context.Context, key, sig string, at, expired time.Time) (bool, error) {
	return d.FirstAppErrorRequest(ctx, key, sig, at, expired)
}

func (d appErrorsDB) ForgetRequest(ctx context.Context, key, sig string) error {
	return d.ForgetAppErrorRequest(ctx, key, sig)
}

func (d appErrorsDB) SaveErrors(ctx context.Context, repo string, reports []apperrors.Report, now time.Time) (int, int, error) {
	return d.SaveAppErrors(ctx, repo, reports, now)
}

// appErrorsTest is a server with a database, a sealing key, a fixed clock
// and acme/app connected to the signed error webhook.
type appErrorsTest struct {
	srv    string
	db     *store.DB
	url    string // the database's
	secret string
	now    time.Time
	log    *lockedBuffer
}

func appErrorsServer(t *testing.T) *appErrorsTest {
	t.Helper()
	ctx := context.Background()
	h := &appErrorsTest{now: time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC), log: &lockedBuffer{}, secret: strings.Repeat("ab", 32)}
	h.url = testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	db, err := store.Open(ctx, h.url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	h.db = db
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]string{apperrors.SecretKey: h.secret})
	if err := db.AddConnection(ctx, store.Connection{ID: "c-errors1", Level: "repo", LevelID: "acme/app", Integration: apperrors.WebhookName,
		Repo: "acme/app", Audience: store.ConnectionAudienceAdmins, SealedSecret: sealer.Seal("c-errors1", string(b)),
		AddedBy: "octo", At: h.now, ChangedBy: "octo", Changed: h.now}); err != nil {
		t.Fatal(err)
	}
	w := newWebTest(t, withServer(func(s *Server) {
		s.Launch.Sealer = sealer
		s.Connections = db
		s.TaskHooks = appErrorsDB{db}
		s.Now = func() time.Time { return h.now }
		s.Log = slog.New(slog.NewTextHandler(h.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}))
	h.srv = w.Srv.URL
	return h
}

// send posts body to tool's address for repo with the signature headers
// (left out when empty).
func (h *appErrorsTest) send(t *testing.T, tool, repo, body, sig, ts string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, h.srv+"/api/v1/errors/"+tool+"/"+repo, strings.NewReader(body))
	if sig != "" {
		req.Header.Set(apperrors.SigHeader, sig)
	}
	if ts != "" {
		req.Header.Set(apperrors.TimeHeader, ts)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out bytes.Buffer
	_, _ = out.ReadFrom(resp.Body)
	return resp.StatusCode, out.String()
}

// signed posts body to acme/app's address, signed with key at at.
func (h *appErrorsTest) signed(t *testing.T, key, body string, at time.Time) (int, string) {
	t.Helper()
	sig, ts := signature.SignAt([]byte(key), []byte(body), at)
	return h.send(t, apperrors.WebhookName, "acme/app", body, sig, ts)
}

// everything is every row of every table in the database, as text.
func (h *appErrorsTest) everything(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.Connect(ctx, h.url)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	rows, err := c.Query(ctx, `SELECT table_name::text FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, table := range tables {
		var text *string
		if err := c.QueryRow(ctx, `SELECT string_agg(t::text, ' ') FROM `+pgx.Identifier{table}.Sanitize()+` t`).Scan(&text); err != nil {
			t.Fatal(err)
		}
		if text != nil {
			all.WriteString(*text + "\n")
		}
	}
	return all.String()
}

// #569: a signed error is counted under its kind; repeats add to it, the
// same request sent again counts once. What the tool sends about people
// and requests is dropped before anything is saved or logged, and the
// text is saved but never logged.
func TestAppErrorsHookCounts(t *testing.T) {
	t.Parallel()
	h := appErrorsServer(t)
	body := `{"type":"TypeError","file":"app/cart.js:41","function":"total","text":"cart text-marker-9q","version":"1.2.0","count":2,
		"user":{"email":"user-marker-1q@example.com","id":"user-id-marker-2q"},
		"cookies":{"session":"cookie-marker-3q"},
		"headers":{"Authorization":"header-marker-4q"},
		"request":{"body":"body-marker-5q","url":"https://shop.example/?q=query-marker-6q"},
		"variables":{"card":"variable-marker-7q"},
		"extra":{"vars":{"password":"variable-marker-8q"}}}`
	code, out := h.signed(t, h.secret, body, h.now)
	var a apperrors.Answer
	if code != http.StatusOK || json.Unmarshal([]byte(out), &a) != nil || a.Status != "counted" || a.Counted != 1 {
		t.Fatalf("first: %d %s", code, out)
	}
	if code, out := h.signed(t, h.secret, body, h.now.Add(time.Second)); code != http.StatusOK {
		t.Fatalf("a repeat: %d %s", code, out)
	}
	// The same signed request again (a tool that got no answer): counted
	// already.
	sig, ts := signature.SignAt([]byte(h.secret), []byte(body), h.now.Add(2*time.Second))
	for i := range 2 {
		code, out := h.send(t, apperrors.WebhookName, "acme/app", body, sig, ts)
		if code != http.StatusOK || (i == 1) != strings.Contains(out, "already_counted") {
			t.Fatalf("sent twice, try %d: %d %s", i, code, out)
		}
	}
	kinds, err := h.db.AppErrorKinds(context.Background(), "acme/app", 10)
	if err != nil || len(kinds) != 1 || kinds[0].Seen != 6 || kinds[0].File != "app/cart.js:41" || kinds[0].Text != "cart text-marker-9q" {
		t.Fatalf("kinds: %v %+v", err, kinds)
	}
	db, log := h.everything(t), h.log.String()
	for i := 1; i <= 8; i++ {
		marker := "marker-" + strconv.Itoa(i) + "q"
		if strings.Contains(db, marker) {
			t.Errorf("the database holds %s", marker)
		}
		if strings.Contains(log, marker) {
			t.Errorf("the log holds %s", marker)
		}
	}
	if !strings.Contains(db, "text-marker-9q") || strings.Contains(log, "text-marker-9q") || strings.Contains(log, h.secret) {
		t.Errorf("the text is saved and never logged, nor the secret: log %q", log)
	}
}

// #569: the signature is checked before the body is read as JSON; a wrong
// signature, a repository that isn't connected and a tool Mergepace
// doesn't know get the same answer, and each counts against the sender's
// address; a body over 64 KB is refused.
func TestAppErrorsHookRefusals(t *testing.T) {
	t.Parallel()
	h := appErrorsServer(t)
	ts := strconv.FormatInt(h.now.Unix(), 10)
	// Not JSON at all, signed wrongly: the signature answers, not the JSON.
	wrongCode, wrong := h.send(t, apperrors.WebhookName, "acme/app", `not json`, "sha256="+strings.Repeat("0", 64), ts)
	if wrongCode != http.StatusUnauthorized || strings.Contains(strings.ToLower(wrong), "json") {
		t.Fatalf("a wrong signature: %d %s", wrongCode, wrong)
	}
	// Signed with another secret, for a repository that isn't connected,
	// and for a tool that isn't one: the same answer.
	otherSig, otherTS := signature.SignAt([]byte("another secret"), []byte(`{"type":"E"}`), h.now)
	rightSig, rightTS := signature.SignAt([]byte(h.secret), []byte(`{"type":"E"}`), h.now)
	for name, try := range map[string][4]string{
		"another secret":    {apperrors.WebhookName, "acme/app", otherSig, otherTS},
		"not connected":     {apperrors.WebhookName, "acme/none", rightSig, rightTS},
		"not a tool":        {"nothing", "acme/app", rightSig, rightTS},
		"signed too early":  {apperrors.WebhookName, "acme/app", rightSig, strconv.FormatInt(h.now.Add(-time.Hour).Unix(), 10)},
		"not a repository":  {apperrors.WebhookName, "acme/a%21b", rightSig, rightTS},
		"another signature": {apperrors.WebhookName, "acme/app", "sha256=" + strings.Repeat("f", 64), rightTS},
	} {
		code, out := h.send(t, try[0], try[1], `{"type":"E"}`, try[2], try[3])
		if code != wrongCode || out != wrong {
			t.Errorf("%s: %d %s; want %d %s", name, code, out, wrongCode, wrong)
		}
	}
	// Signed rightly but not the format: now the JSON answers.
	if code, out := h.signed(t, h.secret, `not json`, h.now); code != http.StatusBadRequest || !strings.Contains(out, "JSON") {
		t.Fatalf("signed, not JSON: %d %s", code, out)
	}
	if code, out := h.signed(t, h.secret, `{"text":"no type"}`, h.now); code != http.StatusBadRequest || !strings.Contains(out, `\"type\"`) {
		t.Fatalf("no type: %d %s", code, out)
	}
	big := `{"type":"E","text":"` + strings.Repeat("x", apperrors.MaxBody) + `"}`
	if code, out := h.signed(t, h.secret, big, h.now); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("over 64 KB: %d %s", code, out)
	}
	if kinds, _ := h.db.AppErrorKinds(context.Background(), "acme/app", 10); len(kinds) != 0 {
		t.Fatalf("refused requests saved %+v", kinds)
	}
	// Bad signatures count against the address: past the limit it is
	// refused, even with the right signature.
	code := 0
	for range rateFails + 1 {
		code, _ = h.send(t, apperrors.WebhookName, "acme/app", `{"type":"E"}`, otherSig, otherTS)
	}
	if code != http.StatusTooManyRequests {
		t.Fatalf("past the limit: %d", code)
	}
	if code, out := h.signed(t, h.secret, `{"type":"E"}`, h.now); code != http.StatusTooManyRequests {
		t.Fatalf("right signature from a blocked address: %d %s", code, out)
	}
}

// #569: errors from another environment than production aren't counted,
// and say so; those from production, or from none, are.
func TestAppErrorsHookProduction(t *testing.T) {
	t.Parallel()
	h := appErrorsServer(t)
	code, out := h.signed(t, h.secret, `[{"type":"A","environment":"staging"},{"type":"B","environment":"Production"},{"type":"C"}]`, h.now)
	var a apperrors.Answer
	if code != http.StatusOK || json.Unmarshal([]byte(out), &a) != nil || a.Counted != 2 || a.NotCounted != 1 || !strings.Contains(a.Message, "production") {
		t.Fatalf("answer: %d %s", code, out)
	}
	kinds, err := h.db.AppErrorKinds(context.Background(), "acme/app", 10)
	if err != nil || len(kinds) != 2 {
		t.Fatalf("kinds: %v %+v", err, kinds)
	}
}
