package web

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/repofiles"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

func filesRow(files ...setupcheck.RepoFile) setupcheck.Row {
	return setupcheck.Row{Key: setupcheck.KeyRepoFiles, State: setupcheck.Optional, Title: "Repository files",
		Detail: "looking", Files: &setupcheck.RepoFilesFound{Kinds: files}}
}

func file(kind, status string) setupcheck.RepoFile {
	return setupcheck.RepoFile{Kind: kind, Status: status}
}

func TestRepoFilesStepWords(t *testing.T) {
	t.Parallel()
	vendor := setupcheck.RepoFile{Kind: "agents", Status: setupcheck.FileMissing, Vendor: []string{"CLAUDE.md"}}
	cases := []struct {
		name   string
		view   repoFilesView
		row    setupcheck.Row
		want   []string
		not    []string
		clean  bool
		exactl string
	}{
		{name: "recommended ones missing", row: filesRow(file("agents", "present"), file("contributing", "missing"),
			file("security", "missing"), file("editorconfig", "missing")),
			exactl: "3 recommended files missing: CONTRIBUTING.md, SECURITY.md, .editorconfig."},
		{name: "one missing", row: filesRow(file("contributing", "missing")), exactl: "1 recommended file missing: CONTRIBUTING.md."},
		{name: "required by a level", view: repoFilesView{Levels: map[string]string{"agents": "required"},
			By: map[string]string{"agents": "organization fabrikam"}},
			row: filesRow(file("agents", "missing"), file("readme", "present")), exactl: "AGENTS.md is required by organization fabrikam."},
		{name: "required with no level named", view: repoFilesView{Levels: map[string]string{"security": "required"}},
			row: filesRow(file("security", "missing")), want: []string{"SECURITY.md is required by this repository's settings."}},
		{name: "only vendor files", row: filesRow(vendor),
			exactl: "Only some agents read CLAUDE.md. Add AGENTS.md so every agent reads the same."},
		{name: "can't check, never missing", row: filesRow(setupcheck.RepoFile{Kind: "gitignore_secrets", Status: setupcheck.FileCantCheck,
			Why: "the .gitignore couldn't be read"}), exactl: "Can't check: the .gitignore couldn't be read.", not: []string{"missing"}},
		{name: "all present", row: filesRow(file("agents", "present"), file("readme", "present")), clean: true,
			exactl: "✓ All the files agents and people rely on are here."},
		{name: "off kinds aren't listed", view: repoFilesView{Levels: map[string]string{"contributing": "off", "license": "off"}},
			row: filesRow(file("contributing", "missing"), file("license", setupcheck.FileCantCheck), file("readme", "present")), clean: true,
			exactl: "✓ All the files agents and people rely on are here."},
		{name: "settings unread", view: repoFilesView{Unread: "the settings couldn't be read. Reload to try again"},
			row: filesRow(file("contributing", "missing")), exactl: "Can't check: the settings couldn't be read. Reload to try again."},
	}
	for _, c := range cases {
		got, clean := c.view.text(c.row)
		if c.exactl != "" && got != c.exactl {
			t.Errorf("%s: %q, want %q", c.name, got, c.exactl)
		}
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q lacks %q", c.name, got, w)
			}
		}
		for _, n := range c.not {
			if strings.Contains(got, n) {
				t.Errorf("%s: %q has %q", c.name, got, n)
			}
		}
		if clean != c.clean {
			t.Errorf("%s: clean = %v, want %v", c.name, clean, c.clean)
		}
	}
}

// The step is optional and last-but-one: it never changes whether Setup is
// done, and only shows once the checker has looked.
func TestRepoFilesStepNeverHoldsSetupOpen(t *testing.T) {
	t.Parallel()
	base := []setupcheck.Row{
		{Key: setupcheck.KeyInstalled, State: setupcheck.Done},
		{Key: setupcheck.KeyTaskLabel, State: setupcheck.Done},
		{Key: setupcheck.KeyRequired, State: setupcheck.Done},
		{Key: setupcheck.KeyAgent, State: setupcheck.Done},
		{Key: keyAgentsTakeTasks, State: setupcheck.Done},
	}
	without := flowOf(base, true)
	with := flowOf(append(append([]setupcheck.Row{}, base...), filesRow(file("contributing", "missing"))), true)
	if len(with.Flow) != len(without.Flow)+1 {
		t.Fatalf("%d steps with the row, %d without", len(with.Flow), len(without.Flow))
	}
	st := with.Flow[len(with.Flow)-2]
	if st.Title != "Repository files" || !st.Optional || st.Done {
		t.Fatalf("step %+v: want an optional to-do step before the last", st)
	}
	if with.AllDone() != without.AllDone() {
		t.Errorf("AllDone %v with the step, %v without", with.AllDone(), without.AllDone())
	}
}

// The server's file decides when no levels are read, and a kind it requires
// is named as required by the server.
func TestRepoFilesInForceFromTheServerFile(t *testing.T) {
	t.Parallel()
	c := config.Default()
	c.RepoFiles = map[string]string{"agents": "required", "license": "off"}
	s := &Server{Config: c, Settings: &settings.Store{Base: c}}
	v := s.repoFilesInForce(context.Background(), "acme/app")
	if v.Unread != "" || v.level("agents") != "required" || v.level("license") != "off" || v.level("readme") != "recommended" {
		t.Fatalf("view %+v", v)
	}
	if v.By["agents"] != "this server" {
		t.Errorf("agents required by %q, want this server", v.By["agents"])
	}
	got, _ := v.text(filesRow(file("agents", "missing")))
	if got != "AGENTS.md is required by this server." {
		t.Errorf("text %q", got)
	}
}

// The step shows the .gitignore kind from what the git host read: present
// with the secret lines, missing without, and can't check when unreadable.
func TestSetupRepoFilesTellsTheGitignore(t *testing.T) {
	t.Parallel()
	s := &Server{Config: config.Default(), Settings: &settings.Store{Base: config.Default()}}
	cases := []struct {
		name string
		read setupcheck.GitignoreRead
		err  error
		want repofiles.Status
	}{
		{"covers secrets", setupcheck.GitignoreRead{Found: true, Body: []byte(".env*\n*.pem\nid_rsa\n*.key\n"), ETag: `"a"`}, nil, repofiles.Present},
		{"no lines for secrets", setupcheck.GitignoreRead{Found: true, Body: []byte("node_modules/\n"), ETag: `"b"`}, nil, repofiles.Missing},
		{"no file", setupcheck.GitignoreRead{}, nil, repofiles.Missing},
		{"unreadable", setupcheck.GitignoreRead{}, errors.New("host down"), repofiles.CantCheck},
	}
	for _, c := range cases {
		check := s.SetupRepoFiles(integration.Spec{}, nil, func(context.Context, string, string) (setupcheck.GitignoreRead, error) { return c.read, c.err }, nil)
		var got repofiles.Status
		found := false
		for _, r := range check(context.Background(), "acme/app", 1) {
			if r.Kind == "gitignore_secrets" {
				got, found = r.Status, true
			}
		}
		if !found || got != c.want {
			t.Errorf("%s: kind found %v, status %v, want %v", c.name, found, got, c.want)
		}
	}
}

// With no default branch known from the board, CI isn't asked and the
// answer is can't check, never a push to some other branch counted.
func TestSetupRepoFilesDoesNotAskCIWithoutTheDefaultBranch(t *testing.T) {
	t.Parallel()
	s := &Server{Config: config.Default(), Settings: &settings.Store{Base: config.Default()}}
	asked := 0
	check := s.SetupRepoFiles(integration.Spec{}, nil, nil, func(context.Context, string, string, time.Time) (bool, bool) { asked++; return true, true })
	for _, r := range check(context.Background(), "acme/app", 1) {
		if r.Kind == "ci_tests" && r.Status != repofiles.CantCheck {
			t.Errorf("ci_tests %v, want can't check", r.Status)
		}
	}
	if asked != 0 {
		t.Errorf("CI asked %d times without a default branch", asked)
	}
}

// #963: what the repository's file says that doesn't count there comes
// first, also when the levels can't be read.
func TestRepoFilesStepSaysWhatDoesntCount(t *testing.T) {
	t.Parallel()
	v := repoFilesView{Refused: []string{config.RepoAppErrorsOrgsRefused}}
	got, clean := v.text(filesRow(file("readme", "present")))
	if got != config.RepoAppErrorsOrgsRefused || clean {
		t.Errorf("text %q, clean %v", got, clean)
	}
	v.Unread = "the settings couldn't be read. Reload to try again"
	if got, _ = v.text(filesRow(file("readme", "present"))); !strings.HasPrefix(got, config.RepoAppErrorsOrgsRefused+" Can't check:") {
		t.Errorf("unread: %q", got)
	}
}
