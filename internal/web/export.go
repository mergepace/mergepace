package web

// GET /api/v1/export (#298, docs/design/usage "Download everything"): a
// repository's events or usage reports as one gzipped file of JSON lines
// or CSV, streamed page by page from the database.
//
// Who may: a caller with a valid key for the repository (agent keys,
// whose makers have write access, and the server-wide access key). Usage files
// follow "Who sees usage"; every API caller today has write access, so
// they are always allowed here. On a server that sells plans, what=audit
// needs a plan that includes the audit log download (#719, planIncludes),
// for a repository, a project and an organization alike. Read-only people of public repositories
// come with the Report's download (U16), when sign-in sessions can call it.

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// ExportStore reads an export's rows. *store.DB is one; the server finds
// it on its Usage store (see exportStore).
type ExportStore interface {
	ExportRows(ctx context.Context, repo, what string, from, to time.Time, page func(rows [][]any) error) error
}

const (
	exportBusyMsg = "An export is already running for this repository. Try again in a minute."
	// exportsAtOnce is how many exports one server copy streams at once:
	// each holds a database connection for as long as it runs.
	exportsAtOnce = 2
	// exportPeople caps the people remembered for the one-a-minute limit.
	exportPeople = 10000
	// exportWrite is how long writing one page may take: a client that
	// stops reading lets go of the lock after this.
	exportWrite = 3 * time.Minute
)

// exportLater are exports whose tables aren't written yet (stats_pulls,
// and U8's runs, tasks and daily rollups). Each becomes an ExportColumns
// table when its rows are written.
var exportLater = map[string]bool{"pulls": true, "runs": true, "tasks": true, "daily": true}

// exportLimit holds the one-a-minute limit per person and the exports
// running on this server copy.
type exportLimit struct {
	mu      sync.Mutex
	last    map[string]time.Time
	running int
}

func (s *Server) exports() *exportLimit {
	return &s.exportLimit
}

// start counts one export for who at now. It answers "" and a func to call
// when the export ends, or why it can't start.
func (l *exportLimit) start(who string, now time.Time) (string, func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if t, ok := l.last[who]; ok && now.Sub(t) < time.Minute {
		return exportBusyMsg, nil
	}
	if l.running >= exportsAtOnce {
		return "Too many exports are running on this server. Try again in a minute.", nil
	}
	if l.last == nil || len(l.last) >= exportPeople {
		keep := map[string]time.Time{}
		for k, t := range l.last {
			if now.Sub(t) < time.Minute {
				keep[k] = t
			}
		}
		l.last = keep
		if len(l.last) >= exportPeople {
			return "Too many exports are running on this server. Try again in a minute.", nil
		}
	}
	l.last[who] = now
	l.running++
	var once sync.Once
	return "", func() {
		once.Do(func() {
			l.mu.Lock()
			l.running--
			l.mu.Unlock()
		})
	}
}

// exportStore is the server's export reader, or nil without a database.
func (s *Server) exportStore() ExportStore {
	x, _ := s.Usage.(ExportStore)
	return x
}

// exportWho is who the one-a-minute limit counts: the key's maker, else
// the key itself (the server-wide access key is one).
func exportWho(r *http.Request) string {
	if by := keyOwner(r); by != "" {
		return "login:" + strings.ToLower(by)
	}
	if h := apiHolder(r); h != "" {
		return h
	}
	return "repo:" + strings.ToLower(scope(r))
}

// exportTime reads a from or to value: a date (2026-11-01, UTC) or an RFC
// 3339 time. A date as to includes that whole day.
func exportTime(v string, isTo bool) (time.Time, bool) {
	if t, err := time.Parse(time.DateOnly, v); err == nil {
		if isTo {
			t = t.AddDate(0, 0, 1)
		}
		return t, true
	}
	t, err := time.Parse(time.RFC3339, v)
	return t.UTC(), err == nil
}

func (s *Server) apiExport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	repo := strings.TrimSpace(q.Get("repo"))
	if !validRepo(repo) {
		writeErr(w, http.StatusUnprocessableEntity, `"repo" must be owner/name, for example ?repo=acme/app. For an organization's or a project's changes, use ?org= instead (see the API reference).`)
		return
	}
	if !inScope(w, r, repo) {
		return
	}
	what := q.Get("what")
	cols, ok := store.ExportColumns(what)
	if !ok {
		if exportLater[what] {
			writeErr(w, http.StatusNotFound, "Not recorded yet")
			return
		}
		writeErr(w, http.StatusUnprocessableEntity, `"what" must be events, usage or audit, for example ?what=audit.`)
		return
	}
	// The audit log download needs a plan that includes it (#719); events
	// and usage download on every plan.
	if org := ownerOf(repo); what == "audit" && planRefused(w, org, plans.AuditLog, planIncludes(r.Context(), s.orgCaps(), s.Plans, org, plans.AuditLog)) {
		return
	}
	format, from, to, ok := exportPeriod(w, q, s.Now())
	if !ok {
		return
	}
	x := s.exportStore()
	if x == nil {
		writeErr(w, http.StatusServiceUnavailable, exportNoDBMsg)
		return
	}
	done, ok := s.exportStart(w, exportWho(r))
	if !ok {
		return
	}
	defer done()

	out := &exportWriter{w: w, rc: http.NewResponseController(w), cols: cols, csv: format == "csv",
		name: fmt.Sprintf("%s-%s.%s.gz", strings.ReplaceAll(strings.ToLower(repo), "/", "-"), what, format)}
	s.exportEnd(w, r, out, x.ExportRows(r.Context(), repo, what, from, to, out.page), "repo", repo, "what", what)
}

const exportNoDBMsg = "Exports need a database. Whoever runs this server sets DATABASE_URL."

// exportPeriod reads an export's format, from and to (to defaults to now,
// from to the start of what is kept), or answers why it can't.
func exportPeriod(w http.ResponseWriter, q url.Values, now time.Time) (format string, from, to time.Time, ok bool) {
	format = q.Get("format")
	if format == "" {
		format = "jsonl"
	}
	if format != "jsonl" && format != "csv" {
		writeErr(w, http.StatusUnprocessableEntity, `"format" must be jsonl or csv.`)
		return "", from, to, false
	}
	to = now.UTC()
	if v := q.Get("from"); v != "" {
		if from, ok = exportTime(v, false); !ok {
			writeErr(w, http.StatusUnprocessableEntity, `"from" must be a date (2026-11-01) or a time (2026-11-01T09:00:00Z).`)
			return "", from, to, false
		}
	}
	if v := q.Get("to"); v != "" {
		if to, ok = exportTime(v, true); !ok {
			writeErr(w, http.StatusUnprocessableEntity, `"to" must be a date (2026-11-05, that whole day included) or a time (2026-11-05T18:00:00Z).`)
			return "", from, to, false
		}
	}
	if !from.Before(to) {
		writeErr(w, http.StatusUnprocessableEntity, `"from" must be before "to".`)
		return "", from, to, false
	}
	return format, from, to, true
}

// exportStart counts one export for who, or answers why it can't start.
func (s *Server) exportStart(w http.ResponseWriter, who string) (done func(), ok bool) {
	msg, done := s.exports().start(who, s.Now())
	if done == nil {
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusTooManyRequests, msg)
		return nil, false
	}
	return done, true
}

// exportEnd finishes an export that read with err: the file ends, or the
// answer says why there is none, or (part of it sent) the connection ends
// so the download fails rather than looks whole. log names the export.
func (s *Server) exportEnd(w http.ResponseWriter, r *http.Request, out *exportWriter, err error, log ...any) {
	if err == nil {
		err = out.close()
	}
	switch {
	case err == nil:
	case !out.started && errors.Is(err, store.ErrExportBusy):
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusTooManyRequests, exportBusyMsg)
	case !out.started:
		s.Log.Warn("export", append(log, "err", err)...)
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, "Couldn't read the database. Try again in a minute.")
	default:
		// Part of the file is sent: end the connection without finishing
		// the gzip stream, so the download fails rather than looks whole.
		if r.Context().Err() == nil {
			s.Log.Warn("export stopped", append(log, "err", err)...)
		}
		panic(http.ErrAbortHandler)
	}
}

// exportWriter writes an export's pages as they come.
type exportWriter struct {
	w       http.ResponseWriter
	rc      *http.ResponseController
	cols    []store.ExportColumn
	csv     bool
	name    string
	started bool
	gz      *gzip.Writer
	cw      *csv.Writer
}

// begin sends the headers and, for CSV, the header row.
func (e *exportWriter) begin() error {
	e.started = true
	h := e.w.Header()
	h.Set("Content-Type", "application/gzip")
	h.Set("Content-Disposition", `attachment; filename="`+e.name+`"`)
	h.Set("Cache-Control", "no-store")
	e.w.WriteHeader(http.StatusOK)
	e.gz = gzip.NewWriter(e.w)
	if !e.csv {
		return nil
	}
	e.cw = csv.NewWriter(e.gz)
	return e.cw.Write(csvHeader(e.cols))
}

func (e *exportWriter) page(rows [][]any) error {
	_ = e.rc.SetWriteDeadline(time.Now().Add(exportWrite)) // not every writer has one
	if !e.started {
		if err := e.begin(); err != nil {
			return err
		}
	}
	for _, row := range rows {
		var err error
		if e.csv {
			var rec []string
			if rec, err = csvRow(e.cols, row); err == nil {
				err = e.cw.Write(rec)
			}
		} else {
			var line []byte
			if line, err = jsonLine(e.cols, row); err == nil {
				_, err = e.gz.Write(line)
			}
		}
		if err != nil {
			return err
		}
	}
	if e.csv {
		e.cw.Flush()
		if err := e.cw.Error(); err != nil {
			return err
		}
	}
	if err := e.gz.Flush(); err != nil {
		return err
	}
	return e.rc.Flush()
}

// close ends the file; with no rows at all it is empty (CSV: the header
// row only).
func (e *exportWriter) close() error {
	if !e.started {
		if err := e.begin(); err != nil {
			return err
		}
	}
	if e.cw != nil {
		e.cw.Flush()
		if err := e.cw.Error(); err != nil {
			return err
		}
	}
	return e.gz.Close()
}

// jsonLine is one row as a JSON object, its fields in table order.
func jsonLine(cols []store.ExportColumn, row []any) ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, c := range cols {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(c.Name)
		b.Write(k)
		b.WriteByte(':')
		var v any = row[i]
		if t, ok := v.(time.Time); ok {
			v = t.UTC().Format(time.RFC3339Nano)
		}
		if raw, ok := v.(json.RawMessage); ok {
			if err := json.Compact(&b, raw); err != nil {
				return nil, fmt.Errorf("field %s: %w", c.Name, err)
			}
			continue
		}
		j, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		b.Write(j)
	}
	b.WriteString("}\n")
	return b.Bytes(), nil
}

// csvHeader names one column per field, a JSON list's fields flattened
// ("models_1_read").
func csvHeader(cols []store.ExportColumn) []string {
	var out []string
	for _, c := range cols {
		if c.Each == nil {
			out = append(out, c.Name)
			continue
		}
		for n := 1; n <= c.Max; n++ {
			for _, k := range c.Each {
				out = append(out, c.Name+"_"+strconv.Itoa(n)+"_"+k)
			}
		}
	}
	return out
}

// csvRow is one row's cells, under csvHeader. NULL is an empty cell.
func csvRow(cols []store.ExportColumn, row []any) ([]string, error) {
	var out []string
	for i, c := range cols {
		if c.Each == nil {
			out = append(out, csvCell(row[i]))
			continue
		}
		var list []map[string]any
		if raw, ok := row[i].(json.RawMessage); ok {
			d := json.NewDecoder(bytes.NewReader(raw))
			d.UseNumber()
			if err := d.Decode(&list); err != nil {
				return nil, fmt.Errorf("field %s: %w", c.Name, err)
			}
		}
		if len(list) > c.Max {
			return nil, fmt.Errorf("field %s has %d entries, more than %d", c.Name, len(list), c.Max)
		}
		for n := 0; n < c.Max; n++ {
			for _, k := range c.Each {
				var v any
				if n < len(list) {
					v = list[n][k]
				}
				out = append(out, csvCell(v))
			}
		}
	}
	return out, nil
}

func csvCell(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		// A cell that starts like a formula opens as one in a spreadsheet;
		// a tab or carriage return in front can hide the formula behind it.
		if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
			return "'" + v
		}
		return v
	case json.Number:
		return v.String()
	case int64:
		return strconv.FormatInt(v, 10)
	case bool:
		return strconv.FormatBool(v)
	case time.Time:
		return v.UTC().Format(time.RFC3339Nano)
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

// ---- An organization's or a project's changes (#5242; trust design
// section 6, "Download everything"; docs/design/projects "History and
// audit") ----
//
// ?org=acme&what=audit, or ?org=acme&project=<id> (the names the level
// pages' addresses use, /w/acme/p/<id>), downloads Rules › Everything
// changed here: the level's audit entries of the last store.AuditKeep,
// newest first, in the columns of a repository's what=audit (repo, agent,
// task and pr empty). Only from the pages: whoever may open that level's
// Rules tab, each entry's words as the fold shows them to this viewer
// (auditText: in full for the level's admins, else their first, fixed
// words and no name of a repository the viewer can't read). A level the
// viewer can't open gets the same answer as one that doesn't exist. An
// access key reads only its own repository, so it is refused here,
// whatever level it names.

// Words of a level's download.
const (
	exportLevelMissing = "Mergepace can't find that organization or project among the ones you can open. Open its Rules tab and press Download (CSV) under Everything changed here."
	exportLevelKey     = "Access keys download only their own repository: use ?repo={owner}/{name}. An organization's or a project's changes download from its Rules tab, under Everything changed here."
	exportLevelWhat    = `An organization's or a project's download has its changes only: use what=audit. Events and usage are kept per repository: use ?repo={owner}/{name} for those.`
	exportLevelNames   = `Name one level: ?repo={owner}/{name}, ?org={owner}, or ?org={owner}&project={id} for one of its projects.`
)

// exportRoute serves GET /api/v1/export: a call naming an organization or
// a project (org or project in the query) is a level's download, for
// people on the pages; any other goes to api, the API's key check and
// apiExport.
func (s *Server) exportRoute(api http.Handler) http.Handler {
	key := s.auth(apiCaller(func(w http.ResponseWriter, _ *http.Request) {
		writeErr(w, http.StatusForbidden, exportLevelKey)
	}))
	page := s.ui(s.levelExport)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case !q.Has("org") && !q.Has("project"):
			api.ServeHTTP(w, r)
		case agentCall(r):
			// The key is checked first, so a wrong one is told so.
			key.ServeHTTP(w, r)
		default:
			page.ServeHTTP(w, r.WithContext(integration.WithCaller(r.Context(), "page")))
		}
	})
}

// levelExport is a level's download (see above).
func (s *Server) levelExport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	org, project := strings.TrimSpace(q.Get("org")), strings.TrimSpace(q.Get("project"))
	if q.Has("repo") || len(q["org"]) != 1 || len(q["project"]) > 1 || org == "" || q.Has("project") && project == "" {
		writeErr(w, http.StatusUnprocessableEntity, exportLevelNames)
		return
	}
	what := q.Get("what")
	if what != "audit" {
		if _, ok := store.ExportColumns(what); ok || exportLater[what] {
			writeErr(w, http.StatusUnprocessableEntity, exportLevelWhat)
			return
		}
		writeErr(w, http.StatusUnprocessableEntity, `"what" must be audit here, for example ?org=acme&what=audit.`)
		return
	}
	cols, _ := store.ExportColumns(what)
	format, from, to, ok := exportPeriod(w, q, s.Now())
	if !ok {
		return
	}
	// Who may open the level's Rules tab, as its page asks (renderOrgWith,
	// projectPage, readLevelPageCall).
	ctx := r.Context()
	seen := s.ownerSeen(r, org)
	if seen == "" || project != "" && !projectIDShape(project) {
		writeErr(w, http.StatusNotFound, exportLevelMissing)
		return
	}
	sp := levelSpot{owner: seen, project: project}
	c, _, state, missing := s.readLevelPageCall(ctx, r, sp)
	switch {
	case missing:
		writeErr(w, http.StatusNotFound, exportLevelMissing)
		return
	case state != nil:
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, state.Text)
		return
	}
	if org := c.target.Owner; planRefused(w, org, plans.AuditLog, planIncludes(ctx, s.orgCaps(), s.Plans, org, plans.AuditLog)) {
		return
	}
	db := c.db
	if k, ok := db.(keptChains); ok {
		db = k.LevelsStore
	}
	as, ok := db.(auditStore)
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, exportNoDBMsg)
		return
	}
	admin := s.canEditLevel(ctx, r, c.target, false).OK
	done, ok := s.exportStart(w, s.exportPageWho(r))
	if !ok {
		return
	}
	defer done()

	name := strings.ToLower(c.target.Owner)
	if project != "" {
		name += "-project-" + strings.ToLower(project)
	}
	out := &exportWriter{w: w, rc: http.NewResponseController(w), cols: cols, csv: format == "csv",
		name: fmt.Sprintf("%s-%s.%s.gz", name, what, format)}
	err := s.levelAuditRows(r, as, c.ref, admin, cols, from, to, out.page)
	s.exportEnd(w, r, out, err, "owner", c.target.Owner, "project", project, "what", what)
}

// exportPageWho is who the one-a-minute limit counts for a person on the
// pages: their login (the same as for a key they made), or everyone at
// once without sign-in.
func (s *Server) exportPageWho(r *http.Request) string {
	if s.Auth != nil {
		if u := s.Auth.Current(r); u != nil && u.Login != "" {
			return "login:" + strings.ToLower(u.Login)
		}
	}
	return "pages"
}

// levelAuditRows reads level's audit entries from before to back to from,
// newest first, a page (store.AuditPageMost) at a time, and hands each
// page to page as rows of cols, each entry's words as auditText gives them
// to this viewer.
func (s *Server) levelAuditRows(r *http.Request, as auditStore, level levels.Ref, admin bool, cols []store.ExportColumn, from, to time.Time, page func([][]any) error) error {
	ctx := r.Context()
	cursor := store.AuditCursorBefore(to)
	for {
		list, next, err := as.AuditPage(ctx, level, cursor, store.AuditPageMost)
		if err != nil {
			return err
		}
		rows := make([][]any, 0, len(list))
		end := next == ""
		for _, e := range list {
			if e.At.Before(from) {
				end = true
				break
			}
			if !e.At.Before(to) {
				continue
			}
			text, _ := s.auditText(r, e, admin)
			rows = append(rows, levelAuditRow(cols, e, text))
		}
		if len(rows) > 0 {
			if err := page(rows); err != nil {
				return err
			}
		}
		if end {
			return nil
		}
		cursor = next
	}
}

// levelAuditRow is entry e as a row of cols, with text as its detail. A
// column it has nothing for is empty.
func levelAuditRow(cols []store.ExportColumn, e store.AuditLine, text string) []any {
	vals := map[string]any{"id": e.ID, "at": e.At.UTC(), "kind": e.What, "detail": text, "maker": recentWho(e.By)}
	if id, err := strconv.ParseInt(e.By.ID, 10, 64); err == nil {
		vals["maker_id"] = id
	}
	row := make([]any, len(cols))
	for i, c := range cols {
		row[i] = vals[c.Name]
	}
	return row
}
