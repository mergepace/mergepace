package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/testdb"
)

// The keys of a rotation: the old one (A) and the new one (B).
const (
	rotOldKey = "a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90"
	rotNewKey = "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a69788796a5b4c3d2e1f0"
)

// MERGEPACE_TOKEN_KEY_OLD: refused without a current key or when it isn't
// a key, ignored (with a warning) when it is the current one; during a
// rotation access keys and sealed values made with the old key keep
// working, and new ones are made with the new key only. No error holds a
// key.
func TestReadTokenKeys(t *testing.T) {
	t.Parallel()
	if k, err := readTokenKeys("", ""); err != nil || k.signer != nil || k.sealer != nil || k.rotating() {
		t.Fatalf("no key: %+v, %v", k, err)
	}
	for _, tc := range []struct {
		name, key, old, want string
	}{
		{"old without current", "", rotOldKey, "MERGEPACE_TOKEN_KEY_OLD is set but MERGEPACE_TOKEN_KEY isn't: set MERGEPACE_TOKEN_KEY to the new key (make one with: openssl rand -hex 32), or remove MERGEPACE_TOKEN_KEY_OLD"},
		{"old too short", rotNewKey, "short", agenttoken.ErrOldKey.Error()},
		{"old one character repeated", rotNewKey, strings.Repeat("x", 40), agenttoken.ErrOldKey.Error()},
		{"current too short", "short", rotOldKey, "MERGEPACE_TOKEN_KEY must be 64 hex characters or at least 32 characters of text; make one with: openssl rand -hex 32"},
	} {
		k, err := readTokenKeys(tc.key, tc.old)
		if err == nil || err.Error() != tc.want {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
		if k.signer != nil || k.sealer != nil {
			t.Errorf("%s: keys made despite the error", tc.name)
		}
		if err != nil && (strings.Contains(err.Error(), rotOldKey) || strings.Contains(err.Error(), rotNewKey)) {
			t.Errorf("%s: the error holds a key", tc.name)
		}
	}

	same, err := readTokenKeys(rotNewKey, rotNewKey)
	if err != nil || !same.sameOld || same.rotating() || same.signer == nil {
		t.Fatalf("old = current: %+v, %v", same, err)
	}

	// Made with A before the rotation.
	now := time.Now()
	before, err := agenttoken.NewSigner(rotOldKey)
	if err != nil {
		t.Fatal(err)
	}
	oldTok, _, err := before.Make("acme/app", "octo", now)
	if err != nil {
		t.Fatal(err)
	}
	oldSealer, _ := secret.NewSealer(rotOldKey)
	oldSealed := oldSealer.Seal("l-1", "launcher-secret")

	k, err := readTokenKeys(rotNewKey, rotOldKey)
	if err != nil || !k.rotating() || k.sameOld {
		t.Fatalf("rotation: %+v, %v", k, err)
	}
	if _, err := k.signer.Check(oldTok, now); err != nil {
		t.Errorf("an access key made with the old key is refused during the rotation: %v", err)
	}
	if got, err := k.sealer.Open("l-1", oldSealed); err != nil || got != "launcher-secret" {
		t.Errorf("a value sealed with the old key doesn't open: %q, %v", got, err)
	}
	newTok, _, err := k.signer.Make("acme/app", "octo", now)
	if err != nil {
		t.Fatal(err)
	}
	newSealed := k.sealer.Seal("l-1", "launcher-secret")
	if _, err := before.Check(newTok, now); err == nil {
		t.Error("a new access key was made with the old key")
	}
	if _, err := oldSealer.Open("l-1", newSealed); err == nil {
		t.Error("a new value was sealed with the old key")
	}

	// MERGEPACE_TOKEN_KEY_OLD removed: what the old key made stops working.
	after, err := readTokenKeys(rotNewKey, "")
	if err != nil || after.rotating() {
		t.Fatal(err)
	}
	if _, err := after.signer.Check(oldTok, now); err == nil {
		t.Error("an access key made with the old key still works without MERGEPACE_TOKEN_KEY_OLD")
	}
	if _, err := after.signer.Check(newTok, now); err != nil {
		t.Errorf("a new access key doesn't work: %v", err)
	}
	if _, err := after.sealer.Open("l-1", oldSealed); err == nil {
		t.Error("a value sealed with the old key opens without MERGEPACE_TOKEN_KEY_OLD")
	}
}

// Every sealed column of every table has its seal ID, or its values
// would never move off the old key.
func TestSealIDsCoverEveryTable(t *testing.T) {
	t.Parallel()
	for _, table := range store.SealedTables {
		cols := store.SealedColumns(table)
		if len(cols) == 0 {
			t.Errorf("table %s has no sealed columns", table)
		}
		for _, col := range cols {
			if sealIDs[table][col] == nil {
				t.Errorf("no seal ID for table %s, column %s", table, col)
			}
		}
		if len(sealIDs[table]) != len(cols) {
			t.Errorf("table %s: seal IDs for %d columns, but it has %d sealed", table, len(sealIDs[table]), len(cols))
		}
	}
}

// sealedValueCount is how many values one row of each table holds: one
// for each sealed column.
func sealedValueCount() int {
	n := 0
	for _, table := range store.SealedTables {
		n += len(store.SealedColumns(table))
	}
	return n
}

// sealRow seals, for each of table's sealed columns in order, the plain
// value "plain-<column>-<id>" with sealer, bound as that column is.
func sealRow(sealer *secret.Sealer, table, id string) [][]byte {
	var out [][]byte
	for _, col := range store.SealedColumns(table) {
		out = append(out, sealer.Seal(sealIDs[table][col](id), "plain-"+col+"-"+id))
	}
	return out
}

// rotationSealer has the new key and the old one, and the organizations'
// keys in keys (nil: none).
func rotationSealer(t *testing.T, keys secret.OrgKeys) *secret.Sealer {
	t.Helper()
	k, err := readTokenKeys(rotNewKey, rotOldKey)
	if err != nil {
		t.Fatal(err)
	}
	if keys != nil {
		k.sealer.UseOrgKeys(keys, true)
	}
	return k.sealer
}

// testTokenReseal is a re-seal that never waits, with its log in buf.
func testTokenReseal(db resealDB, sealer *secret.Sealer, buf *bytes.Buffer) *tokenKeyReseal {
	r := newTokenKeyReseal(func() resealDB { return db }, sealer, slog.New(slog.NewTextHandler(buf, nil)))
	r.sleep = func(ctx context.Context, _ time.Duration) bool { return ctx.Err() == nil }
	r.batch = 2
	return r
}

// syncBuffer is a bytes.Buffer two re-seals can log to at once.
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

// rotationDB is a fresh database with, in every table, three values
// sealed with the old key, one sealed with the new key and one no key
// opens, and an organization's key wrapped with the old key with a
// launcher secret sealed with it. It returns the database, a direct
// connection and the organization's sealed secret.
func rotationDB(t *testing.T) (*store.DB, *pgx.Conn, []byte) {
	t.Helper()
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	ctx := context.Background()
	db, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })

	oldSealer, _ := secret.NewSealer(rotOldKey)
	newSealer, _ := secret.NewSealer(rotNewKey)
	other, _ := secret.NewSealer(orgKeysTestKey)
	for _, table := range store.SealedTables {
		for i := range 3 {
			id := fmt.Sprintf("%s-%d", table, i)
			insertSealedRow(t, conn, table, id, sealRow(oldSealer, table, id)...)
		}
		id := table + "-new"
		insertSealedRow(t, conn, table, id, sealRow(newSealer, table, id)...)
		id = table + "-lost"
		insertSealedRow(t, conn, table, id, sealRow(other, table, id)...)
	}
	// A hosted server's organization key, wrapped with the old key.
	hostedOld, _ := secret.NewSealer(rotOldKey)
	hostedOld.UseOrgKeys(db, true)
	orgSealed, err := hostedOld.SealOrg(ctx, "acme", "l-org", "org-secret")
	if err != nil {
		t.Fatal(err)
	}
	return db, conn, orgSealed
}

// insertSealedRow adds a row with ID id to table, with vals in its sealed
// columns (store.SealedColumns' order).
func insertSealedRow(t *testing.T, conn *pgx.Conn, table, id string, vals ...[]byte) {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	q := map[string]string{
		store.SealedLaunchers:   `INSERT INTO launchers (id, repo, kind, role, url, secret, created) VALUES ($1, 'acme/app', 'webhook', 'builder', 'https://example.com', $2, $3)`,
		store.SealedConnections: `INSERT INTO connections (id, level, level_id, integration, repo, sealed_secret, added_by, at, changed) VALUES ($1, 'repo', $1, 'x', 'acme/app', $2, 'octo', $3, $3)`,
		store.SealedSignIns:     `INSERT INTO sign_in_sessions (id, user_id, login, token, created, expires) VALUES ($1, 1, 'octo', $2, $3, $3)`,
		store.SealedCLICodes:    `INSERT INTO cli_codes (id, tokens, challenge, expires) VALUES ($1, $2, 'c', $3)`,
		store.SealedDeviceCodes: `INSERT INTO device_codes (id, user_code, machine, from_addr, role, both_keys, asked, expires, interval_ms, tokens) VALUES ($1, $1, 'm', 'a', 'builder', false, $3, $3, 5000, $2)`,
		store.SealedNewKeys:     `INSERT INTO new_keys (id, token, key_expires, repo, login, user_id, made) VALUES ($1, $2, $3, 'acme/app', 'octo', 1, $3)`,
		store.SealedOAuthGrants: `INSERT INTO oauth_grants (id, user_id, gen, created, expires, last) VALUES ($1, 1, 1, $3, $3, $2)`,
		store.SealedTaskHooks:   `INSERT INTO task_hook_secrets (id, secret, made_at) VALUES ($1, $2, $3)`,
		store.SealedHostTokens:  `WITH s AS (INSERT INTO sign_in_sessions (id, user_id, login, created, expires) VALUES ('session-of-' || $1, 1, 'octo', $3, $3) RETURNING id) INSERT INTO host_tokens (id, session_hash, pair) SELECT $1, id, $2 FROM s`,
		store.SealedHostConns: `WITH w AS (INSERT INTO workspaces (id, name, slug) VALUES (gen_random_uuid(), $1, translate($1, '_', '-')) RETURNING id),
			l AS (INSERT INTO workspace_sources (host, owner_id, org_id) SELECT 'forge.example', $1, id FROM w),
			a AS (INSERT INTO accounts (display_name, created) VALUES ('ana', now()) RETURNING id)
			INSERT INTO host_connections (id, host, group_id, group_path, owner_id, account_id, login, pair, hook_secret, made_at)
			SELECT $1, 'forge.example', $1, 'acme', $1, id, 'ana', $2, $3, $4 FROM a`,
		store.SealedSetupCodes: `INSERT INTO setup_codes (id, code, tokens, owner, choice, made, expires, state) VALUES ($1, $2, $3, 'o', '{}', $4, $4, 'approved')`,
	}[table]
	if q == "" {
		t.Fatalf("no insert for table %q", table)
	}
	args := []any{id}
	for _, v := range vals {
		args = append(args, v)
	}
	if _, err := conn.Exec(ctx, q, append(args, now)...); err != nil {
		t.Fatalf("insert into %s: %v", table, err)
	}
}

// checkAllOnNewKey checks every value of rotationDB opens with the new
// key alone, and the organization's secret too.
func checkAllOnNewKey(t *testing.T, db *store.DB, orgSealed []byte) {
	t.Helper()
	ctx := context.Background()
	only, _ := secret.NewSealer(rotNewKey)
	only.UseOrgKeys(db, true)
	for _, table := range store.SealedTables {
		vals, err := db.ServerSealedValues(ctx, table, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		if want := 5 * len(store.SealedColumns(table)); len(vals) != want {
			t.Fatalf("%s has %d values, want %d", table, len(vals), want)
		}
		for _, v := range vals {
			got, err := only.Open(sealIDs[table][v.Column](v.ID), v.Sealed)
			if strings.HasSuffix(v.ID, "-lost") {
				if err == nil {
					t.Errorf("%s %s: a value no key opened opens now", table, v.ID)
				}
				continue
			}
			if err != nil || got != "plain-"+v.Column+"-"+v.ID {
				t.Errorf("%s %s %s with the new key alone: %q, %v", table, v.Column, v.ID, got, err)
			}
		}
	}
	if got, err := only.OpenContext(ctx, "l-org", orgSealed); err != nil || got != "org-secret" {
		t.Errorf("the organization's secret with the new key alone: %q, %v", got, err)
	}
}

// With old key A and new key B, everything sealed ends on B and still
// opens, a batch at a time; the first look that moves something isn't
// finished, the next one that finds nothing is, and says so once. The log
// holds no secret or key.
func TestTokenKeyResealMovesEverything(t *testing.T) {
	t.Parallel()
	db, _, orgSealed := rotationDB(t)
	ctx := context.Background()
	var buf bytes.Buffer
	r := testTokenReseal(db, rotationSealer(t, db), &buf)
	pauses := 0
	r.sleep = func(ctx context.Context, d time.Duration) bool {
		if d != r.pause {
			t.Errorf("slept %v, want the pause %v", d, r.pause)
		}
		pauses++
		return ctx.Err() == nil
	}

	if r.once(ctx) {
		t.Fatal("the look that moved values says finished")
	}
	if done, _ := r.state.Finished(); done {
		t.Fatal("state finished after the first look")
	}
	// 5 rows per table in pages of 2: two pauses per table, and one more
	// for a table with two sealed columns (its last page, of one row,
	// holds two values, so it reads once more to find none).
	want := 0
	for _, table := range store.SealedTables {
		want += 2
		if len(store.SealedColumns(table)) >= r.batch {
			want++
		}
	}
	if pauses != want {
		t.Errorf("%d pauses, want %d (batches of %d)", pauses, want, r.batch)
	}
	checkAllOnNewKey(t, db, orgSealed)

	if !r.once(ctx) {
		t.Fatalf("the look that found nothing isn't finished; log:\n%s", buf.String())
	}
	if done, at := r.state.Finished(); !done || at.IsZero() {
		t.Errorf("state = %v, %v", done, at)
	}
	r.once(ctx)
	log := buf.String()
	if n := strings.Count(log, rotationFinished); n != 1 {
		t.Errorf("%q logged %d times, want once:\n%s", rotationFinished, n, log)
	}
	if !strings.Contains(log, "moved="+fmt.Sprint(3*sealedValueCount()+1)) {
		t.Errorf("the log doesn't say how many moved:\n%s", log)
	}
	for _, s := range []string{rotOldKey, rotNewKey, "plain-", "org-secret"} {
		if strings.Contains(log, s) {
			t.Errorf("the log holds %q:\n%s", s, log)
		}
	}
}

// A look cut short (a restart) leaves the answer as it was; the next
// re-seal, on a fresh start, goes on and finishes.
func TestTokenKeyResealResumesAfterRestart(t *testing.T) {
	t.Parallel()
	db, _, orgSealed := rotationDB(t)
	var buf bytes.Buffer
	first := testTokenReseal(db, rotationSealer(t, db), &buf)
	ctx, stop := context.WithCancel(context.Background())
	first.sleep = func(context.Context, time.Duration) bool { stop(); return false } // stops after its first batch
	if first.once(ctx) {
		t.Fatal("a look cut short says finished")
	}
	if done, _ := first.state.Finished(); done {
		t.Fatal("a look cut short set the state")
	}
	vals, _ := db.ServerSealedValues(context.Background(), store.SealedLaunchers, "", 100)
	oldOnly, _ := secret.NewSealer(rotOldKey)
	moved := 0
	for _, v := range vals {
		if _, err := oldOnly.Open(v.ID, v.Sealed); err != nil {
			moved++
		}
	}
	if moved != 2+2 { // the first batch (2 values), plus the new and the lost ones
		t.Fatalf("after the first batch %d launcher values aren't on the old key, want 4", moved)
	}

	again := testTokenReseal(db, rotationSealer(t, db), &buf)
	again.once(context.Background())
	if !again.once(context.Background()) {
		t.Fatal("not finished after a restart")
	}
	checkAllOnNewKey(t, db, orgSealed)
}

// Two server copies re-sealing at once: each value moves once, and
// everything ends on the new key.
func TestTokenKeyResealTwoCopies(t *testing.T) {
	t.Parallel()
	db, _, orgSealed := rotationDB(t)
	var buf syncBuffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	copies := make([]*tokenKeyReseal, 2)
	for i := range copies {
		copies[i] = newTokenKeyReseal(func() resealDB { return db }, rotationSealer(t, db), logger)
		copies[i].sleep = func(ctx context.Context, _ time.Duration) bool { return ctx.Err() == nil }
		copies[i].batch = 1
	}
	passes := make([]resealPass, 2)
	var wg sync.WaitGroup
	for i, r := range copies {
		wg.Go(func() { passes[i] = r.pass(context.Background()) })
	}
	wg.Wait()
	if !passes[0].complete || !passes[1].complete {
		t.Fatalf("passes didn't complete: %+v", passes)
	}
	// 3 rows' values per table and the organization's key.
	if got, want := passes[0].moved+passes[1].moved, 3*sealedValueCount()+1; got != want {
		t.Errorf("moved %d in all, want %d (each once): %+v", got, want, passes)
	}
	checkAllOnNewKey(t, db, orgSealed)
	for _, r := range copies {
		r.once(context.Background())
		if !r.once(context.Background()) {
			t.Errorf("a copy isn't finished; log:\n%s", buf.String())
		}
	}
}

// fakeResealDB is a database of one table's values, failing on demand.
type fakeResealDB struct {
	mu      sync.Mutex
	vals    []store.SealedValue
	readErr error
	lose    bool // every write finds the value changed
	keysErr error
}

func (f *fakeResealDB) ServerSealedValues(_ context.Context, table, after string, limit int) ([]store.SealedValue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readErr != nil {
		return nil, f.readErr
	}
	var out []store.SealedValue
	if table != store.SealedLaunchers {
		return nil, nil
	}
	for _, v := range f.vals {
		if v.ID > after && len(out) < limit {
			out = append(out, v)
		}
	}
	return out, nil
}

func (f *fakeResealDB) ResealValue(_ context.Context, v store.SealedValue, sealed []byte) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lose {
		return false, nil
	}
	for i := range f.vals {
		if f.vals[i].ID == v.ID && bytes.Equal(f.vals[i].Sealed, v.Sealed) {
			f.vals[i].Sealed = sealed
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeResealDB) RewrapOrgKeysAfter(context.Context, string, int, time.Time, func(string, []byte) ([]byte, error)) (int, string, bool, error) {
	return 0, "", false, f.keysErr
}

// The answer fails closed: a look that can't read or write everything, or
// finds a value changed meanwhile, isn't finished; one on the old key
// saved after the answer was yes takes it back, with a warning.
func TestTokenKeyResealFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	oldSealer, _ := secret.NewSealer(rotOldKey)
	sealer := rotationSealer(t, nil)
	value := func(id string) store.SealedValue {
		return store.SealedValue{Table: store.SealedLaunchers, Column: "secret", ID: id, Sealed: oldSealer.Seal(id, "s3cret")}
	}

	var buf bytes.Buffer
	f := &fakeResealDB{readErr: errors.New("database down")}
	r := testTokenReseal(f, sealer, &buf)
	// twice runs a pass and, when it didn't finish, one more.
	twice := func() bool {
		if r.once(ctx) {
			return true
		}
		return r.once(ctx)
	}
	if twice() {
		t.Error("finished while reading fails")
	}
	f.readErr, f.keysErr = nil, errors.New("database down")
	if twice() {
		t.Error("finished while re-wrapping fails")
	}
	r.db = func() resealDB { return nil }
	if r.once(ctx) {
		t.Error("finished without a database")
	}
	r.db = func() resealDB { return f }
	f.keysErr = nil

	// A value in a column the re-seal has no seal ID for stays, and the
	// rotation never says finished.
	odd := value("l-0")
	odd.Column = "other"
	f.vals = []store.SealedValue{odd}
	if twice() {
		t.Error("finished with a value in a column it can't open")
	}

	f.vals, f.lose = []store.SealedValue{value("l-1")}, true
	if twice() {
		t.Error("finished while a value keeps changing meanwhile")
	}
	f.lose = false
	r.once(ctx)
	if !r.once(ctx) {
		t.Fatalf("not finished; log:\n%s", buf.String())
	}

	// A copy still on the old key saves a value: no longer finished.
	f.vals = append(f.vals, value("l-2"))
	if r.once(ctx) {
		t.Error("finished with a value on the old key")
	}
	if done, at := r.state.Finished(); done || !at.IsZero() {
		t.Errorf("state = %v, %v after a value on the old key came back", done, at)
	}
	if !strings.Contains(buf.String(), "saved again") {
		t.Errorf("no warning; log:\n%s", buf.String())
	}
	if !r.once(ctx) {
		t.Error("not finished again")
	}
	if n := strings.Count(buf.String(), rotationFinished); n != 2 {
		t.Errorf("%q logged %d times, want 2 (once per time it finished)", rotationFinished, n)
	}
	if strings.Contains(buf.String(), "s3cret") || strings.Contains(buf.String(), rotOldKey) {
		t.Errorf("the log holds a secret:\n%s", buf.String())
	}
}

// The first look waits a random time within the start period; the next
// ones about every period, and about every done period once finished.
func TestTokenKeyResealRunPace(t *testing.T) {
	t.Parallel()
	f := &fakeResealDB{}
	var buf bytes.Buffer
	r := testTokenReseal(f, rotationSealer(t, nil), &buf)
	r.wait = func(d time.Duration) time.Duration { return d / 2 } // the middle of each range
	var sleeps []time.Duration
	r.sleep = func(_ context.Context, d time.Duration) bool {
		sleeps = append(sleeps, d)
		return len(sleeps) < 3
	}
	oldSealer, _ := secret.NewSealer(rotOldKey)
	f.vals = []store.SealedValue{{Table: store.SealedLaunchers, Column: "secret", ID: "l-1", Sealed: oldSealer.Seal("l-1", "x")}}
	r.run(context.Background())
	want := []time.Duration{rotationStart / 2, rotationEvery, rotationDoneEvery}
	if fmt.Sprint(sleeps) != fmt.Sprint(want) {
		t.Errorf("slept %v, want %v", sleeps, want)
	}
}

// A setup code (#4208) saved, and approved, while the server ran on the
// old key reads correctly once the re-seal ran and the old key is gone:
// its code and its keys both. One saved but not approved yet (no keys)
// moves too.
func TestTokenKeyResealSetupCodes(t *testing.T) {
	t.Parallel()
	db, _, _ := rotationDB(t)
	ctx := context.Background()
	now := time.Now()
	oldSealer, _ := secret.NewSealer(rotOldKey)
	// Bound as the web package binds them (web.setupCodeSealID,
	// web.setupKeysSealID).
	for _, id := range []string{"approved", "waiting"} {
		if taken, err := db.KeepSetupCode(ctx, store.SetupCode{ID: id, Code: oldSealer.Seal("setup-code:"+id, "code-"+id), Owner: "owner",
			Choice: []byte(`{}`), Made: now, Expires: now.Add(10 * time.Minute), State: "waiting"}, 10, 100, now); err != nil || taken {
			t.Fatalf("KeepSetupCode(%s) = %v, %v", id, taken, err)
		}
	}
	if found, err := db.UpdateSetupCode(ctx, "approved", now, func(c *store.SetupCode) bool {
		c.State, c.Tokens = "approved", oldSealer.Seal("setup-keys:approved", "key-1\nkey-2")
		return true
	}); err != nil || !found {
		t.Fatalf("UpdateSetupCode = %v, %v", found, err)
	}

	var buf bytes.Buffer
	r := testTokenReseal(db, rotationSealer(t, db), &buf)
	r.once(ctx)
	if !r.once(ctx) {
		t.Fatalf("not finished; log:\n%s", buf.String())
	}

	only, _ := secret.NewSealer(rotNewKey) // MERGEPACE_TOKEN_KEY_OLD removed
	codes, err := db.SetupCodes(ctx, "owner", now)
	if err != nil || len(codes) != 2 {
		t.Fatalf("SetupCodes = %d, %v", len(codes), err)
	}
	for _, c := range codes {
		if got, err := only.Open("setup-code:"+c.ID, c.Code); err != nil || got != "code-"+c.ID {
			t.Errorf("setup code %s with the new key alone: %q, %v", c.ID, got, err)
		}
		switch c.ID {
		case "approved":
			if got, err := only.Open("setup-keys:"+c.ID, c.Tokens); err != nil || got != "key-1\nkey-2" {
				t.Errorf("setup code %s's keys with the new key alone: %q, %v", c.ID, got, err)
			}
		case "waiting":
			if c.Tokens != nil {
				t.Errorf("setup code %s has keys now: %x", c.ID, c.Tokens)
			}
		}
	}
	for _, s := range []string{"code-", "key-1", rotOldKey, rotNewKey} {
		if strings.Contains(buf.String(), s) {
			t.Errorf("the log holds %q:\n%s", s, buf.String())
		}
	}
}

// #4547: a finished rotation is saved as a server fact naming the setting
// to remove (never a key); a restart reads it back before any look, with
// nothing re-read; a value on the old key saved again clears it, and a
// start without MERGEPACE_TOKEN_KEY_OLD clears it too.
func TestTokenKeyResealSavesFinished(t *testing.T) {
	t.Parallel()
	db, _, _ := rotationDB(t)
	ctx := context.Background()
	facts := func() serverFactsDB { return db }
	saved := func() (store.ServerFact, bool) {
		t.Helper()
		f, ok, err := db.ServerFact(ctx, store.FactRotationFinished)
		if err != nil {
			t.Fatal(err)
		}
		return f, ok
	}
	var buf bytes.Buffer
	r := testTokenReseal(db, rotationSealer(t, db), &buf)
	r.facts = facts
	if r.once(ctx) {
		t.Fatal("the look that moved values says finished")
	}
	if f, ok := saved(); ok {
		t.Fatalf("saved before the rotation finished: %+v", f)
	}
	if r.state.Left() != "" {
		t.Fatal("a setting to remove before the rotation finished")
	}
	if !r.once(ctx) {
		t.Fatalf("not finished; log:\n%s", buf.String())
	}
	f, ok := saved()
	_, at := r.state.Finished()
	if !ok || f.Value != "MERGEPACE_TOKEN_KEY_OLD" || !f.At.Equal(at.Truncate(time.Microsecond)) { // the database keeps microseconds
		t.Fatalf("saved %+v %v, want MERGEPACE_TOKEN_KEY_OLD at %v", f, ok, at)
	}
	if strings.Contains(f.Value, rotOldKey) || strings.Contains(f.Value, rotNewKey) ||
		bytes.Contains(f.Sealed, []byte(rotOldKey)) || bytes.Contains(f.Sealed, []byte(rotNewKey)) {
		t.Fatal("the saved fact holds a key")
	}
	if got := r.state.Left(); got != "MERGEPACE_TOKEN_KEY_OLD" {
		t.Fatalf("Left = %q", got)
	}

	// A restart: the saved answer is read before any look, and nothing
	// sealed is read (no database for the re-seal's own reads).
	again := testTokenReseal(nil, rotationSealer(t, db), &buf)
	again.db = func() resealDB { return nil }
	again.facts = facts
	again.load(ctx)
	if done, got := again.state.Finished(); !done || !got.Equal(f.At) || again.state.Left() != "MERGEPACE_TOKEN_KEY_OLD" {
		t.Fatalf("after a restart: %v %v %q, want finished at %v", done, got, again.state.Left(), f.At)
	}

	// A copy on the old key alone saves a value again: the fact goes.
	oldSealer, _ := secret.NewSealer(rotOldKey)
	v := firstLauncher(t, db)
	if ok, err := db.ResealValue(ctx, v, oldSealer.Seal(v.ID, "back")); err != nil || !ok {
		t.Fatalf("ResealValue = %v, %v", ok, err)
	}
	if r.once(ctx) {
		t.Fatal("finished with a value on the old key")
	}
	if f, ok := saved(); ok {
		t.Fatalf("still saved after a value on the old key came back: %+v", f)
	}
	if !r.once(ctx) {
		t.Fatal("not finished again")
	}
	if _, ok := saved(); !ok {
		t.Fatal("not saved again once finished again")
	}

	// A start without MERGEPACE_TOKEN_KEY_OLD clears it.
	forgetRotation(ctx, facts, time.Minute, func(context.Context, time.Duration) bool {
		t.Fatal("waited although the database was there")
		return false
	}, slog.New(slog.NewTextHandler(&buf, nil)))
	if f, ok := saved(); ok {
		t.Fatalf("still saved after a start without the old key: %+v", f)
	}
}

// rotNextKey is a third MERGEPACE_TOKEN_KEY, for a rotation after the one
// from rotOldKey to rotNewKey.
const rotNextKey = "5a5b5c5d5e5f60616263646566676869707172737475767778798081828384a5"

// #4547 review: a saved "finished" fact counts only for the key pair it
// was found under. After rotOldKey→rotNewKey finished and was saved, a
// start rotating again (rotNewKey→rotNextKey, no start without _OLD in
// between) doesn't show the item before a look, nor does one with other
// keys or a fact without its marker; the first full look decides, and
// saves this rotation's own fact.
func TestTokenKeyResealFactIsThisRotations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var buf bytes.Buffer
	ff := &fakeFacts{}
	first := testTokenReseal(&fakeResealDB{}, rotationSealer(t, nil), &buf)
	first.facts = func() serverFactsDB { return ff }
	if !first.once(ctx) {
		t.Fatal("nothing on the old key, but not finished")
	}
	saved := ff.facts[store.FactRotationFinished]
	if saved.Value != tokenKeyOld || len(saved.Sealed) == 0 {
		t.Fatalf("saved %+v, want the setting's name and its marker", saved)
	}
	// The same keys after a restart: it counts.
	same := testTokenReseal(nil, rotationSealer(t, nil), &buf)
	same.facts = first.facts
	same.load(ctx)
	if same.state.Left() != tokenKeyOld {
		t.Fatal("the same rotation's fact isn't read back")
	}

	sealerOf := func(newKey, oldKey string) *secret.Sealer {
		t.Helper()
		k, err := readTokenKeys(newKey, oldKey)
		if err != nil {
			t.Fatal(err)
		}
		return k.sealer
	}
	for _, c := range []struct {
		name   string
		sealer *secret.Sealer
		fact   store.ServerFact
	}{
		{"the next rotation", sealerOf(rotNextKey, rotNewKey), saved},
		{"other keys", sealerOf(rotNextKey, rotOldKey), saved},
		{"no marker", rotationSealer(t, nil), store.ServerFact{Value: tokenKeyOld, At: saved.At}},
		{"a damaged marker", rotationSealer(t, nil), store.ServerFact{Value: tokenKeyOld, Sealed: append([]byte{}, saved.Sealed[:len(saved.Sealed)-1]...), At: saved.At}},
	} {
		ff := &fakeFacts{facts: map[string]store.ServerFact{store.FactRotationFinished: c.fact}}
		r := testTokenReseal(nil, c.sealer, &buf)
		r.db = func() resealDB { return nil } // no look completes
		r.facts = func() serverFactsDB { return ff }
		r.load(ctx)
		if r.state.Left() != "" {
			t.Errorf("%s: shown as finished before a look", c.name)
		}
		if r.once(ctx); r.state.Left() != "" {
			t.Errorf("%s: shown as finished after a look that didn't complete", c.name)
		}
	}

	// The next rotation's first full look that isn't finished clears the
	// earlier fact; one that is saves this rotation's own.
	ff2 := &fakeFacts{facts: map[string]store.ServerFact{store.FactRotationFinished: saved}}
	busy := &fakeResealDB{lose: true, vals: []store.SealedValue{{Table: store.SealedLaunchers, ID: "l-1", Column: "secret", Sealed: sealerOf(rotNewKey, "").Seal("l-1", "s")}}}
	next := testTokenReseal(busy, sealerOf(rotNextKey, rotNewKey), &buf)
	next.facts = func() serverFactsDB { return ff2 }
	if next.once(ctx) {
		t.Fatal("finished with a value still on the old key")
	}
	if f, ok := ff2.facts[store.FactRotationFinished]; ok {
		t.Fatalf("the earlier rotation's fact is kept: %+v", f)
	}
	busy.mu.Lock()
	busy.vals, busy.lose = nil, false
	busy.mu.Unlock()
	if !next.once(ctx) {
		t.Fatal("nothing on the old key, but not finished")
	}
	again := testTokenReseal(nil, sealerOf(rotNextKey, rotNewKey), &buf)
	again.facts = next.facts
	again.load(ctx)
	if again.state.Left() != tokenKeyOld {
		t.Error("the next rotation's own fact isn't read back")
	}
}

// firstLauncher is the first launcher value kept in db.
func firstLauncher(t *testing.T, db *store.DB) store.SealedValue {
	t.Helper()
	vals, err := db.ServerSealedValues(context.Background(), store.SealedLaunchers, "", 1)
	if err != nil || len(vals) != 1 {
		t.Fatalf("ServerSealedValues = %v, %v", vals, err)
	}
	return vals[0]
}

// fakeFacts is a server_facts table in memory that can fail.
type fakeFacts struct {
	mu    sync.Mutex
	facts map[string]store.ServerFact
	err   error
	reads int
}

func (f *fakeFacts) ServerFact(_ context.Context, name string) (store.ServerFact, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.err != nil {
		return store.ServerFact{}, false, f.err
	}
	v, ok := f.facts[name]
	return v, ok, nil
}

func (f *fakeFacts) SetServerFact(_ context.Context, name string, v store.ServerFact) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if f.facts == nil {
		f.facts = map[string]store.ServerFact{}
	}
	f.facts[name] = v
	return nil
}

func (f *fakeFacts) ClearServerFact(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	delete(f.facts, name)
	return nil
}

// Saving fails closed and is tried again: a read or a save that fails
// leaves nothing saved and is retried at the next look; a fact about
// another setting isn't taken as this rotation's; forgetRotation waits
// for the database and tries again until it clears.
func TestTokenKeyResealSaveRetries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var buf bytes.Buffer
	ff := &fakeFacts{err: errors.New("database down")}
	r := testTokenReseal(&fakeResealDB{}, rotationSealer(t, nil), &buf)
	r.facts = func() serverFactsDB { return ff }
	if !r.once(ctx) {
		t.Fatal("nothing on the old key, but not finished")
	}
	if len(ff.facts) != 0 || r.loaded {
		t.Fatalf("saved or loaded while the database fails: %+v %v", ff.facts, r.loaded)
	}
	// The answer still shows on this copy while it can't be saved.
	if r.state.Left() != "MERGEPACE_TOKEN_KEY_OLD" {
		t.Fatal("this copy's own answer is lost when saving fails")
	}
	ff.mu.Lock()
	ff.err = nil
	ff.mu.Unlock()
	r.once(ctx)
	if f := ff.facts[store.FactRotationFinished]; f.Value != "MERGEPACE_TOKEN_KEY_OLD" || !r.loaded {
		t.Fatalf("not saved once the database is back: %+v, loaded %v", ff.facts, r.loaded)
	}
	reads := ff.reads
	r.once(ctx)
	if ff.reads != reads {
		t.Error("the saved answer was read again after it was loaded")
	}
	if strings.Contains(buf.String(), rotOldKey) || strings.Contains(buf.String(), rotNewKey) {
		t.Errorf("the log holds a key:\n%s", buf.String())
	}

	// A fact naming another setting isn't this rotation's answer.
	other := &fakeFacts{facts: map[string]store.ServerFact{store.FactRotationFinished: {Value: "SOMETHING_ELSE", At: time.Now()}}}
	o := testTokenReseal(nil, rotationSealer(t, nil), &buf)
	o.facts = func() serverFactsDB { return other }
	o.load(ctx)
	if o.state.Left() != "" {
		t.Error("a fact about another setting counted as finished")
	}

	// forgetRotation: no database at first, then one that fails, then it
	// clears.
	gone := &fakeFacts{facts: map[string]store.ServerFact{store.FactRotationFinished: {Value: "MERGEPACE_TOKEN_KEY_OLD"}}, err: errors.New("down")}
	calls := 0
	forgetRotation(ctx, func() serverFactsDB {
		calls++
		if calls == 1 {
			return nil
		}
		return gone
	}, time.Minute, func(_ context.Context, d time.Duration) bool {
		if d != time.Minute {
			t.Errorf("waited %v, want a minute", d)
		}
		if calls == 2 {
			gone.mu.Lock()
			gone.err = nil
			gone.mu.Unlock()
		}
		return true
	}, slog.New(slog.NewTextHandler(&buf, nil)))
	if _, ok := gone.facts[store.FactRotationFinished]; ok || calls != 3 {
		t.Errorf("not cleared after the database came back: %+v, %d tries", gone.facts, calls)
	}
	// It stops when ctx ends.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	forgetRotation(cctx, func() serverFactsDB { return nil }, time.Minute, sleepCtx, slog.New(slog.NewTextHandler(&buf, nil)))
}
