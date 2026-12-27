package store

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/testdb"
)

// #5351: a finding is kept per repository (any case) with its title and
// details only as the sealed bytes given, read back by another copy of the
// store; one that isn't sealed or is out of bounds keeps nothing, and the
// error holds none of its text; past 500 for a repository the oldest go,
// and another repository's findings are untouched.
func TestSecurityFindings(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	db := openTest(t, url)
	other := openTest(t, url) // a second server copy on the same database
	ctx := context.Background()
	sealer, err := secret.NewSealer("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	const title, details = "Token in the log", "The webhook secret is printed at line 40."
	finding := func(id, repo string, at time.Time) SecurityFinding {
		return SecurityFinding{ID: id, Repo: repo, Severity: "high", Files: []string{"web/hook.go"},
			SealedTitle:   sealer.Seal(SecurityFindingSealID(id, "title"), title),
			SealedDetails: sealer.Seal(SecurityFindingSealID(id, "details"), details),
			StartID:       "s-00000000e1", At: at}
	}

	good := finding("f1", "Acme/App", t0)
	tooMany := make([]string, SecurityFindingFilesMax+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("f%d.go", i)
	}
	for name, change := range map[string]func(*SecurityFinding){
		"no ID":            func(f *SecurityFinding) { f.ID = "" },
		"no repository":    func(f *SecurityFinding) { f.Repo = "" },
		"another severity": func(f *SecurityFinding) { f.Severity = "urgent" },
		"no time":          func(f *SecurityFinding) { f.At = time.Time{} },
		"too many files":   func(f *SecurityFinding) { f.Files = tooMany },
		"an empty file":    func(f *SecurityFinding) { f.Files = []string{""} },
		"a plain title":    func(f *SecurityFinding) { f.SealedTitle = []byte(title) },
		"plain details":    func(f *SecurityFinding) { f.SealedDetails = []byte(details) },
	} {
		bad := good
		change(&bad)
		err := db.SaveSecurityFinding(ctx, bad)
		if err == nil {
			t.Fatalf("%s: saved", name)
		}
		if bytes.Contains([]byte(err.Error()), []byte(title)) || bytes.Contains([]byte(err.Error()), []byte(details)) {
			t.Errorf("%s: the error holds the finding's text: %v", name, err)
		}
	}
	if got, err := db.SecurityFindings(ctx, "acme/app"); err != nil || len(got) != 0 {
		t.Fatalf("refused findings kept: %+v %v", got, err)
	}

	if err := db.SaveSecurityFinding(ctx, good); err != nil {
		t.Fatal(err)
	}
	for repo, want := range map[string]int{"ACME/app": 1, "acme/other": 0} {
		if n, err := other.CountSecurityFindings(ctx, repo); err != nil || n != want {
			t.Fatalf("%s: counted %d, want %d (%v)", repo, n, want, err)
		}
	}
	got, err := other.SecurityFindings(ctx, "ACME/app")
	if err != nil || len(got) != 1 {
		t.Fatalf("read by another copy: %+v %v", got, err)
	}
	f := got[0]
	if f.ID != "f1" || f.Repo != "acme/app" || f.Severity != "high" || len(f.Files) != 1 || f.Files[0] != "web/hook.go" || f.StartID != "s-00000000e1" || !f.At.Equal(t0) {
		t.Fatalf("kept: %+v", f)
	}
	// The stored row holds the text only sealed: it is in no column in the
	// clear, and it opens only with its own finding's field.
	var row string
	if err := db.pool.QueryRow(ctx, `SELECT row_to_json(s)::text FROM security_findings s WHERE id = 'f1'`).Scan(&row); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := db.pool.QueryRow(ctx, `SELECT sealed_title || sealed_details FROM security_findings WHERE id = 'f1'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{title, details, "Token", "webhook secret"} {
		if bytes.Contains([]byte(row), []byte(text)) || bytes.Contains(raw, []byte(text)) {
			t.Errorf("the stored row holds %q in the clear: %s", text, row)
		}
	}
	if plain, err := sealer.Open(SecurityFindingSealID("f1", "details"), f.SealedDetails); err != nil || plain != details {
		t.Errorf("details open as %q, %v", plain, err)
	}
	if _, err := sealer.Open(SecurityFindingSealID("f1", "details"), f.SealedTitle); err == nil {
		t.Error("the title opened as the details")
	}

	// The cap: past 500 in a repository the oldest go; another
	// repository's stay.
	if err := db.SaveSecurityFinding(ctx, finding("o1", "acme/other", t0.Add(-time.Hour))); err != nil {
		t.Fatal(err)
	}
	for i := 2; i <= SecurityFindingsMax+2; i++ {
		if err := db.SaveSecurityFinding(ctx, finding(fmt.Sprintf("f%d", i), "acme/app", t0.Add(time.Duration(i)*time.Second))); err != nil {
			t.Fatal(err)
		}
	}
	got, err = db.SecurityFindings(ctx, "acme/app")
	if err != nil || len(got) != SecurityFindingsMax {
		t.Fatalf("after %d saves: %d kept, %v; want %d", SecurityFindingsMax+2, len(got), err, SecurityFindingsMax)
	}
	if newest, oldest := got[0].ID, got[len(got)-1].ID; newest != fmt.Sprintf("f%d", SecurityFindingsMax+2) || oldest != "f3" {
		t.Errorf("kept %s to %s, want f%d to f3", newest, oldest, SecurityFindingsMax+2)
	}
	if got, err := db.SecurityFindings(ctx, "acme/other"); err != nil || len(got) != 1 {
		t.Errorf("another repository's findings: %d, %v", len(got), err)
	}
}

// #5352: Dismiss removes a finding for every server copy, only in its own
// repository, and says when there was none to remove.
func TestDismissSecurityFinding(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	db := openTest(t, url)
	other := openTest(t, url)
	ctx := context.Background()
	sealer, err := secret.NewSealer("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for i, repo := range []string{"acme/app", "acme/app", "acme/other"} {
		id := fmt.Sprintf("d%d", i)
		if err := db.SaveSecurityFinding(ctx, SecurityFinding{ID: id, Repo: repo, Severity: "critical",
			SealedTitle:   sealer.Seal(SecurityFindingSealID(id, "title"), "t"),
			SealedDetails: sealer.Seal(SecurityFindingSealID(id, "details"), "d"),
			At:            t0.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	// Another repository's finding isn't dismissed from this one.
	if _, found, err := db.DismissSecurityFinding(ctx, "acme/app", "d2"); err != nil || found {
		t.Fatalf("another repository's finding: found %v, %v", found, err)
	}
	sev, found, err := db.DismissSecurityFinding(ctx, "ACME/App", "d0")
	if err != nil || !found || sev != "critical" {
		t.Fatalf("dismiss: %q %v %v", sev, found, err)
	}
	got, err := other.SecurityFindings(ctx, "acme/app")
	if err != nil || len(got) != 1 || got[0].ID != "d1" {
		t.Fatalf("after dismiss, another copy reads %+v %v", got, err)
	}
	if _, found, err := other.DismissSecurityFinding(ctx, "acme/app", "d0"); err != nil || found {
		t.Errorf("dismissed twice: found %v, %v", found, err)
	}
	if _, found, err := db.DismissSecurityFinding(ctx, "acme/app", ""); err != nil || found {
		t.Errorf("no ID: found %v, %v", found, err)
	}
	if got, err := db.SecurityFindings(ctx, "acme/other"); err != nil || len(got) != 1 {
		t.Errorf("another repository's findings: %d, %v", len(got), err)
	}
}
