package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/secret"
)

// insertSealed adds a row with ID id and sealed value v to table, in
// each of its sealed columns, with whatever else the table needs.
func insertSealed(t *testing.T, db *DB, table, id string, v []byte) {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	var err error
	switch table {
	case SealedLaunchers:
		_, err = db.pool.Exec(ctx, `INSERT INTO launchers (id, repo, kind, role, url, secret, created) VALUES ($1, 'acme/app', 'webhook', 'builder', 'https://example.com', $2, $3)`, id, v, now)
	case SealedConnections:
		_, err = db.pool.Exec(ctx, `INSERT INTO connections (id, level, level_id, integration, repo, sealed_secret, added_by, at, changed) VALUES ($1, 'repo', $1, 'x', 'acme/app', $2, 'octo', $3, $3)`, id, v, now)
	case SealedSignIns:
		_, err = db.pool.Exec(ctx, `INSERT INTO sign_in_sessions (id, user_id, login, token, created, expires) VALUES ($1, 1, 'octo', $2, $3, $3)`, id, v, now)
	case SealedCLICodes:
		_, err = db.pool.Exec(ctx, `INSERT INTO cli_codes (id, tokens, challenge, expires) VALUES ($1, $2, 'c', $3)`, id, v, now)
	case SealedDeviceCodes:
		_, err = db.pool.Exec(ctx, `INSERT INTO device_codes (id, user_code, machine, from_addr, role, both_keys, asked, expires, interval_ms, tokens) VALUES ($1, $1, 'm', 'a', 'builder', false, $3, $3, 5000, $2)`, id, v, now)
	case SealedNewKeys:
		_, err = db.pool.Exec(ctx, `INSERT INTO new_keys (id, token, key_expires, repo, login, user_id, made) VALUES ($1, $2, $3, 'acme/app', 'octo', 1, $3)`, id, v, now)
	case SealedOAuthGrants:
		_, err = db.pool.Exec(ctx, `INSERT INTO oauth_grants (id, user_id, gen, created, expires, last) VALUES ($1, 1, 1, $3, $3, $2)`, id, v, now)
	case SealedTaskHooks:
		_, err = db.pool.Exec(ctx, `INSERT INTO task_hook_secrets (id, secret, made_at) VALUES ($1, $2, $3)`, id, v, now)
	case SealedHostTokens:
		_, err = db.pool.Exec(ctx, `INSERT INTO sign_in_sessions (id, user_id, login, created, expires) VALUES ($1, 1, 'octo', $2, $2)`, "session-of-"+id, now)
		if err == nil {
			_, err = db.pool.Exec(ctx, `INSERT INTO host_tokens (id, session_hash, pair) VALUES ($1, $2, $3)`, id, "session-of-"+id, v)
		}
	case SealedHostConns:
		_, err = db.pool.Exec(ctx, insertHostConnSQL, id, v, v, now)
	case SealedSetupCodes:
		insertSetupCode(t, db, id, v, v)
	default:
		t.Fatalf("no insert for table %q", table)
	}
	if err != nil {
		t.Fatalf("insert into %s: %v", table, err)
	}
}

// insertHostConnSQL adds a connected group with ID $1, pair $2 and hook key
// $3, with the organization and account it needs.
const insertHostConnSQL = `WITH w AS (INSERT INTO workspaces (id, name, slug) VALUES (gen_random_uuid(), left($1, 60), left(translate(lower($1), '_', '-'), 60)) RETURNING id),
	l AS (INSERT INTO workspace_sources (host, owner_id, org_id) SELECT 'forge.example', $1, id FROM w),
	a AS (INSERT INTO accounts (display_name, created) VALUES ('ana', now()) RETURNING id)
	INSERT INTO host_connections (id, host, group_id, group_path, owner_id, account_id, login, pair, hook_secret, made_at)
	SELECT $1, 'forge.example', $1, 'acme', $1, id, 'ana', $2, $3, $4 FROM a`

// insertSetupCode adds a setup code with ID id, its code and its tokens.
func insertSetupCode(t *testing.T, db *DB, id string, code, tokens []byte) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), `INSERT INTO setup_codes (id, code, tokens, owner, choice, made, expires, state) VALUES ($1, $2, $3, 'o', '{}', $4, $4, 'approved')`, id, code, tokens, time.Now()); err != nil {
		t.Fatalf("insert into setup_codes: %v", err)
	}
}

// Every table's values sealed with the server key are listed a page at a
// time; values sealed with an organization's key, and none, are not; a
// value is replaced only while it is still the one read.
func TestServerSealedValues(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	s, err := secret.NewSealer(orgKeysTestKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range SealedTables {
		for i := range 3 {
			id := fmt.Sprintf("%s-%d", table, i)
			insertSealed(t, db, table, id, s.Seal(id, "plain"))
		}
		// Sealed with an organization's key: byte 2 first.
		insertSealed(t, db, table, table+"-org", append([]byte{2}, make([]byte, 40)...))
	}
	// A device code not approved yet has no value.
	insertSealed(t, db, SealedDeviceCodes, "device-none", nil)

	for _, table := range SealedTables {
		page, err := db.ServerSealedValues(ctx, table, "", 2)
		if err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		next, err := db.ServerSealedValues(ctx, table, page[len(page)-1].ID, 2)
		if err != nil {
			t.Fatal(err)
		}
		var ids, want []string
		for _, v := range append(page, next...) {
			if v.Table != table {
				t.Errorf("value of %s says table %q", table, v.Table)
			}
			if got, err := s.Open(v.ID, v.Sealed); err != nil || got != "plain" {
				t.Errorf("%s %s: %q, %v", table, v.ID, got, err)
			}
			ids = append(ids, v.ID+"."+v.Column)
		}
		for i := range 3 {
			for _, col := range SealedColumns(table) {
				want = append(want, fmt.Sprintf("%s-%d.%s", table, i, col))
			}
		}
		if !slices.Equal(ids, want) {
			t.Errorf("%s: listed %v, want %v", table, ids, want)
		}
	}

	if _, err := db.ServerSealedValues(ctx, "repo_settings", "", 10); err == nil {
		t.Error("a table with no sealed values was read")
	}
	if _, err := db.ResealValue(ctx, SealedValue{Table: "repo_settings; --", Column: "secret", ID: "x"}, s.Seal("x", "y")); err == nil {
		t.Error("a table with no sealed values was written")
	}
	for _, col := range []string{"", "owner", "secret", "code = code; --"} {
		page, _ := db.ServerSealedValues(ctx, SealedSetupCodes, "", 1)
		v := page[0]
		v.Column = col
		if ok, err := db.ResealValue(ctx, v, s.Seal("x", "y")); ok || err == nil {
			t.Errorf("column %q, not a sealed one, was written: %v, %v", col, ok, err)
		}
	}

	// Replaced while it is the one read, once.
	page, _ := db.ServerSealedValues(ctx, SealedSignIns, "", 1)
	v := page[0]
	again := s.Seal(v.ID, "plain")
	if ok, err := db.ResealValue(ctx, v, again); !ok || err != nil {
		t.Fatalf("ResealValue = %v, %v", ok, err)
	}
	if ok, err := db.ResealValue(ctx, v, s.Seal(v.ID, "plain")); ok || err != nil {
		t.Errorf("a value changed meanwhile was replaced: %v, %v", ok, err)
	}
	page, _ = db.ServerSealedValues(ctx, SealedSignIns, "", 1)
	if string(page[0].Sealed) != string(again) {
		t.Error("the value isn't the one written")
	}
	if ok, err := db.ResealValue(ctx, SealedValue{Table: SealedSignIns, Column: "token", ID: v.ID, Sealed: again}, []byte("not sealed")); ok || err == nil {
		t.Errorf("a value that isn't sealed was written: %v, %v", ok, err)
	}
}

// A table with two sealed columns (setup codes, #4208): each column's
// value sealed with the server key is listed on its own, one sealed with
// an organization's key or none isn't, a row with neither isn't listed at
// all, and re-sealing one column leaves the other as it is.
func TestServerSealedValuesTwoColumns(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	s, err := secret.NewSealer(orgKeysTestKey)
	if err != nil {
		t.Fatal(err)
	}
	org := append([]byte{2}, make([]byte, 40)...)
	insertSetupCode(t, db, "a-both", s.Seal("c", "code-a"), s.Seal("k", "keys-a"))
	insertSetupCode(t, db, "b-no-keys", s.Seal("c", "code-b"), nil)
	insertSetupCode(t, db, "c-org-keys", s.Seal("c", "code-c"), org)
	insertSetupCode(t, db, "d-only-keys", org, s.Seal("k", "keys-d"))
	insertSetupCode(t, db, "e-none", org, org)

	var got []string
	after := ""
	for {
		page, err := db.ServerSealedValues(ctx, SealedSetupCodes, after, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		for _, v := range page {
			got = append(got, v.ID+"."+v.Column)
		}
		after = page[len(page)-1].ID
	}
	want := []string{"a-both.code", "a-both.tokens", "b-no-keys.code", "c-org-keys.code", "d-only-keys.tokens"}
	if !slices.Equal(got, want) {
		t.Fatalf("listed %v, want %v", got, want)
	}

	page, _ := db.ServerSealedValues(ctx, SealedSetupCodes, "", 1)
	code, keys := page[0], page[1]
	newCode := s.Seal("c", "code-a")
	if ok, err := db.ResealValue(ctx, code, newCode); !ok || err != nil {
		t.Fatalf("ResealValue(code) = %v, %v", ok, err)
	}
	page, _ = db.ServerSealedValues(ctx, SealedSetupCodes, "", 1)
	if string(page[0].Sealed) != string(newCode) || string(page[1].Sealed) != string(keys.Sealed) {
		t.Error("re-sealing the code didn't change only the code")
	}
	// The keys' value read before still matches: the code's write didn't
	// touch it.
	newKeys := s.Seal("k", "keys-a")
	if ok, err := db.ResealValue(ctx, keys, newKeys); !ok || err != nil {
		t.Fatalf("ResealValue(tokens) = %v, %v", ok, err)
	}
	page, _ = db.ServerSealedValues(ctx, SealedSetupCodes, "", 1)
	if string(page[0].Sealed) != string(newCode) || string(page[1].Sealed) != string(newKeys) {
		t.Error("re-sealing the keys didn't change only the keys")
	}
	// A column's value checked against its own column: the code's old
	// value written as the keys' doesn't match.
	if ok, err := db.ResealValue(ctx, SealedValue{Table: SealedSetupCodes, Column: "tokens", ID: "a-both", Sealed: newCode}, s.Seal("k", "x")); ok || err != nil {
		t.Errorf("a value checked against another column was written: %v, %v", ok, err)
	}
}

// The organizations' keys are re-wrapped a page at a time; a key rewrap
// leaves (nil) stays as it is, and an error changes nothing in its page.
func TestRewrapOrgKeysAfter(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for i := range 5 {
		id := fmt.Sprintf("%032x", i)
		if _, _, err := db.AddOrgKey(ctx, fmt.Sprintf("org%d", i), id, []byte("old-"+id)); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	boom := fmt.Errorf("boom")
	if _, _, _, err := db.RewrapOrgKeysAfter(ctx, "", 2, now, func(id string, w []byte) ([]byte, error) {
		if id == fmt.Sprintf("%032x", 1) {
			return nil, boom
		}
		return []byte("new"), nil
	}); err == nil {
		t.Fatal("an error didn't stop the batch")
	}
	if _, w, _, _ := db.OrgKey(ctx, "org0"); string(w) != "old-"+fmt.Sprintf("%032x", 0) {
		t.Fatalf("a failed batch changed a key: %q", w)
	}

	after, total, pages := "", 0, 0
	for {
		n, last, more, err := db.RewrapOrgKeysAfter(ctx, after, 2, now, func(id string, w []byte) ([]byte, error) {
			if id == fmt.Sprintf("%032x", 3) {
				return nil, nil // already on the new key
			}
			return []byte("new-" + id), nil
		})
		if err != nil {
			t.Fatal(err)
		}
		total += n
		pages++
		if !more {
			break
		}
		after = last
	}
	if total != 4 || pages != 3 {
		t.Errorf("re-wrapped %d in %d pages, want 4 in 3", total, pages)
	}
	for i := range 5 {
		id := fmt.Sprintf("%032x", i)
		_, w, _, _ := db.OrgKey(ctx, fmt.Sprintf("org%d", i))
		want := "new-" + id
		if i == 3 {
			want = "old-" + id
		}
		if string(w) != want {
			t.Errorf("org%d: %q, want %q", i, w, want)
		}
	}
}
