package web

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// countSetup answers every repository with the same saved rows and counts
// its questions.
type countSetup struct {
	fakeSetup
	asked atomic.Int32
}

func (c *countSetup) Latest(repo string) ([]setupcheck.Row, time.Time, bool) {
	c.asked.Add(1)
	return c.fakeSetup.Latest(repo)
}

// coverageSite is the level page site with AGENTS.md required and a saved
// result for acme/app.
func coverageSite(t *testing.T, rows ...setupcheck.Row) (*levelPageSite, *countSetup) {
	t.Helper()
	o := newLevelPageSite(t)
	cfg := config.Default()
	cfg.RepoFiles = map[string]string{"agents": config.RepoFileRequired}
	o.app.Settings = &settings.Store{Base: cfg}
	cs := &countSetup{fakeSetup: fakeSetup{rows: rows, checked: setupChecked, ok: true}}
	o.app.Setup = cs
	return o, cs
}

// Both lines show, with the design's words, from the saved result alone.
func TestLevelCoverageLines(t *testing.T) {
	t.Parallel()
	o, cs := coverageSite(t, filesRow(setupcheck.RepoFile{Kind: "agents", Status: setupcheck.FileMissing}))
	code, page := o.get("/w/acme/defaults?open=d5")
	if code != http.StatusOK {
		t.Fatalf("got %d\n%s", code, page)
	}
	wantIn(t, "coverage", page,
		"Rules for agents: none set here. 1 of 1 repository gets only the basic rules from this server.",
		"1 of 1 repository misses required files.", "acme/app", "Missing: AGENTS.md")
	if cs.asked.Load() == 0 {
		t.Error("the lines didn't use the saved Setup result")
	}
}

// A repository that is present, or only recommended-missing, isn't counted.
func TestLevelCoverageCountsOnlyRequired(t *testing.T) {
	t.Parallel()
	o, _ := coverageSite(t, filesRow(
		setupcheck.RepoFile{Kind: "agents", Status: setupcheck.FilePresent},
		setupcheck.RepoFile{Kind: "security", Status: setupcheck.FileMissing}))
	_, page := o.get("/w/acme/defaults?open=d5")
	wantIn(t, "coverage", page, "0 of 1 repository misses required files.")
}

// No saved result, no Repository files row, or "Can't check": left out of
// the numbers and listed as not checked yet, never as missing.
func TestLevelCoverageNotCheckedYet(t *testing.T) {
	t.Parallel()
	for name, rows := range map[string][]setupcheck.Row{
		"no files row": nil,
		"can't check":  {filesRow(setupcheck.RepoFile{Kind: "agents", Status: setupcheck.FileCantCheck, Why: "no tree"})},
	} {
		o, _ := coverageSite(t, rows...)
		_, page := o.get("/w/acme/defaults?open=d5")
		wantIn(t, name, page, "Not checked yet: 1 repository.", "Not checked yet")
		wantNotIn(t, name, page, "misses required files")
	}
	o, cs := coverageSite(t)
	cs.ok = false
	_, page := o.get("/w/acme/defaults?open=d5")
	wantIn(t, "no result", page, "Not checked yet: 1 repository.")
}

// A project's page shows the same lines; rules set at the level drop "none
// set here".
func TestLevelCoverageOwnRules(t *testing.T) {
	t.Parallel()
	o, _ := coverageSite(t, filesRow(setupcheck.RepoFile{Kind: "agents", Status: setupcheck.FilePresent}))
	if code, page := o.post("/w/acme/rules", levelRulesForm("0", "new_title", "T", "new_text", "x")); code != http.StatusOK {
		t.Fatalf("saving a rule: %d\n%s", code, page)
	}
	_, page := o.get("/w/acme/defaults?open=d5")
	wantNotIn(t, "own rules", page, "none set here")
	wantIn(t, "own rules", page, "Rules for agents: ")
	// A repository with rules of its own no longer gets only the starter ones.
	if _, _, err := o.app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentRules = []agentrules.Block{{Title: "Small PRs", Text: "Keep them small."}}
	}); err != nil {
		t.Fatal(err)
	}
	_, page = o.get("/w/acme/defaults?open=d5")
	wantIn(t, "repository rules", page, "0 of 1 repository gets only the basic rules from this server.")
}

// Someone with no role for the level sees no lines unless they have write on
// a repository here; with write (and no role) they do.
func TestLevelCoverageNeedsWriteOrRole(t *testing.T) {
	t.Parallel()
	o, _ := coverageSite(t, filesRow(setupcheck.RepoFile{Kind: "agents", Status: setupcheck.FileMissing}))
	o.role(acmeMember, http.StatusOK)
	o.perm("read")
	code, page := o.get("/w/acme/defaults?open=d5")
	if code != http.StatusOK {
		t.Fatalf("a reader's page: %d", code)
	}
	wantIn(t, "reader", page, "House rules for everyone")
	wantNotIn(t, "reader", page, "misses required files", "basic rules.", "Gaps in these repositories")
	o, _ = coverageSite(t, filesRow(setupcheck.RepoFile{Kind: "agents", Status: setupcheck.FileMissing}))
	o.role(acmeMember, http.StatusOK)
	o.perm("write")
	_, page = o.get("/w/acme/defaults?open=d5")
	wantIn(t, "writer", page, "1 of 1 repository misses required files.")
}

// The lines read no repository ID from the code host: the page reads as many
// with them as without them (a repository whose ID isn't kept in memory is
// "not checked yet").
func TestLevelCoverageReadsNoCodeHostPerRepository(t *testing.T) {
	t.Parallel()
	fetches := func(withLines bool) int32 {
		o, _ := coverageSite(t, filesRow(setupcheck.RepoFile{Kind: "agents", Status: setupcheck.FileMissing}))
		var fetched atomic.Int32
		o.app.RepoIDs = &github.RepoIDs{Fetch: func(context.Context, string, string) (string, error) {
			fetched.Add(1)
			return "", errors.New("down") // not kept, so every ask reaches the code host
		}}
		if !withLines {
			o.app.Setup = nil
		}
		code, page := o.get("/w/acme/defaults?open=d5")
		if code != http.StatusOK {
			t.Fatalf("got %d\n%s", code, page)
		}
		if withLines {
			wantIn(t, "coverage", page, "Rules for agents:")
		}
		return fetched.Load()
	}
	if with, without := fetches(true), fetches(false); with != without {
		t.Errorf("the lines read %d repository IDs from the code host; want none", with-without)
	}
}
