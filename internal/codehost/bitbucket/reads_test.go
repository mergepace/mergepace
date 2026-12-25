package bitbucket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
)

const (
	head7  = "abcdef123456"                             // a pull request's head as Bitbucket writes it: 12 digits
	full7  = "abcdef1234567890abcdef1234567890abcdef12" // the same commit, in full
	forkID = "{33333333-3333-3333-3333-333333333333}"

	carolUUID = "{cccccccc-cccc-cccc-cccc-cccccccccccc}"
)

var readBase = "/2.0/repositories/" + wsUUID + "/" + repoUUID

func pr(id int, state, author, authorType string, src any) map[string]any {
	return map[string]any{
		"id": id, "title": fmt.Sprintf("Change %d", id), "state": state, "draft": id == 9,
		"author":      map[string]any{"uuid": author, "account_id": "", "type": authorType},
		"source":      map[string]any{"branch": map[string]any{"name": "feat"}, "commit": map[string]any{"hash": head7}, "repository": src},
		"destination": map[string]any{"branch": map[string]any{"name": "main"}, "repository": map[string]any{"uuid": repoUUID}},
		"created_on":  "2026-11-25T10:00:00.123456+00:00", "updated_on": "2026-11-25T11:30:00.000000+00:00",
		"links": map[string]any{"html": map[string]any{"href": DefaultWeb + "/acme/app/pull-requests/" + fmt.Sprint(id)}},
	}
}

func diff(old, new string) map[string]any {
	d := map[string]any{}
	if old != "" {
		d["old"] = map[string]any{"path": old}
	}
	if new != "" {
		d["new"] = map[string]any{"path": new}
	}
	return d
}

func pipeline(n int, state, result, ref string) map[string]any {
	st := map[string]any{"name": state}
	if result != "" {
		st["result"] = map[string]any{"name": result}
	}
	return map[string]any{
		"uuid": fmt.Sprintf("{p%d}", n), "build_number": n, "state": st,
		"target":     map[string]any{"ref_name": ref, "commit": map[string]any{"hash": full7}},
		"trigger":    map[string]any{"name": "PUSH"},
		"created_on": "2026-11-25T10:00:00+00:00", "completed_on": "",
	}
}

// reads answers the read paths with fixed data.
func (f *fake) reads(w http.ResponseWriter, r *http.Request) bool {
	switch p := strings.TrimPrefix(r.URL.Path, readBase); p {
	case "/pullrequests":
		f.page(w, r, []map[string]any{
			pr(7, "OPEN", alice, "user", map[string]any{"uuid": repoUUID}),
			pr(8, "OPEN", bob, "app_user", map[string]any{"uuid": forkID}),
			pr(9, "OPEN", alice, "user", nil), // a deleted fork
			pr(10, "WEIRD", alice, "user", map[string]any{"uuid": repoUUID}),
		})
	case "/pullrequests/7/diffstat", "/pullrequests/99/diffstat":
		// As Bitbucket does: a pull request's diffstat is a redirect to its
		// two commits' diffstat.
		n := strings.Split(p, "/")[2]
		w.Header().Set("Location", "https://"+r.Host+readBase+"/diffstat/acme/app:"+n+"%0Dmain?"+r.URL.RawQuery)
		w.WriteHeader(http.StatusFound)
	case "/pullrequests/66/diffstat":
		w.Header().Set("Location", "https://elsewhere.example/2.0/repositories/x")
		w.WriteHeader(http.StatusFound)
	case "/diffstat/acme/app:7\rmain":
		f.page(w, r, []map[string]any{diff("", "a.go"), diff("old/b.go", "new/b.go"), diff("c.go", ""), diff("", "a.go")})
	case "/diffstat/acme/app:99\rmain":
		f.page(w, r, []map[string]any{diff("", "1"), diff("", "2"), diff("", "3"), diff("", "4"), diff("", "5")})
	case "/pipelines":
		// As Bitbucket does: plain parameters filter, a "q" is ignored.
		if r.URL.Query().Has("target.commit.hash") {
			// When Bitbucket first saw the head: 10:30 on its branch (an
			// older run on another branch doesn't count).
			early, late := pipeline(8, "COMPLETED", "SUCCESSFUL", "other"), pipeline(9, "COMPLETED", "SUCCESSFUL", "feat")
			early["created_on"], late["created_on"] = "2026-11-25T09:00:00+00:00", "2026-11-25T10:30:00+00:00"
			if f.noPush {
				f.page(w, r, nil)
				break
			}
			f.page(w, r, []map[string]any{early, late})
			break
		}
		if r.URL.Query().Get("status") == "PENDING" {
			f.page(w, r, []map[string]any{pipeline(5, "PENDING", "", "main"), pipeline(4, "PENDING", "", "dev"), pipeline(3, "COMPLETED", "SUCCESSFUL", "x")})
			break
		}
		f.page(w, r, []map[string]any{
			pipeline(6, "PENDING", "", "main"), pipeline(5, "IN_PROGRESS", "", "main"), pipeline(4, "COMPLETED", "SUCCESSFUL", "main"),
			pipeline(3, "COMPLETED", "STOPPED", "main"), pipeline(2, "COMPLETED", "ERROR", "main"),
			pipeline(1, "COMPLETED", "???", "main"), pipeline(0, "COMPLETED", "SUCCESSFUL", "other"),
		})
	case "/commit/" + head7 + "/pullrequests":
		f.page(w, r, []map[string]any{
			pr(3, "MERGED", alice, "user", map[string]any{"uuid": repoUUID}),
			pr(7, "OPEN", alice, "user", map[string]any{"uuid": repoUUID}),
		})
	case "/commit/ffffffff/pullrequests":
		f.page(w, r, nil)
	case "/commit/" + head7:
		// The commit's own date is old: it must never decide anything.
		fmt.Fprintf(w, `{"hash":%q,"date":"2026-11-25T08:00:00+00:00"}`, full7)
	case "/pullrequests/7":
		part := func(id string, approved bool, state, at string) map[string]any {
			return map[string]any{"user": map[string]any{"uuid": id}, "approved": approved, "state": state, "participated_on": at}
		}
		jsonOut(w, map[string]any{
			"source": map[string]any{"branch": map[string]any{"name": "feat"}, "commit": map[string]any{"hash": head7}},
			"participants": []any{
				part(alice, true, "approved", "2026-11-25T11:00:00+00:00"), // after the commit
				part(bob, true, "approved", "2026-11-25T10:00:00+00:00"),   // after the commit date, before the push
				part(carolUUID, false, "changes_requested", "2026-11-25T11:00:00+00:00"),
				part(carolID, true, "approved", "2026-11-25T11:00:00+00:00"),  // an account ID, not a UUID: names nobody
				part("{dddddddd-dddd-dddd-dddd-dddddddddddd}", false, "", ""), // only looked
			},
		})
	case "/pullrequests/7/comments":
		cm := func(who, body string, deleted bool, updated string) map[string]any {
			return map[string]any{"deleted": deleted, "content": map[string]any{"raw": body}, "user": map[string]any{"uuid": who, "nickname": "nick"}, "created_on": "2026-11-25T10:15:00+00:00", "updated_on": updated}
		}
		f.page(w, r, []map[string]any{cm(alice, "Review on abc: Approve", false, "2026-11-25T10:15:00+00:00"), cm(bob, "gone", true, ""), cm(bob, "ok", false, "2026-11-25T10:16:00+00:00")})
	default:
		return false
	}
	return true
}

func ctxRepo(t *testing.T, f *fake) (*Adapter, string) {
	t.Helper()
	a, _ := setup(t, f)
	r, err := a.Repo(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	return a, r.ID
}

func TestCodehostKit(t *testing.T) {
	t.Parallel()
	codehosttest.Run(t, func(t *testing.T) codehosttest.Fixture {
		f := &fake{
			maxItems:  4,
			repoPerms: []entry{{uuid: alice, perm: "write"}},
		}
		a, _ := setup(t, f)
		return codehosttest.Fixture{
			Host: a, RepoPath: "acme/app", Change: 7, Head: head7, Member: alice, Stranger: bob,
			Missing: "acme/nothing", Many: 99,
			Rename: func(p string) { f.mu.Lock(); f.repoPath = p; f.mu.Unlock() },
		}
	})
}

func TestOpenChanges(t *testing.T) {
	t.Parallel()
	for _, paged := range []int{0, 1} {
		a, id := ctxRepo(t, &fake{pageLen: paged})
		got, err := a.OpenChanges(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 3 { // #10's state is unknown: not open
			t.Fatalf("pageLen %d: %d changes, want 3: %+v", paged, len(got), got)
		}
		c := got[0]
		want := codehost.Change{Number: 7, Ref: "#7", Title: "Change 7", Head: "feat", HeadSHA: head7, Base: "main",
			AuthorID: alice, AuthorLogin: alice, State: codehost.ChangeOpen, WebURL: DefaultWeb + "/acme/app/pull-requests/7",
			Created: c.Created, Updated: c.Updated}
		if c.Created.IsZero() || c.Updated.Sub(c.Created).Round(time.Second) != 90*time.Minute {
			t.Errorf("times: %v %v", c.Created, c.Updated)
		}
		if fmt.Sprint(c) != fmt.Sprint(want) {
			t.Errorf("change = %+v, want %+v", c, want)
		}
		if !got[1].FromFork || !got[1].AuthorIsBot {
			t.Errorf("a fork's app user = %+v: want from a fork, a bot", got[1])
		}
		if !got[2].FromFork || !got[2].Draft {
			t.Errorf("a deleted fork = %+v: want from a fork (never the repository's own), and a draft", got[2])
		}
	}
}

func TestReadsNeedAKnownRepository(t *testing.T) {
	t.Parallel()
	a, _ := setup(t, &fake{})
	ctx := context.Background()
	if _, err := a.OpenChanges(ctx, repoUUID); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("OpenChanges of a repository not read: %v", err)
	}
	if _, err := a.Notes(ctx, repoUUID, 7); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("Notes: %v", err)
	}
	a, id := ctxRepo(t, &fake{})
	if _, err := a.ChangeFiles(ctx, id, 0); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("ChangeFiles(0): %v", err)
	}
	if _, err := a.ChangeFiles(ctx, id, 404); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("ChangeFiles of a change that isn't there: %v", err)
	}
}

func TestChangeFiles(t *testing.T) {
	t.Parallel()
	for _, paged := range []int{0, 1} {
		a, id := ctxRepo(t, &fake{pageLen: paged})
		got, err := a.ChangeFiles(context.Background(), id, 7)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"a.go", "old/b.go", "new/b.go", "c.go"} // a rename counts for both paths, once each
		if !slices.Equal(got.Paths, want) || got.TooMany {
			t.Errorf("pageLen %d: files = %+v, want %v", paged, got, want)
		}
	}
}

// A redirect is followed only on the API itself, so the token never leaves it.
func TestChangeFilesRefusesAnotherHost(t *testing.T) {
	t.Parallel()
	a, id := ctxRepo(t, &fake{})
	if got, err := a.ChangeFiles(context.Background(), id, 66); err == nil {
		t.Errorf("ChangeFiles = %+v, nil; want the redirect refused", got)
	}
	if got, err := a.ChangedPaths(context.Background(), id, 66); err == nil {
		t.Errorf("ChangedPaths = %v, nil; want the redirect refused", got)
	}
}

func TestChangeFilesOverTheLimit(t *testing.T) {
	t.Parallel()
	a, id := ctxRepo(t, &fake{maxItems: 4, pageLen: 2})
	got, err := a.ChangeFiles(context.Background(), id, 99)
	if err != nil || !got.TooMany {
		t.Errorf("files = %+v, %v: want TooMany", got, err)
	}
}

func TestBranchRuns(t *testing.T) {
	t.Parallel()
	f := &fake{}
	a, id := ctxRepo(t, f)
	got, err := a.BranchRuns(context.Background(), id, "main", 10)
	if err != nil {
		t.Fatal(err)
	}
	type st struct {
		s codehost.RunStatus
		r codehost.RunResult
	}
	want := []st{{codehost.RunQueued, ""}, {codehost.RunRunning, ""}, {codehost.RunFinished, codehost.RunPassed},
		{codehost.RunFinished, codehost.RunCancelled}, {codehost.RunFinished, codehost.RunFailed}, {codehost.RunFinished, codehost.RunFailed}}
	if len(got) != len(want) { // the run on another branch is left out
		t.Fatalf("%d runs, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Status != w.s || got[i].Result != w.r || got[i].Kind != codehost.KindCI || got[i].Branch != "main" || got[i].SHA != full7 || got[i].Event != "push" {
			t.Errorf("run %d = %+v, want %v", i, got[i], w)
		}
	}
	few, _ := a.BranchRuns(context.Background(), id, "main", 2)
	if len(few) != 2 {
		t.Errorf("asked for 2, got %d", len(few))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if q := f.queries[len(f.queries)-1]; !strings.Contains(q, "target.ref_name") || !strings.Contains(q, "pagelen=2") {
		t.Errorf("query = %q", q)
	}
}

func TestQueuedRuns(t *testing.T) {
	t.Parallel()
	a, id := ctxRepo(t, &fake{})
	n, err := a.QueuedRuns(context.Background(), id)
	if err != nil || n != 2 { // a run that isn't pending never counts
		t.Errorf("QueuedRuns = %d, %v, want 2", n, err)
	}
}

func TestChangeForCommit(t *testing.T) {
	t.Parallel()
	a, id := ctxRepo(t, &fake{})
	ctx := context.Background()
	c, err := a.ChangeForCommit(ctx, id, head7)
	if err != nil || c.Number != 7 || c.State != codehost.ChangeOpen {
		t.Errorf("change = %+v, %v: want the open #7, not the merged #3", c, err)
	}
	if _, err := a.ChangeForCommit(ctx, id, "ffffffff"); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("a commit in no change: %v", err)
	}
	if _, err := a.ChangeForCommit(ctx, id, "../x"); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("a bad hash: %v", err)
	}
}

func TestReviews(t *testing.T) {
	t.Parallel()
	a, id := ctxRepo(t, &fake{})
	got, err := a.Reviews(context.Background(), id, 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("reviews = %+v, want 3 (a reviewer who only looked gives none)", got)
	}
	if got[0].AccountID != alice || got[0].Verdict != codehost.Approve || got[0].SHA != full7 {
		t.Errorf("an approval after the head commit = %+v: want it on the full head", got[0])
	}
	if got[1].AccountID != bob || got[1].Verdict != codehost.Approve || got[1].SHA != "" {
		t.Errorf("an approval before the head commit = %+v: want no commit", got[1])
	}
	if got[2].Verdict != codehost.RequestChanges || got[2].AccountID != carolUUID {
		t.Errorf("changes requested = %+v", got[2])
	}
}

// The head commit's date (08:00) is older than every approval, but Bitbucket
// first saw the head at 10:30: an approval at 10:00 must not count for it,
// and with no known push time none does.
func TestReviewsIgnoreTheCommitDate(t *testing.T) {
	t.Parallel()
	a, id := ctxRepo(t, &fake{noPush: true})
	got, err := a.Reviews(context.Background(), id, 7)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range got {
		if r.SHA != "" {
			t.Errorf("review %+v has a commit though the push time is unknown", r)
		}
	}
}

func TestNotes(t *testing.T) {
	t.Parallel()
	a, id := ctxRepo(t, &fake{})
	got, err := a.Notes(context.Background(), id, 7)
	if err != nil || len(got) != 2 || got[0].AccountID != alice || got[0].Body != "Review on abc: Approve" || got[1].Body != "ok" || got[0].At.IsZero() {
		t.Errorf("notes = %+v, %v: want the two that aren't deleted", got, err)
	}
	if len(got) == 2 && (got[0].Login != "nick" || !got[0].Unedited || got[1].Unedited) {
		t.Errorf("notes = %+v: want who wrote them, and only the second one edited", got)
	}
	a, id = ctxRepo(t, &fake{maxItems: 2})
	if _, err := a.Notes(context.Background(), id, 7); !errors.Is(err, errTooMany) {
		t.Errorf("more notes than are read = %v: want an error, not a shorter list", err)
	}
}

func TestMergeIsNotBuilt(t *testing.T) {
	t.Parallel()
	a := New(Config{})
	if err := a.Merge(context.Background(), repoUUID, 7, full7); !errors.Is(err, codehost.ErrUnsupported) {
		t.Errorf("Merge = %v", err)
	}
}

func TestDocsPageExists(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat(filepath.Join("..", "..", "..", Spec().Docs)); err != nil {
		t.Errorf("Spec().Docs %q: %v", Spec().Docs, err)
	}
}

func jsonOut(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }

// A signed-in person is matched by one ID: the UUID a sign-in gives
// (Identity.ID) is the ID read for their own pull request, their review and
// their comment, and Role answers for it, whatever account ID or nickname
// Bitbucket also writes. An answer without a valid UUID names nobody.
func TestSignedInPersonMatchesByUUID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	si, _ := signInSetup(t, &signInFake{user: userAnswer(`{"type":"user","uuid":"` + alice + `","nickname":"alice-n","account_id":"` + carolID + `"}`)})
	me, err := si.Identity(ctx, accessTok)
	if err != nil {
		t.Fatal(err)
	}

	a, id := ctxRepo(t, &fake{repoPerms: []entry{{uuid: alice, perm: "write"}}})
	changes, err := a.OpenChanges(ctx, id)
	if err != nil || len(changes) == 0 {
		t.Fatalf("changes: %+v, %v", changes, err)
	}
	if changes[0].AuthorID != me.ID {
		t.Errorf("change author ID %q, want the sign-in's %q", changes[0].AuthorID, me.ID)
	}
	reviews, err := a.Reviews(ctx, id, 7)
	if err != nil || len(reviews) == 0 || reviews[0].AccountID != me.ID {
		t.Errorf("review by %+v, %v: want the sign-in's ID %q", reviews, err, me.ID)
	}
	notes, err := a.Notes(ctx, id, 7)
	if err != nil || len(notes) == 0 || notes[0].AccountID != me.ID {
		t.Errorf("note by %+v, %v: want the sign-in's ID %q", notes, err, me.ID)
	}
	if role, err := a.Role(ctx, id, me.ID); err != nil || role != codehost.RoleMember {
		t.Errorf("Role for the sign-in's ID = %q, %v", role, err)
	}

	// The login shown is the one a sign-in shows, and the ID stays the UUID
	// even when the account ID and the nickname are there too.
	var p prJSON
	if err := json.Unmarshal([]byte(`{"id":4,"author":{"uuid":"`+alice+`","account_id":"`+carolID+`","nickname":"alice-n","type":"user"}}`), &p); err != nil {
		t.Fatal(err)
	}
	c, _ := a.change(p)
	if c.AuthorID != me.ID || c.AuthorLogin != me.Login {
		t.Errorf("author %q (%q), want %q (%q)", c.AuthorID, c.AuthorLogin, me.ID, me.Login)
	}
	// No valid UUID: nobody.
	for _, bad := range []string{"", carolID, "alice", "{x}"} {
		p.Author.UUID = bad
		if c, _ := a.change(p); c.AuthorID != "" {
			t.Errorf("author UUID %q gave ID %q, want none", bad, c.AuthorID)
		}
	}
}
