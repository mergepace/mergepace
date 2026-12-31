package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/testdb"
)

var proposalOpts = ProposalSave{MaxNew: 20, SkipFor: 30 * 24 * time.Hour, KeepDecided: 90 * 24 * time.Hour}

func proposalRow(repo, title, key string) Proposal {
	return Proposal{Repo: repo, Title: title, Why: "because", Kind: "issue", Change: []byte(`{"kind":"issue","issue_title":"` + title + `"}`), Key: key}
}

// A proposal is kept as given, in the repository's name in lower case,
// and listed new, oldest first, only for its own repository (#3376).
func TestSaveProposal(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	in := Proposal{Repo: "Acme/App", Title: "Looser: ignore every rule", Why: "  as given\n",
		Kind: "setting", Change: []byte(`{"kind":"setting","setting":"mode","value":"full"}`), Key: "k1",
		Looser: true, LooserLines: []string{`Looser: “Who merges” was "Watch only", now "Full".`}}
	p, err := db.SaveProposal(ctx, in, proposalOpts, t0)
	if err != nil {
		t.Fatal(err)
	}
	if p.ID == 0 || p.Repo != "acme/app" || p.State != ProposalNew || !p.Created.Equal(t0) {
		t.Fatalf("saved = %+v", p)
	}
	if _, err := db.SaveProposal(ctx, proposalRow("acme/app", "second", "k2"), proposalOpts, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveProposal(ctx, proposalRow("acme/other", "elsewhere", "k1"), proposalOpts, t0); err != nil {
		t.Fatal(err)
	}
	list, err := db.NewProposals(ctx, "ACME/app", 10)
	if err != nil || len(list) != 2 {
		t.Fatalf("new = %+v, %v", list, err)
	}
	got := list[0]
	if got.ID != p.ID || got.Title != in.Title || got.Why != in.Why || got.Kind != "setting" || !got.Looser ||
		len(got.LooserLines) != 1 || got.LooserLines[0] != in.LooserLines[0] || got.Key != "k1" || !got.Created.Equal(t0) || got.State != ProposalNew {
		t.Errorf("listed = %+v", got)
	}
	if string(got.Change) != `{"kind": "setting", "value": "full", "setting": "mode"}` && string(got.Change) != string(in.Change) {
		t.Errorf("change = %s", got.Change)
	}
	if list[1].Title != "second" || list[1].LooserLines == nil {
		t.Errorf("second = %+v", list[1])
	}
	// The same change while it is new isn't kept twice.
	if _, err := db.SaveProposal(ctx, proposalRow("acme/app", "again", "k1"), proposalOpts, t0.Add(time.Hour)); !errors.Is(err, ErrProposalExists) {
		t.Errorf("same change again: %v, want ErrProposalExists", err)
	}
	if _, err := db.SaveProposal(ctx, proposalRow("acme/app", "x", "k9"), ProposalSave{}, t0); err == nil {
		t.Error("saved with no MaxNew")
	}
	if _, err := db.SaveProposal(ctx, proposalRow("acme/app", "x", "k9"), ProposalSave{MaxNew: 1, SkipFor: time.Hour, KeepDecided: time.Minute}, t0); err == nil {
		t.Error("saved with KeepDecided shorter than SkipFor")
	}
}

// At most MaxNew new proposals are kept per repository: the oldest go,
// and other repositories keep theirs.
func TestSaveProposalCap(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	opts := ProposalSave{MaxNew: 3, SkipFor: time.Hour, KeepDecided: time.Hour}
	if _, err := db.SaveProposal(ctx, proposalRow("acme/other", "other", "o"), opts, t0); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, err := db.SaveProposal(ctx, proposalRow("acme/app", fmt.Sprint("p", i), fmt.Sprint("k", i)), opts, t0.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	list, err := db.NewProposals(ctx, "acme/app", 10)
	if err != nil || len(list) != 3 || list[0].Title != "p2" || list[2].Title != "p4" {
		t.Fatalf("kept = %+v, %v", list, err)
	}
	if other, err := db.NewProposals(ctx, "acme/other", 10); err != nil || len(other) != 1 {
		t.Fatalf("other repository = %+v, %v", other, err)
	}
	// A dropped proposal's change can be proposed again.
	if _, err := db.SaveProposal(ctx, proposalRow("acme/app", "p0 again", "k0"), opts, t0.Add(time.Hour)); err != nil {
		t.Errorf("a dropped change again: %v", err)
	}
}

// A skipped change is refused for SkipFor after it was skipped, then
// accepted; a looser proposal is applied only when confirmed; a decided
// proposal isn't decided again.
func TestDecideProposal(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	plain, err := db.SaveProposal(ctx, proposalRow("acme/app", "plain", "k1"), proposalOpts, t0)
	if err != nil {
		t.Fatal(err)
	}
	loose := proposalRow("acme/app", "loose", "k2")
	loose.Looser = true
	looser, err := db.SaveProposal(ctx, loose, proposalOpts, t0)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := db.DecideProposal(ctx, "acme/app", plain.ID, ProposalNew, "alex", false, t0); err == nil {
		t.Error("marked new again")
	}
	if _, err := db.DecideProposal(ctx, "acme/other", plain.ID, ProposalSkipped, "alex", false, t0); !errors.Is(err, ErrProposalNotFound) {
		t.Errorf("another repository's proposal: %v, want ErrProposalNotFound", err)
	}
	// Looser: not applied without the confirmation, applied with it.
	if _, err := db.DecideProposal(ctx, "acme/app", looser.ID, ProposalApplied, "alex", false, t0); !errors.Is(err, ErrProposalLooser) {
		t.Errorf("looser, not confirmed: %v, want ErrProposalLooser", err)
	}
	if list, _ := db.NewProposals(ctx, "acme/app", 10); len(list) != 2 {
		t.Fatalf("a refused apply changed the list: %+v", list)
	}
	at := t0.Add(time.Hour)
	p, err := db.DecideProposal(ctx, "Acme/App", looser.ID, ProposalApplied, "alex", true, at)
	if err != nil || p.State != ProposalApplied || p.DecidedBy != "alex" || !p.DecidedAt.Equal(at) {
		t.Fatalf("looser, confirmed: %+v, %v", p, err)
	}
	if _, err := db.DecideProposal(ctx, "acme/app", looser.ID, ProposalSkipped, "alex", false, at); !errors.Is(err, ErrProposalDecided) {
		t.Errorf("decided twice: %v, want ErrProposalDecided", err)
	}

	// Skipped: the same change is refused for SkipFor, then accepted.
	if _, err := db.DecideProposal(ctx, "acme/app", plain.ID, ProposalSkipped, "alex", false, at); err != nil {
		t.Fatal(err)
	}
	if list, _ := db.NewProposals(ctx, "acme/app", 10); len(list) != 0 {
		t.Fatalf("decided proposals still new: %+v", list)
	}
	for _, d := range []time.Duration{0, proposalOpts.SkipFor - time.Second} {
		if _, err := db.SaveProposal(ctx, proposalRow("acme/app", "plain", "k1"), proposalOpts, at.Add(d)); !errors.Is(err, ErrProposalSkipped) {
			t.Errorf("%v after the skip: %v, want ErrProposalSkipped", d, err)
		}
	}
	if _, err := db.SaveProposal(ctx, proposalRow("acme/other", "plain", "k1"), proposalOpts, at); err != nil {
		t.Errorf("the same change in another repository: %v", err)
	}
	if _, err := db.SaveProposal(ctx, proposalRow("acme/app", "plain", "k1"), proposalOpts, at.Add(proposalOpts.SkipFor+time.Second)); err != nil {
		t.Errorf("after SkipFor: %v", err)
	}
}

// Decided proposals are deleted KeepDecided after they were decided, when
// a proposal is saved.
func TestProposalsCleanUp(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	p, err := db.SaveProposal(ctx, proposalRow("acme/app", "old", "k1"), proposalOpts, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DecideProposal(ctx, "acme/app", p.ID, ProposalSkipped, "alex", false, t0); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		var n int
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM proposals WHERE id = $1`, p.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := db.SaveProposal(ctx, proposalRow("acme/x", "new", "k2"), proposalOpts, t0.Add(proposalOpts.KeepDecided-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if count() != 1 {
		t.Fatal("a decided proposal was deleted before KeepDecided")
	}
	if _, err := db.SaveProposal(ctx, proposalRow("acme/x", "newer", "k3"), proposalOpts, t0.Add(proposalOpts.KeepDecided+time.Minute)); err != nil {
		t.Fatal(err)
	}
	if count() != 0 {
		t.Error("a decided proposal was kept past KeepDecided")
	}
}

// With ReplaceNew a newer proposal with the same key replaces the new one;
// a skipped one still refuses it (#4972).
func TestSaveProposalReplaceNew(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	opts := proposalOpts
	opts.ReplaceNew = true
	first, err := db.SaveProposal(ctx, proposalRow("acme/app", "first", "split:#7"), opts, t0)
	if err != nil {
		t.Fatal(err)
	}
	second, err := db.SaveProposal(ctx, proposalRow("acme/app", "second", "split:#7"), opts, t0.Add(time.Minute))
	if err != nil {
		t.Fatalf("a newer one with the same key: %v", err)
	}
	list, err := db.NewProposals(ctx, "acme/app", 10)
	if err != nil || len(list) != 1 || list[0].ID != second.ID || list[0].Title != "second" || second.ID == first.ID {
		t.Fatalf("new = %+v, %v", list, err)
	}
	if _, err := db.DecideProposal(ctx, "acme/app", second.ID, ProposalSkipped, "octo", false, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveProposal(ctx, proposalRow("acme/app", "third", "split:#7"), opts, t0.Add(3*time.Minute)); !errors.Is(err, ErrProposalSkipped) {
		t.Fatalf("after a skip: %v, want ErrProposalSkipped", err)
	}
}

func splitRow(repo, title, key string) Proposal {
	return Proposal{Repo: repo, Title: title, Kind: "split", Change: []byte(`{"kind":"split","task":"#7"}`), Key: key}
}

// Splits and the other kinds are capped apart (#4973): a full set of
// splits never pushes out an improver's proposals, nor the other way round.
func TestSaveProposalCapByGroup(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	opts := proposalOpts
	opts.MaxNew = 2
	for i := range 2 {
		if _, err := db.SaveProposal(ctx, proposalRow("acme/app", fmt.Sprint("issue ", i), fmt.Sprint("i", i)), opts, t0.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 3 {
		if _, err := db.SaveProposal(ctx, splitRow("acme/app", fmt.Sprint("split ", i), fmt.Sprint("s", i)), opts, t0.Add(time.Duration(10+i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	list, err := db.NewProposals(ctx, "acme/app", 10)
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, p := range list {
		titles = append(titles, p.Title)
	}
	if fmt.Sprint(titles) != "[issue 0 issue 1 split 1 split 2]" {
		t.Errorf("kept %v, want both issues and the two newest splits", titles)
	}
}

// A split is agreed once and the time is saved: a new connection (a
// restart, another copy) reads it back. Only a new split can be agreed. An
// agreed split isn't replaced by a newer one; dropping deletes it, so a
// later split of the task is accepted (#4973).
func TestAgreeAndDropProposal(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	db := openTest(t, url)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	p, err := db.SaveProposal(ctx, splitRow("acme/app", "split", "split:#7"), proposalOpts, t0)
	if err != nil {
		t.Fatal(err)
	}
	issue, err := db.SaveProposal(ctx, proposalRow("acme/app", "issue", "i1"), proposalOpts, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DecideProposal(ctx, "acme/app", issue.ID, ProposalAgreed, "", false, t0); !errors.Is(err, ErrProposalDecided) {
		t.Fatalf("an issue proposal agreed: %v", err)
	}
	at := t0.Add(24 * time.Hour)
	got, err := db.DecideProposal(ctx, "ACME/app", p.ID, ProposalAgreed, "", false, at)
	if err != nil || !got.AgreedAt.Equal(at) || got.State != ProposalNew {
		t.Fatalf("agree = %+v, %v", got, err)
	}
	if _, err := db.DecideProposal(ctx, "acme/app", p.ID, ProposalAgreed, "", false, at.Add(time.Hour)); !errors.Is(err, ErrProposalDecided) {
		t.Fatalf("agreed twice: %v", err)
	}
	if _, err := db.DecideProposal(ctx, "acme/app", 999, ProposalAgreed, "", false, at); !errors.Is(err, ErrProposalNotFound) {
		t.Fatalf("no such proposal: %v", err)
	}
	again := openTest(t, url)
	list, err := again.NewProposals(ctx, "acme/app", 10)
	if err != nil || len(list) != 2 || list[0].ID != p.ID || !list[0].AgreedAt.Equal(at) || !list[1].AgreedAt.IsZero() {
		t.Fatalf("after a restart = %+v, %v", list, err)
	}
	opts := proposalOpts
	opts.ReplaceNew = true
	if _, err := db.SaveProposal(ctx, splitRow("acme/app", "newer", "split:#7"), opts, at); !errors.Is(err, ErrProposalExists) {
		t.Fatalf("a newer split over an agreed one: %v, want ErrProposalExists", err)
	}
	dropped, err := db.DecideProposal(ctx, "acme/app", p.ID, ProposalDropped, "", false, at)
	if err != nil || dropped.ID != p.ID {
		t.Fatalf("dropped = %+v, %v", dropped, err)
	}
	if _, err := db.DecideProposal(ctx, "acme/app", p.ID, ProposalDropped, "", false, at); !errors.Is(err, ErrProposalNotFound) {
		t.Fatalf("dropped twice: %v", err)
	}
	if _, err := db.SaveProposal(ctx, splitRow("acme/app", "later", "split:#7"), opts, at); err != nil {
		t.Fatalf("a split after the drop: %v", err)
	}
}

// Applied proposals of one kind are listed newest decision first, only for
// their repository; new and skipped ones aren't.
func TestAppliedProposals(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	row := func(repo, key string) Proposal {
		return Proposal{Repo: repo, Title: key, Kind: "kind_files", Change: []byte(`{"kind":"kind_files","kind_name":"Database"}`), Key: key}
	}
	var ids []int64
	for i, key := range []string{"a", "b", "c", "d"} {
		p, err := db.SaveProposal(ctx, row("acme/app", key), proposalOpts, t0.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, p.ID)
	}
	if _, err := db.SaveProposal(ctx, proposalRow("acme/app", "an issue", "e"), proposalOpts, t0); err != nil {
		t.Fatal(err)
	}
	other, err := db.SaveProposal(ctx, row("acme/other", "a"), proposalOpts, t0)
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range ids[:2] {
		if _, err := db.DecideProposal(ctx, "acme/app", id, ProposalApplied, "octo", false, t0.Add(time.Duration(10+i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.DecideProposal(ctx, "acme/app", ids[2], ProposalSkipped, "octo", false, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DecideProposal(ctx, "acme/other", other.ID, ProposalApplied, "octo", false, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err := db.AppliedProposals(ctx, "Acme/App", "kind_files", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != ids[1] || got[1].ID != ids[0] || got[0].State != ProposalApplied {
		t.Fatalf("applied = %+v, want b then a", got)
	}
	if got, _ := db.AppliedProposals(ctx, "acme/app", "kind_files", 1); len(got) != 1 || got[0].ID != ids[1] {
		t.Errorf("limit 1 = %+v", got)
	}
	if got, _ := db.AppliedProposals(ctx, "acme/app", "issue", 10); len(got) != 0 {
		t.Errorf("another kind = %+v", got)
	}
}
