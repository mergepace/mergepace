package store

// Download everything (docs/design/usage "Download everything", #298): a
// repository's rows of one table, read in pages on one connection that
// holds the repository's export lock for the whole download.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/usage"
)

// ErrExportBusy is ExportRows' answer when an export of the repository is
// already running, on this server copy or another.
var ErrExportBusy = errors.New("an export is already running for this repository")

// ExportPage is how many rows ExportRows reads at a time.
const ExportPage = 1000

// ExportColumn is one field of an export, as its table holds it.
type ExportColumn struct {
	Name string
	// Each and Max are set for a JSON list of objects (a usage report's
	// models and plan): a CSV gets one column for each of these keys of
	// each of the first Max entries ("models_1_read").
	Each []string
	Max  int
}

// exportCol is an ExportColumn with how it is read.
type exportCol struct {
	ExportColumn
	sql string
	typ byte // i: whole number (or NULL), s: text (or NULL), t: time (or NULL), b: yes/no, j: JSON
}

// exportTable is what one export reads: a table, its time column and its
// columns, in table order.
type exportTable struct {
	table, at string
	cols      []exportCol
	// kinds, when set, keeps only the rows whose kind is one of these.
	kinds func() []string
}

func col(name string, typ byte) exportCol {
	return exportCol{ExportColumn: ExportColumn{Name: name}, sql: name, typ: typ}
}

// eventCols are the events table's export columns: "events" and "audit"
// both give them.
var eventCols = []exportCol{
	col("id", 'i'), col("at", 't'), col("repo", 's'), col("kind", 's'), col("agent", 's'), col("task", 's'),
	col("pr", 'i'), col("detail", 's'), col("maker_id", 'i'), col("maker", 's'), col("title", 's'),
}

var exportTables = map[string]exportTable{
	"events": {table: "events", at: "at", cols: eventCols},
	// The audit log: the events whose kind is one of events.AuditKinds, so a
	// new audit kind is exported with no change here.
	"audit": {table: "events", at: "at", cols: eventCols, kinds: events.AuditKinds},
	"usage": {table: "usage_reports", at: "received_at", cols: []exportCol{
		col("id", 'i'), col("received_at", 't'), col("repo", 's'), col("report_id", 's'), col("start_id", 's'),
		col("agent", 's'), col("login", 's'),
		{ExportColumn: ExportColumn{Name: "run"}, sql: "encode(run, 'hex')", typ: 's'}, // a hash, as hex
		col("role", 's'), col("task", 's'), col("pr", 'i'), col("kind", 's'), col("started_at", 't'),
		col("ended_at", 't'), col("end_reason", 's'), col("tokens_read", 'i'), col("tokens_written", 'i'),
		col("tokens_cache_read", 'i'), col("tokens_cache_write", 'i'), col("tokens_reasoning", 'i'),
		{ExportColumn: ExportColumn{Name: "models", Each: []string{"model", "read", "written", "cache_read", "cache_write", "reasoning"}, Max: usage.MaxModels}, sql: "models::text", typ: 'j'},
		{ExportColumn: ExportColumn{Name: "plan", Each: []string{"window", "used_percent", "resets_at"}, Max: usage.MaxPlan}, sql: "plan::text", typ: 'j'},
		col("cost_micros", 'i'), col("cost_currency", 's'), col("cost_estimate", 'b'), col("steps", 'i'),
		col("findings_high", 'i'), col("findings_medium", 'i'), col("findings_low", 'i'), col("source", 's'),
		col("ignored_by", 's'), col("ignored_at", 't'), col("resets_at", 't'),
	}},
}

// ExportColumns are the fields of export what ("events", "audit" or "usage"), in
// the order ExportRows gives them; ok is false for any other what.
func ExportColumns(what string) (cols []ExportColumn, ok bool) {
	t, ok := exportTables[what]
	if !ok {
		return nil, false
	}
	for _, c := range t.cols {
		cols = append(cols, c.ExportColumn)
	}
	return cols, true
}

// ExportLockKey is repo's export lock (names compare without case).
func ExportLockKey(repo string) int64 {
	h := fnv.New64a()
	h.Write([]byte("mergepace export " + strings.ToLower(repo)))
	return int64(h.Sum64())
}

// ExportRows reads repo's rows of export what ("events", "audit" or "usage") whose
// time (an event's at, a report's received_at) is from from (included) to
// to (excluded), oldest first, ExportPage rows at a time, and hands each
// page to page. Each row has one value per ExportColumns(what) field: nil
// (NULL), int64, string, bool, time.Time (UTC) or json.RawMessage. Paging
// goes on from the last row's time and ID, so memory stays small however
// many rows match, and rows added meanwhile with an older time are left
// out. A period with no rows calls page never.
//
// For the whole read it holds the repository's export lock
// (pg_try_advisory_lock(ExportLockKey(repo))) on the connection it reads
// with, so one export runs at a time per repository across server copies;
// if another holds it, ErrExportBusy. An error from page stops the read
// and is returned as it is.
func (db *DB) ExportRows(ctx context.Context, repo, what string, from, to time.Time, page func(rows [][]any) error) error {
	t, ok := exportTables[what]
	if !ok {
		return fmt.Errorf("no export %q", what)
	}
	conn, err := db.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	key := ExportLockKey(repo)
	var got bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", key).Scan(&got); err != nil {
		conn.Release()
		return err
	}
	if !got {
		conn.Release()
		return ErrExportBusy
	}
	defer func() {
		// Never with ctx: the download may have been cancelled. If the
		// lock can't be given back, the connection is closed, which ends it.
		uctx, cancel := context.WithTimeout(context.Background(), lockTimeout)
		defer cancel()
		if _, err := conn.Exec(uctx, "SELECT pg_advisory_unlock($1)", key); err != nil {
			_ = conn.Hijack().Close(uctx)
			return
		}
		conn.Release()
	}()

	sels := make([]string, len(t.cols))
	for i, c := range t.cols {
		sels[i] = c.sql
	}
	// $6 is the kinds filter: NULL keeps every row.
	var kinds []string
	if t.kinds != nil {
		kinds = t.kinds()
	}
	q := fmt.Sprintf(`SELECT %s FROM %s WHERE lower(repo) = lower($1) AND %[3]s >= $2 AND %[3]s < $3
		AND (%[3]s, id) > ($4, $5) AND ($6::text[] IS NULL OR kind = ANY($6)) ORDER BY %[3]s, id LIMIT %d`, strings.Join(sels, ", "), t.table, t.at, ExportPage)
	afterAt, afterID := from.UTC(), int64(0)
	atCol := -1
	for i, c := range t.cols {
		if c.Name == t.at {
			atCol = i
		}
	}
	for {
		rows, err := conn.Query(ctx, q, repo, from.UTC(), to.UTC(), afterAt, afterID, kinds)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([]any, error) { return scanExport(row, t.cols) })
		if err != nil {
			return err
		}
		if len(list) == 0 {
			return nil
		}
		last := list[len(list)-1]
		afterAt, afterID = last[atCol].(time.Time), last[0].(int64)
		if err := page(list); err != nil {
			return err
		}
		if len(list) < ExportPage {
			return nil
		}
	}
}

// scanExport reads one row of cols into plain values (see ExportRows).
func scanExport(row pgx.CollectableRow, cols []exportCol) ([]any, error) {
	dest := make([]any, len(cols))
	for i, c := range cols {
		switch c.typ {
		case 'i':
			dest[i] = new(*int64)
		case 's', 'j':
			dest[i] = new(*string)
		case 't':
			dest[i] = new(*time.Time)
		case 'b':
			dest[i] = new(bool)
		}
	}
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	out := make([]any, len(cols))
	for i, c := range cols {
		switch c.typ {
		case 'i':
			if p := *dest[i].(**int64); p != nil {
				out[i] = *p
			}
		case 's':
			if p := *dest[i].(**string); p != nil {
				out[i] = *p
			}
		case 'j':
			if p := *dest[i].(**string); p != nil {
				out[i] = json.RawMessage(*p)
			}
		case 't':
			if p := *dest[i].(**time.Time); p != nil {
				out[i] = p.UTC()
			}
		case 'b':
			out[i] = *dest[i].(*bool)
		}
	}
	return out, nil
}
