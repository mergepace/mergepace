package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/store"
)

// fakeExport is a usage store that also exports, with the store's
// one-export-per-repository lock.
type fakeExport struct {
	*fakeUsage
	mu      sync.Mutex
	busy    map[string]bool
	rows    map[string][][]any // by what; column 1 is the row's time
	hold    chan struct{}      // when set, the first page waits for it
	inPage  chan struct{}
	asked   []string
	periods [][2]time.Time
}

func (f *fakeExport) ExportRows(ctx context.Context, repo, what string, from, to time.Time, page func([][]any) error) error {
	k := strings.ToLower(repo)
	f.mu.Lock()
	f.asked = append(f.asked, what)
	f.periods = append(f.periods, [2]time.Time{from, to})
	if f.busy[k] {
		f.mu.Unlock()
		return store.ErrExportBusy
	}
	f.busy[k] = true
	hold, inPage := f.hold, f.inPage
	f.mu.Unlock()
	defer func() { f.mu.Lock(); delete(f.busy, k); f.mu.Unlock() }()
	var list [][]any
	for _, r := range f.rows[what] {
		if at := r[1].(time.Time); !at.Before(from) && at.Before(to) {
			list = append(list, r)
		}
	}
	if len(list) == 0 {
		return nil
	}
	if inPage != nil {
		inPage <- struct{}{}
	}
	if hold != nil {
		<-hold
	}
	return page(list)
}

func exportServer(t *testing.T) (*Server, string, *fakeExport) {
	t.Helper()
	app, srv := tokenServer(t)
	app.APIToken = sharedToken
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	models := json.RawMessage(`[{"model":"m1","read":10,"cache_read":500},{"model":"m2","written":7}]`)
	f := &fakeExport{fakeUsage: &fakeUsage{ids: map[string]bool{}}, busy: map[string]bool{}, rows: map[string][][]any{
		"events": {
			{int64(1), at, "acme/app", "claim_granted", "builder-1", "#7", int64(0), "", int64(42), "octo", ""},
			{int64(2), at.Add(time.Hour), "acme/app", "pr_opened", "builder-1", "#7", int64(12), "a, \"quoted\" detail", int64(0), "", "Add the thing"},
		},
		"audit": {
			{int64(3), at, "acme/app", "setting_changed", "", "", int64(0), "", int64(42), "octo", ""},
		},
		"usage": {{int64(5), at, "acme/app", "r1", "", "builder-1", "octo", "0a0b", "builder", "#7", int64(0), "final",
			nil, nil, "", int64(10), nil, int64(500), nil, nil, models, json.RawMessage(`[]`), nil, "", false, nil, nil, nil, nil, "", "", nil, at.Add(30 * time.Minute)}},
	}}
	app.Usage = f
	return app, srv.URL + "/api/v1/export", f
}

// get calls the export and, for a 200, gives the file unzipped.
func getExport(t *testing.T, url, token string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, string(b), resp.Header
	}
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("not gzipped: %v", err)
	}
	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	return resp.StatusCode, string(plain), resp.Header
}

func TestExportEventsWithAKeyForTheRepository(t *testing.T) {
	t.Parallel()

	app, u, f := exportServer(t)
	tok, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now()))
	code, body, h := getExport(t, u+"?repo=Acme/App&what=events&from=2026-11-01&to=2026-11-05", tok)
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	if h.Get("Content-Type") != "application/gzip" || !strings.Contains(h.Get("Content-Disposition"), `filename="acme-app-events.jsonl.gz"`) {
		t.Fatalf("headers: %v", h)
	}
	lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("%q", body)
	}
	// The table's fields, in its order, and nothing else.
	if lines[0] != `{"id":1,"at":"2026-11-03T09:00:00Z","repo":"acme/app","kind":"claim_granted","agent":"builder-1","task":"#7","pr":0,"detail":"","maker_id":42,"maker":"octo","title":""}` {
		t.Fatalf("line: %s", lines[0])
	}
	if !strings.HasSuffix(lines[1], `"title":"Add the thing"}`) {
		t.Fatalf("second line has no title: %s", lines[1])
	}
	// A date as "to" includes that whole day.
	if p := f.periods[0]; !p[0].Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)) || !p[1].Equal(time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("period: %v", p)
	}

	// Without a valid key for the repository: nothing.
	other, _, _ := listed(t, app)(app.Tokens.Make("acme/other", "octo", time.Now()))
	if code, body, _ := getExport(t, u+"?repo=acme/app&what=events", other); code != http.StatusForbidden || !strings.Contains(body, "only on acme/other") {
		t.Fatalf("other repository's key: %d %s", code, body)
	}
	if code, _, _ := getExport(t, u+"?repo=acme/app&what=events", "mp_wrong"); code != http.StatusUnauthorized {
		t.Fatalf("no valid key: %d", code)
	}
	if code, _, _ := getExport(t, u+"?repo=acme/app&what=events", ""); code != http.StatusUnauthorized {
		t.Fatalf("no key: %d", code)
	}
	if len(f.asked) != 1 {
		t.Fatalf("the store was asked %d times", len(f.asked))
	}
}

func TestExportUsageAsCSV(t *testing.T) {
	t.Parallel()

	_, u, _ := exportServer(t)
	code, body, h := getExport(t, u+"?repo=acme/app&what=usage&format=csv&from=2026-11-01T00:00:00Z", sharedToken)
	if code != http.StatusOK || !strings.HasSuffix(h.Get("Content-Disposition"), `-usage.csv.gz"`) {
		t.Fatalf("%d %s %v", code, body, h)
	}
	recs, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	if err != nil || len(recs) != 2 {
		t.Fatalf("%v %q", err, body)
	}
	head, row := recs[0], recs[1]
	cell := map[string]string{}
	for i, name := range head {
		if len(row) != len(head) {
			t.Fatalf("%d cells under %d columns", len(row), len(head))
		}
		cell[name] = row[i]
	}
	if head[0] != "id" || head[1] != "received_at" {
		t.Fatalf("header: %v", head)
	}
	// JSON fields flattened, one column per field, for every possible entry.
	for k, want := range map[string]string{"models_1_model": "m1", "models_1_cache_read": "500", "models_1_written": "", "models_2_model": "m2",
		"models_2_written": "7", "models_8_reasoning": "", "plan_4_resets_at": "", "tokens_read": "10", "tokens_written": "", "cost_estimate": "false", "login": "octo",
		"resets_at": "2026-11-03T09:30:00Z"} {
		if got, ok := cell[k]; !ok || got != want {
			t.Errorf("%s = %q (column there: %v), want %q", k, got, ok, want)
		}
	}
	if _, ok := cell["models"]; ok {
		t.Error("models has its own column next to the flattened ones")
	}
}

func TestExportEmptyPeriod(t *testing.T) {
	t.Parallel()

	_, u, _ := exportServer(t)
	code, body, _ := getExport(t, u+"?repo=acme/app&what=events&from=2026-10-01&to=2026-10-02", sharedToken)
	if code != http.StatusOK || body != "" {
		t.Fatalf("jsonl: %d %q", code, body)
	}
	// Only one a minute per person: another key's maker.
	_, u2, _ := exportServer(t)
	code, body, _ = getExport(t, u2+"?repo=acme/app&what=usage&format=csv&from=2026-10-01&to=2026-10-02", sharedToken)
	if code != http.StatusOK || strings.Count(body, "\n") != 1 || !strings.HasPrefix(body, "id,received_at,") {
		t.Fatalf("csv: %d %q", code, body)
	}
}

func TestExportOneAtATime(t *testing.T) {
	t.Parallel()

	app, u, f := exportServer(t)
	f.hold, f.inPage = make(chan struct{}), make(chan struct{}, 1)
	kate, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "kate", time.Now()))
	octo, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now()))
	done := make(chan int)
	go func() {
		code, _, _ := getExport(t, u+"?repo=acme/app&what=events", kate)
		done <- code
	}()
	<-f.inPage // the first export holds the repository's lock
	code, body, h := getExport(t, u+"?repo=acme/app&what=usage", octo)
	if code != http.StatusTooManyRequests || !strings.Contains(body, exportBusyMsg) || h.Get("Retry-After") == "" {
		t.Fatalf("second export at once: %d %s", code, body)
	}
	close(f.hold)
	if code := <-done; code != http.StatusOK {
		t.Fatalf("first export: %d", code)
	}
	f.hold, f.inPage = nil, nil
	// At most one a minute per person, even once the first is done.
	if code, body, _ := getExport(t, u+"?repo=acme/app&what=events", kate); code != http.StatusTooManyRequests || !strings.Contains(body, exportBusyMsg) {
		t.Fatalf("same person within a minute: %d %s", code, body)
	}
	now := time.Now()
	app.Now = func() time.Time { return now.Add(2 * time.Minute) }
	if code, body, _ := getExport(t, u+"?repo=acme/app&what=events&to=2030-01-01", kate); code != http.StatusOK {
		t.Fatalf("a minute later: %d %s", code, body)
	}
}

func TestExportAnswers(t *testing.T) {
	t.Parallel()

	app, u, _ := exportServer(t)
	for q, want := range map[string]struct {
		code int
		msg  string
	}{
		"repo=acme&what=events":                                   {http.StatusUnprocessableEntity, "must be owner/name"},
		"repo=acme/app&what=everything":                           {http.StatusUnprocessableEntity, "must be events, usage or audit"},
		"repo=acme/app&what=pulls":                                {http.StatusNotFound, "Not recorded yet"},
		"repo=acme/app&what=runs":                                 {http.StatusNotFound, "Not recorded yet"},
		"repo=acme/app&what=tasks":                                {http.StatusNotFound, "Not recorded yet"},
		"repo=acme/app&what=daily":                                {http.StatusNotFound, "Not recorded yet"},
		"repo=acme/app&what=events&format=xml":                    {http.StatusUnprocessableEntity, "must be jsonl or csv"},
		"repo=acme/app&what=events&from=yesterday":                {http.StatusUnprocessableEntity, "must be a date (2026-11-01)"},
		"repo=acme/app&what=events&to=2026-13-01":                 {http.StatusUnprocessableEntity, "whole day included"},
		"repo=acme/app&what=events&from=2026-11-05&to=2026-11-01": {http.StatusUnprocessableEntity, `before`},
	} {
		code, body, _ := getExport(t, u+"?"+q, sharedToken)
		if code != want.code || !strings.Contains(body, want.msg) {
			t.Errorf("%s: %d %s", q, code, body)
		}
	}
	req, _ := http.NewRequest(http.MethodPost, u, nil)
	req.Header.Set("Authorization", "Bearer "+sharedToken)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %v %v", err, resp)
	}
	app.Usage = nil
	if code, body, _ := getExport(t, u+"?repo=acme/app&what=events", sharedToken); code != http.StatusServiceUnavailable || !strings.Contains(body, "DATABASE_URL") {
		t.Fatalf("no database: %d %s", code, body)
	}
}

func TestCSVCellQuotesFormulas(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]string{
		"=1+1": "'=1+1", "+1": "'+1", "-1": "'-1", "@x": "'@x",
		"\t=1+1": "'\t=1+1", "\r=1+1": "'\r=1+1", "a\tb": "a\tb",
		"plain": "plain", "": "",
	} {
		if got := csvCell(in); got != want {
			t.Errorf("csvCell(%q) = %q, want %q", in, got, want)
		}
	}
	if got := csvCell(json.Number("-5")); got != "-5" {
		t.Errorf("number changed: %q", got)
	}
	if got := csvCell(int64(-5)); got != "-5" {
		t.Errorf("int changed: %q", got)
	}
}

func TestExportAuditAsCSV(t *testing.T) {
	t.Parallel()

	_, u, _ := exportServer(t)
	code, body, h := getExport(t, u+"?repo=acme/app&what=audit&format=csv", sharedToken)
	if code != http.StatusOK || !strings.HasSuffix(h.Get("Content-Disposition"), `-audit.csv.gz"`) {
		t.Fatalf("%d %s %v", code, body, h)
	}
	recs, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	if err != nil || len(recs) < 1 || recs[0][0] != "id" || recs[0][3] != "kind" {
		t.Fatalf("%v %q", err, body)
	}
	// The fake gives only what the store gives for "audit": the filter itself
	// is tested in internal/store.
	if len(recs) != 2 || recs[1][3] != "setting_changed" {
		t.Fatalf("rows: %q", body)
	}
}

// levelExportSite is newProjectPageSite with the export's address, as
// apiRoutes registers it.
func levelExportSite(t *testing.T) (*levelPageSite, *projectPageLevels) {
	t.Helper()
	o, pl := newProjectPageSite(t)
	o.h.(*http.ServeMux).Handle("GET /api/v1/export", o.app.exportRoute(o.app.auth(apiCaller(o.app.apiExport))))
	return o, pl
}

// levelExportGet downloads target as octo on o's pages and, for a 200,
// gives the file unzipped. The one-a-minute limit starts over first.
func levelExportGet(t *testing.T, o *levelPageSite, target string) (int, string, http.Header) {
	t.Helper()
	l := o.app.exports()
	l.mu.Lock()
	l.last = nil
	l.mu.Unlock()
	r := o.signedIn(httptest.NewRequest(http.MethodGet, target, nil))
	r.Host = "localhost"
	w := httptest.NewRecorder()
	o.h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		return w.Code, w.Body.String(), w.Header()
	}
	zr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatalf("not gzipped: %v", err)
	}
	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	return w.Code, string(plain), w.Header()
}

// csvRecords reads a downloaded CSV.
func csvRecords(t *testing.T, body string) [][]string {
	t.Helper()
	recs, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	if err != nil {
		t.Fatalf("csv: %v\n%s", err, body)
	}
	return recs
}

const orgExport = "/api/v1/export?org=acme&what=audit"

// An organization's changes download as CSV and JSON lines, newest first,
// in a repository's audit columns (repo empty), every entry in full for
// its admins; from and to narrow them; every page of entries is read.
func TestLevelExportOrganization(t *testing.T) {
	t.Parallel()
	o, pl := levelExportSite(t)
	withAudit(o, pl, orgAuditLines()...)
	code, body, h := levelExportGet(t, o, orgExport+"&format=csv")
	if code != http.StatusOK || !strings.Contains(h.Get("Content-Disposition"), `filename="acme-audit.csv.gz"`) {
		t.Fatalf("%d %v\n%s", code, h, body)
	}
	recs := csvRecords(t, body)
	cols, _ := store.ExportColumns("audit")
	if strings.Join(recs[0], ",") != strings.Join(csvHeader(cols), ",") || len(recs) != 5 {
		t.Fatalf("header %v, %d rows; want a repository's audit columns and 4 rows", recs[0], len(recs)-1)
	}
	at := map[string]int{}
	for i, n := range recs[0] {
		at[n] = i
	}
	var ids []string
	for _, rec := range recs[1:] {
		ids = append(ids, rec[at["id"]])
		if rec[at["repo"]] != "" || rec[at["agent"]] != "" || rec[at["pr"]] != "" {
			t.Errorf("a level's row with a repository, agent or pull request: %v", rec)
		}
	}
	if strings.Join(ids, " ") != "4 3 2 1" {
		t.Fatalf("ids %v, want newest first", ids)
	}
	first, last := recs[1], recs[4]
	if first[at["kind"]] != "project deleted" || first[at["maker"]] != "alice" || first[at["maker_id"]] != "7" ||
		first[at["at"]] != "2026-11-20T14:02:00Z" || !strings.Contains(first[at["detail"]], "Keep it quiet") {
		t.Errorf("first row %v", first)
	}
	if last[at["maker"]] != "Mergepace" || last[at["maker_id"]] != "" || !strings.Contains(last[at["detail"]], "acme/secret") {
		t.Errorf("Mergepace's row %v", last)
	}

	code, body, _ = levelExportGet(t, o, orgExport+"&from=2026-11-20T12:00:00Z&to=2026-11-20T14:00:00Z")
	if code != http.StatusOK {
		t.Fatalf("jsonl: %d %s", code, body)
	}
	lines := strings.Split(strings.TrimSpace(body), "\n")
	if len(lines) != 2 {
		t.Fatalf("from and to: %d lines, want 2\n%s", len(lines), body)
	}
	for i, want := range []int64{3, 2} {
		var row map[string]any
		if err := json.Unmarshal([]byte(lines[i]), &row); err != nil || row["id"] != float64(want) || row["repo"] != nil || row["kind"] != "repository moved" {
			t.Errorf("line %d = %v, %v; want entry %d", i, row, err, want)
		}
	}

	var many []store.AuditLine
	for i := range 120 {
		many = append(many, store.AuditLine{AuditEntry: store.AuditEntry{ID: int64(120 - i), At: auditAt.Add(-time.Duration(i) * time.Minute),
			By: store.Who{ID: "7", Login: "alice"}, Level: apiOrg, What: "project made", Summary: fmt.Sprintf("Made project P%d.", i)}})
	}
	withAudit(o, pl, many...)
	if code, body, _ = levelExportGet(t, o, orgExport+"&format=csv"); code != http.StatusOK || len(csvRecords(t, body)) != 121 ||
		!strings.Contains(body, "Made project P119.") {
		t.Fatalf("120 entries: %d, %d rows", code, len(csvRecords(t, body))-1)
	}
}

// A project's changes download with the names of its page's address; a
// member of the organization reads each entry as the fold shows it to
// them: no name of a repository they can't see.
func TestLevelExportProjectAndMember(t *testing.T) {
	t.Parallel()
	o, pl := levelExportSite(t)
	withAudit(o, pl, append(orgAuditLines(), store.AuditLine{AuditEntry: store.AuditEntry{ID: 9, At: auditAt, By: store.Who{ID: "7", Login: "alice"},
		Level: apiProject, What: "project brought back",
		Summary: "Brought back project Mobile app with its settings and locks and its 2 repositories. acme/secret follows it again."}})...)
	o.role(acmeMember, http.StatusOK)
	code, body, h := levelExportGet(t, o, orgExport+"&project="+apiProjectID+"&format=csv")
	if code != http.StatusOK || !strings.Contains(h.Get("Content-Disposition"), `filename="acme-project-`+apiProjectID+`-audit.csv.gz"`) {
		t.Fatalf("project: %d %v\n%s", code, h, body)
	}
	if recs := csvRecords(t, body); len(recs) != 2 || !strings.Contains(body, "Brought back project Mobile app.") || strings.Contains(body, "acme/secret") {
		t.Fatalf("project as a member:\n%s", body)
	}
	_, body, _ = levelExportGet(t, o, orgExport+"&format=csv")
	wantIn(t, "member", body, "Deleted project Mobile app.", "Moved acme/app.", "A repository you can't see was moved.", "Merge rules: locked by organization acme.")
	wantNotIn(t, "member", body, "acme/secret", "Keep it quiet", "900", "Looser:")
}

// Someone who can't open the level's Rules tab gets the answer a level
// that doesn't exist gets; a key can't download a level; events and usage
// still need a repository.
func TestLevelExportRefused(t *testing.T) {
	t.Parallel()
	o, pl := levelExportSite(t)
	withAudit(o, pl, orgAuditLines()...)
	pl.setRepos("acme/secret")
	o.role(acmeMember, http.StatusOK)
	code, hidden, _ := levelExportGet(t, o, orgExport+"&project="+apiProjectID)
	if code != http.StatusNotFound || strings.Contains(hidden, "Moving") {
		t.Fatalf("a project octo can't see: %d %s", code, hidden)
	}
	for _, target := range []string{orgExport + "&project=0190a1b2-0000-7000-8000-00000000000b", "/api/v1/export?org=nobody&what=audit", orgExport + "&project=bad%20id"} {
		if code, body, _ := levelExportGet(t, o, target); code != http.StatusNotFound || body != hidden {
			t.Errorf("%s: %d %s; want the same answer as one octo can't see", target, code, body)
		}
	}
	for _, target := range []string{"/api/v1/export?org=acme&what=events", "/api/v1/export?org=acme&what=usage"} {
		if code, body, _ := levelExportGet(t, o, target); code != http.StatusUnprocessableEntity || !strings.Contains(body, "?repo=") {
			t.Errorf("%s: %d %s; want to be told to name a repository", target, code, body)
		}
	}
	for _, target := range []string{"/api/v1/export?org=acme&repo=acme/app&what=audit", "/api/v1/export?project=" + apiProjectID + "&what=audit", "/api/v1/export?org=&what=audit"} {
		if code, _, _ := levelExportGet(t, o, target); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d, want 422", target, code)
		}
	}

	_, u, _ := exportServer(t)
	if code, body, _ := getExport(t, u+"?org=acme&what=audit", sharedToken); code != http.StatusForbidden || !strings.Contains(body, "only their own repository") {
		t.Errorf("a key: %d %s", code, body)
	}
	if code, _, _ := getExport(t, u+"?org=acme&what=audit", "wrong"); code != http.StatusUnauthorized {
		t.Errorf("a wrong key: %d, want 401", code)
	}
}

// Rules › Everything changed here has the one Download (CSV) link: the
// organization's, and the project's with its ID.
func TestLevelAuditDownloadLink(t *testing.T) {
	t.Parallel()
	o, pl := newProjectPageSite(t)
	withAudit(o, pl, orgAuditLines()...)
	_, page := o.get("/w/acme/rules")
	fold := auditFold(t, page)
	if strings.Count(fold, "Download (CSV)") != 1 || !strings.Contains(fold, `href="/api/v1/export?format=csv&org=acme&what=audit" download>Download (CSV)<`) {
		t.Errorf("organization's link:\n%s", fold)
	}
	_, page = o.get(projectPage)
	if fold = auditFold(t, page); !strings.Contains(fold, `href="/api/v1/export?format=csv&org=acme&project=`+apiProjectID+`&what=audit"`) {
		t.Errorf("project's link:\n%s", fold)
	}
}

// On a server that sells plans, a repository's what=audit by key needs a
// plan that includes the audit log download: refused in plain words
// without it or with no saved plan, "try again" when the plan can't be
// read; events and usage download on every plan.
func TestExportAuditNeedsPlan(t *testing.T) {
	t.Parallel()
	app, u, _ := exportServer(t)
	pl := &switchPlans{plan: plans.Plan{Name: "Small", CompanySignIn: true}, has: true}
	withPlans(pl)(app)
	audit := u + "?repo=acme/app&what=audit&format=csv"
	for _, c := range []struct {
		what string
		has  bool
	}{{"not included", true}, {"no saved plan", false}} {
		pl.set(plans.Plan{Name: "Small", CompanySignIn: true}, c.has, false)
		code, body, _ := getExport(t, audit, sharedToken)
		if code != http.StatusForbidden || !strings.Contains(body, "acme's plan doesn't include the audit log download. An admin of acme can change the plan on Settings › Plan.") ||
			strings.Contains(body, "Small") {
			t.Errorf("%s: %d %s", c.what, code, body)
		}
		for _, what := range []string{"events", "usage"} {
			if code, body, _ := getExport(t, u+"?repo=acme/app&what="+what, sharedToken); code != http.StatusOK {
				t.Errorf("%s: %s = %d %s; want it on every plan", c.what, what, code, body)
			}
			app.exports().mu.Lock()
			app.exports().last = nil
			app.exports().mu.Unlock()
		}
	}
	pl.set(plans.Plan{}, false, true)
	if code, body, h := getExport(t, audit, sharedToken); code != http.StatusServiceUnavailable || h.Get("Retry-After") == "" || !strings.Contains(body, "Try again in a minute") {
		t.Errorf("unread: %d %s", code, body)
	}
	pl.set(plans.Plan{AuditLog: true}, true, false)
	if code, body, _ := getExport(t, audit, sharedToken); code != http.StatusOK || !strings.Contains(body, "setting_changed") {
		t.Errorf("included: %d %s", code, body)
	}
}

// An organization's and a project's download from the pages need it too;
// the answer is the same for both.
func TestLevelExportNeedsPlan(t *testing.T) {
	t.Parallel()
	o, pl := levelExportSite(t)
	withAudit(o, pl, orgAuditLines()...)
	plan := &switchPlans{}
	withPlans(plan)(o.app)
	for _, target := range []string{orgExport, orgExport + "&project=" + apiProjectID} {
		plan.set(plans.Plan{}, true, false)
		if code, body, _ := levelExportGet(t, o, target); code != http.StatusForbidden || !strings.Contains(body, "acme's plan doesn't include the audit log download") {
			t.Errorf("%s not included: %d %s", target, code, body)
		}
		plan.set(plans.Plan{}, false, true)
		if code, body, _ := levelExportGet(t, o, target); code != http.StatusServiceUnavailable || !strings.Contains(body, "Try again in a minute") {
			t.Errorf("%s unread: %d %s", target, code, body)
		}
		plan.set(plans.Plan{AuditLog: true}, true, false)
		if code, body, _ := levelExportGet(t, o, target); code != http.StatusOK {
			t.Errorf("%s included: %d %s", target, code, body)
		}
	}
	// A level the viewer can't open still answers as one that doesn't
	// exist, before the plan is read.
	plan.set(plans.Plan{}, true, false)
	if code, _, _ := levelExportGet(t, o, "/api/v1/export?org=nobody&what=audit"); code != http.StatusNotFound {
		t.Errorf("an unknown organization: %d, want 404", code)
	}
}
