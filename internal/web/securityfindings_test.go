package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/store"
)

// findingsMem keeps security findings in memory, as store.DB would; err
// makes every save fail.
type findingsMem struct {
	mu   sync.Mutex
	rows []store.SecurityFinding
	err  error
}

func (m *findingsMem) SaveSecurityFinding(_ context.Context, f store.SecurityFinding) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.rows = append(m.rows, f)
	return nil
}

func (m *findingsMem) SecurityFindings(_ context.Context, repo string) ([]store.SecurityFinding, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return nil, m.err
	}
	var out []store.SecurityFinding
	for i := len(m.rows) - 1; i >= 0; i-- { // newest first
		if strings.EqualFold(m.rows[i].Repo, repo) {
			out = append(out, m.rows[i])
		}
	}
	return out, nil
}

func (m *findingsMem) CountSecurityFindings(ctx context.Context, repo string) (int, error) {
	list, err := m.SecurityFindings(ctx, repo)
	return len(list), err
}

func (m *findingsMem) DismissSecurityFinding(_ context.Context, repo, id string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return "", false, m.err
	}
	for i, f := range m.rows {
		if f.ID == id && strings.EqualFold(f.Repo, repo) {
			m.rows = append(m.rows[:i], m.rows[i+1:]...)
			return f.Severity, true, nil
		}
	}
	return "", false, nil
}

func (m *findingsMem) all() []store.SecurityFinding {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]store.SecurityFinding(nil), m.rows...)
}

// The text of the finding the tests send: none of it may show up anywhere
// but sealed.
const (
	findingTitle   = "Webhook secret printed"
	findingDetails = "hook.go prints the webhook secret on a bad signature: zebra-quartz-41."
)

// securityApp is startInfoApp with findings kept in memory, a sealer, the
// log captured, and these starts in acme/app: a security start
// (s-00000000e1) octo took with start_info, one nobody took (e2), one that
// ended (e3), and a planner start octo took (9a).
func securityApp(t *testing.T) (string, *Server, *findingsMem, *syncBuffer) {
	t.Helper()
	site, app, db, _ := startInfoApp(t)
	now := time.Now()
	db.starts = append(db.starts,
		launcher.Start{ID: "s-00000000e1", Repo: "acme/app", Role: launcher.RoleSecurity, Rule: "security", At: now.Add(-time.Minute), Result: launcher.ResultPending, BoundTo: lease.AccountHolder(1)},
		launcher.Start{ID: "s-00000000e2", Repo: "acme/app", Role: launcher.RoleSecurity, Rule: "security", At: now.Add(-time.Minute), Result: launcher.ResultPending},
		launcher.Start{ID: "s-00000000e3", Repo: "acme/app", Role: launcher.RoleSecurity, Rule: "security", At: now.Add(-launcher.StartInfoWindow - time.Minute), Result: launcher.ResultSent, BoundTo: lease.AccountHolder(1)},
		launcher.Start{ID: "s-000000009a", Repo: "acme/app", Role: launcher.RolePlanner, Rule: "planner", At: now.Add(-time.Minute), Result: launcher.ResultPending, BoundTo: lease.AccountHolder(1)},
	)
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	app.Launch.Sealer = sealer
	logs := &syncBuffer{}
	app.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	mem := &findingsMem{}
	app.SecurityFindings = mem
	return site.URL, app, mem, logs
}

// syncBuffer is a bytes.Buffer safe for the server's goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// noFindingText fails when out holds any of the finding's text.
func noFindingText(t *testing.T, where, out string) {
	t.Helper()
	for _, text := range []string{findingTitle, findingDetails, "zebra-quartz"} {
		if strings.Contains(out, text) {
			t.Errorf("%s holds the finding's text %q: %s", where, text, out)
		}
	}
}

func findingBody(extra string) string {
	b, _ := json.Marshal(map[string]any{"title": findingTitle, "severity": "high", "files": []string{"web/hook.go", "web/hook.go"}, "details": findingDetails})
	if extra == "" {
		return string(b)
	}
	return strings.TrimSuffix(string(b), "}") + "," + extra + "}"
}

// #5351: only a security reviewer's start key of the repository sends a
// finding, through the API and through /mcp; another role's start key, a
// worker key, an access key, no key, another repository or another start's
// ID is refused with who can, and keeps nothing. A kept finding's title
// and details are sealed and open only as that finding's; its event holds
// the repository and severity only; the answer says only "Saved", and the
// text is in no answer, log or event.
func TestSecurityFindingWithKeys(t *testing.T) {
	t.Parallel()
	site, app, mem, logs := securityApp(t)
	security := startKeyFor(t, app, agenttoken.RoleSecurity, "s-00000000e1")
	planner := startKeyFor(t, app, agenttoken.RolePlanner, "s-000000009a")
	builder := startKeyFor(t, app, agenttoken.RoleBuilder, "s-00000000b1")
	worker, wc, err := app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleSecurity, "octo", 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(wc, time.Now())
	access, kc, err := app.Tokens.Make("acme/app", "octo", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(kc, time.Now())
	addr := site + "/api/v1/security-findings"

	for name, c := range map[string]struct {
		key, body string
		code      int
		want      string
	}{
		"planner start key":   {planner, findingBody(""), http.StatusForbidden, "This is a planner's start key. Only a security reviewer run"},
		"builder start key":   {builder, findingBody(""), http.StatusForbidden, "This is a builder's start key. Only a security reviewer run"},
		"worker key":          {worker, findingBody(""), http.StatusForbidden, ""},
		"access key":          {access, findingBody(""), http.StatusForbidden, "isn't a security reviewer run's start key"},
		"no key":              {"", findingBody(""), http.StatusUnauthorized, ""},
		"another repository":  {security, findingBody(`"repo":"acme/other"`), http.StatusForbidden, "works only on acme/app"},
		"another start's ID":  {security, findingBody(`"start_id":"s-00000000e2"`), http.StatusForbidden, `"start_id" isn't this start key's start`},
		"an unknown field":    {security, findingBody(`"secret_note":"x"`), http.StatusBadRequest, ""},
		"not a JSON object":   {security, findingDetails, http.StatusBadRequest, "Send the finding as a JSON object"},
		"a severity unknown":  {security, strings.Replace(findingBody(""), `"high"`, `"urgent"`, 1), http.StatusUnprocessableEntity, "low, medium, high or critical"},
		"details too long":    {security, `{"title":"t","severity":"low","details":"` + strings.Repeat("é", store.SecurityFindingDetailsMax+1) + `"}`, http.StatusUnprocessableEntity, "at most 10,000 characters"},
		"no title":            {security, `{"severity":"low","details":"` + findingDetails + `"}`, http.StatusUnprocessableEntity, `"title"`},
		"a body past 64 KB":   {security, `{"title":"t","severity":"low","details":"` + strings.Repeat("a", securityFindingBodyMax) + `"}`, http.StatusRequestEntityTooLarge, "at most 64 KB"},
		"a file with a break": {security, `{"title":"t","severity":"low","files":["a\nb"]}`, http.StatusUnprocessableEntity, `Each of "files"`},
	} {
		code, out := sendJSON(t, http.MethodPost, addr, c.key, c.body)
		if code != c.code || !strings.Contains(asString(out["error"]), c.want) {
			t.Errorf("%s: %d %v, want %d %q", name, code, out, c.code, c.want)
		}
		b, _ := json.Marshal(out)
		noFindingText(t, name+"'s answer", string(b))
	}
	for name, key := range map[string]string{"planner start key": planner, "access key": access} {
		_, isErr, text := keyTool(t, site, key, "security_finding", map[string]any{"title": findingTitle, "severity": "high", "details": findingDetails})
		if !isErr || !strings.Contains(text, msgSecurityWho) {
			t.Errorf("%s on /mcp: %v %s, want %q", name, isErr, text, msgSecurityWho)
		}
		noFindingText(t, name+"'s answer on /mcp", text)
	}
	if n := len(mem.all()); n != 0 {
		t.Fatalf("refused findings kept %d rows", n)
	}

	// The security reviewer's start key: the API, then /mcp.
	code, out := sendJSON(t, http.MethodPost, addr, security, findingBody(`"start_id":"s-00000000e1"`))
	if code != http.StatusCreated || len(out) != 1 || out["status"] != "Saved" {
		t.Fatalf("security start key: %d %v", code, out)
	}
	sc, isErr, text := keyTool(t, site, security, "security_finding", map[string]any{"title": findingTitle, "severity": "critical", "details": findingDetails})
	if isErr || len(sc) != 1 || sc["status"] != "Saved" {
		t.Fatalf("security start key on /mcp: %v %s", sc, text)
	}
	noFindingText(t, "the answer on /mcp", text)

	rows := mem.all()
	if len(rows) != 2 {
		t.Fatalf("kept %d findings, want 2", len(rows))
	}
	f := rows[0]
	if f.Repo != "acme/app" || f.Severity != "high" || f.StartID != "s-00000000e1" || f.ID == "" || f.ID == rows[1].ID ||
		len(f.Files) != 1 || f.Files[0] != "web/hook.go" || rows[1].Severity != "critical" {
		t.Fatalf("kept %+v and %+v", f, rows[1])
	}
	for _, sealed := range [][]byte{f.SealedTitle, f.SealedDetails} {
		noFindingText(t, "the stored row", string(sealed))
		if err := secret.CheckSealed(sealed); err != nil {
			t.Errorf("a field isn't sealed: %v", err)
		}
	}
	if title, err := app.Launch.Sealer.Open(store.SecurityFindingSealID(f.ID, "title"), f.SealedTitle); err != nil || title != findingTitle {
		t.Errorf("title opens as %q, %v", title, err)
	}
	if details, err := app.Launch.Sealer.Open(store.SecurityFindingSealID(f.ID, "details"), f.SealedDetails); err != nil || details != findingDetails {
		t.Errorf("details open as %q, %v", details, err)
	}
	if _, err := app.Launch.Sealer.Open(store.SecurityFindingSealID(rows[1].ID, "details"), f.SealedDetails); err == nil {
		t.Error("one finding's details open as another's")
	}

	var kinds []events.Event
	for _, e := range app.Events.Recent("acme/app", 100) {
		b, _ := json.Marshal(e)
		noFindingText(t, "an event", string(b))
		if e.Kind == events.SecurityFinding {
			kinds = append(kinds, e)
		}
	}
	if len(kinds) != 2 || kinds[0].Detail+kinds[1].Detail != "highcritical" && kinds[0].Detail+kinds[1].Detail != "criticalhigh" {
		t.Errorf("security_finding events: %+v", kinds)
	}
	noFindingText(t, "the log", logs.String())
}

// #5351: through the connector, only the security run that took its start
// with start_info sends a finding, while the start is open, for that
// start's repository; another role's start, a start nobody took, one that
// ended, another repository or no start ID is refused, and keeps nothing.
// A save that fails, or a server without a database or a sealer, keeps
// nothing and says so, with no text in the answer or the log.
func TestSecurityFindingThroughTheConnector(t *testing.T) {
	t.Parallel()
	_, app, mem, logs := securityApp(t)
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	send := mcpTool(t, app, "security_finding")
	args := func(start, extra string) string {
		return findingBody(`"start_id":"` + start + `"` + extra)
	}
	for name, c := range map[string]struct{ args, want string }{
		"no start ID":        {findingBody(""), msgSecurityWho},
		"a planner start":    {args("s-000000009a", ""), "This run was started as a planner (start s-000000009a). " + msgSecurityWho},
		"a start not taken":  {args("s-00000000e2", ""), "Only the run that took this start with start_info can send its findings"},
		"a start that ended": {args("s-00000000e3", ""), "This start has ended"},
		"an unknown start":   {args("s-00000000ff", ""), "No start with that ID"},
		"another repository": {args("s-00000000e1", `,"repo":"acme/other"`), "No start with that ID"},
		"details too long":   {`{"start_id":"s-00000000e1","title":"t","severity":"low","details":"` + strings.Repeat("a", store.SecurityFindingDetailsMax+1) + `"}`, "at most 10,000 characters"},
		"a body past 64 KB":  {`{"start_id":"s-00000000e1","title":"t","severity":"low","details":"` + strings.Repeat("a", securityFindingBodyMax) + `"}`, "at most 64 KB"},
		"not a JSON object":  {`"` + findingDetails + `"`, "Send the finding as a JSON object"},
	} {
		_, err := send(octo, c.args)
		if !strings.Contains(userErr(err), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
		noFindingText(t, name+"'s answer", userErr(err))
	}
	if n := len(mem.all()); n != 0 {
		t.Fatalf("refused findings kept %d rows", n)
	}

	out, err := send(octo, args("s-00000000e1", ""))
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(out); string(b) != `{"status":"Saved"}` {
		t.Fatalf("answer: %s, want only Saved", b)
	}
	if rows := mem.all(); len(rows) != 1 || rows[0].Repo != "acme/app" || rows[0].StartID != "s-00000000e1" {
		t.Fatalf("kept %+v", rows)
	}

	// A save that fails keeps nothing and logs no text.
	mem.err = errors.New("database down")
	if _, err := send(octo, args("s-00000000e1", "")); userErr(err) != msgSecuritySaveFailed {
		t.Errorf("a failed save: %v, want %q", err, msgSecuritySaveFailed)
	}
	if !strings.Contains(logs.String(), "security_finding: saving a finding") {
		t.Errorf("the failed save isn't logged: %s", logs.String())
	}
	noFindingText(t, "the log", logs.String())

	// Without a database or a sealer, nothing is kept (fail closed).
	mem.err = nil
	app.Launch.Sealer = nil
	if _, err := send(octo, args("s-00000000e1", "")); userErr(err) != msgSecurityOff {
		t.Errorf("without a sealer: %v", err)
	}
	app.SecurityFindings = nil
	if _, err := send(octo, args("s-00000000e1", "")); userErr(err) != msgSecurityOff {
		t.Errorf("without a database: %v", err)
	}
	if n := len(mem.all()); n != 1 {
		t.Errorf("kept %d findings, want 1", n)
	}
}
