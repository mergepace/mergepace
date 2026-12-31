package settings

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

func TestSuggestBranch(t *testing.T) {
	t.Parallel()
	long := "Add a very long title that goes on and on for far more than forty characters"
	for _, c := range []struct {
		name, task, title string
		paths             []string
		tier              string
		branch, typ       string
	}{
		{"bug", "#3331", "Bug: Approved PRs unmerged", []string{"a.go"}, "", "fix/3331-approved-prs-unmerged", "fix"},
		{"docs bug", "#7", "Bug: docs wrong about claims", []string{"docs/a.md"}, "", "docs/7-docs-wrong-about-claims", "docs"},
		{"docs title", "#3258", "Docs: Other agents usage", nil, "", "docs/3258-other-agents-usage", "docs"},
		{"docs only light", "#8", "Explain claims", []string{"docs/a.md", "docs/b/c.md"}, "light", "docs/8-explain-claims", "docs"},
		{"docs only standard", "#8", "Explain claims", []string{"docs/a.md"}, "", "feat/8-explain-claims", "feat"},
		{"tests only", "#9", "Cover the router", []string{"internal/route/a_test.go"}, "", "test/9-cover-the-router", "test"},
		{"ci only", "#10", "Faster CI", []string{".github/workflows/ci.yml"}, "", "ci/10-faster-ci", "ci"},
		{"polish", "#3247", "Polish: deep test follow-ups", []string{"a.go"}, "", "chore/3247-deep-test-follow-ups", "chore"},
		{"other", "#326", "Branch names", []string{"a.go"}, "", "feat/326-branch-names", "feat"},
		{"idea prefix dropped", "#5", "Idea: Dark mode", nil, "", "feat/5-dark-mode", "feat"},
		{"only symbols", "#11", "???", nil, "", "feat/11", "feat"},
		{"no title", "#12", "", nil, "", "feat/12", "feat"},
		{"long cut at dash", "#13", long, nil, "", "feat/13-add-a-very-long-title", "feat"},
		{"joining word cut", "#15", "Show the header cuts of and the", nil, "", "feat/15-show-the-header-cuts", "feat"},
		{"feat prefix once", "#108", "feat: Today and the digest show", []string{"a.go"}, "", "feat/108-today-and-the-digest", "feat"},
		{"fix scope once", "#1621", "fix(web): header cuts long names", []string{"a.go"}, "", "fix/1621-header-cuts-long-names", "fix"},
		{"docs type", "#16", "docs: explain claims", []string{"a.go"}, "", "docs/16-explain-claims", "docs"},
		{"chore breaking", "#17", "chore!: tidy", []string{"a.go"}, "", "chore/17-tidy", "chore"},
		{"other language", "#18", "日本語のタイトル", nil, "", "feat/18", "feat"},
		{"type only", "#19", "fix:", nil, "", "fix/19", "fix"},
		{"control and dots", "#14", "Fix ../../etc\n\x00passwd‮", nil, "", "feat/14-fix-etc-passwd", "feat"},
		{"not an issue", "fix-login", "", nil, "", "fix-login", "feat"},
		{"colon", "mergepace:fix-main", "", nil, "", "fix/main", "fix"},
		{"colon other", "mergepace:tidy-up", "", nil, "", "feat/tidy-up", "feat"},
	} {
		branch, typ := SuggestBranch(c.task, c.title, c.paths, c.tier)
		if branch != c.branch || typ != c.typ {
			t.Errorf("%s: got %q, %q; want %q, %q", c.name, branch, typ, c.branch, c.typ)
		}
		if strings.Contains(branch, "..") || strings.ContainsAny(branch, " \n\x00") {
			t.Errorf("%s: unsafe branch %q", c.name, branch)
		}
	}
}

func TestSlugEnds(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"Make a thing of the":               "make-a-thing",
		"the":                               "the",
		"one two three four five six seven": "one-two-three-four-five",
		"ab and cd":                         "ab-and-cd",
	} {
		if got := Slug(in); got != want || len(got) > maxSlug || strings.HasSuffix(got, "-") {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNamingCustomWins(t *testing.T) {
	t.Parallel()
	n := Naming{Pattern: "{issue}-{slug}", Types: map[string]string{"feat:": "style"}}
	branch, typ := n.Suggest("#20", "feat: Dark mode", nil, nil, "")
	if branch != "20-dark-mode" || typ != "style" {
		t.Errorf("got %q, %q", branch, typ)
	}
}

func TestSlugLimits(t *testing.T) {
	t.Parallel()
	if got := Slug(strings.Repeat("a", 100)); len(got) != maxSlug {
		t.Errorf("no dash to cut at: %d characters", len(got))
	}
	if got := Slug("--a--b--"); got != "a-b" {
		t.Errorf("got %q", got)
	}
}

func TestNamingPlaceholders(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ pattern, want string }{
		{"", "fix/3331-approved-prs-unmerged"},
		{"{issue}-{slug}", "3331-approved-prs-unmerged"},
		{"users/bot/{type}-{issue}", "users/bot/fix-3331"},
		{"{type}/{task}-{slug}", "fix/3331-approved-prs-unmerged"},
		{"{slug}-{issue}", "approved-prs-unmerged-3331"},
		{"{slug}{issue}", "approved-prs-unmerged3331"},
		{"{type}/{slug}", "fix/3331-approved-prs-unmerged"}, // no {issue}: the default
	} {
		got, typ := Naming{Pattern: c.pattern}.Suggest("#3331", "Bug: Approved PRs unmerged", []string{"a.go"}, nil, "")
		if got != c.want || typ != "fix" {
			t.Errorf("%q: got %q, %q; want %q", c.pattern, got, typ, c.want)
		}
	}
	// No slug leaves no dangling dash.
	if got, _ := (Naming{Pattern: "{issue}-{slug}"}).Suggest("#12", "???", nil, nil, ""); got != "12" {
		t.Errorf("no slug: %q", got)
	}
	// A task that isn't an issue keeps its name.
	if got, _ := (Naming{Pattern: "{issue}-{slug}"}).Suggest("fix-login", "", nil, nil, ""); got != "fix-login" {
		t.Errorf("not an issue: %q", got)
	}
}

func TestNamingTypesWin(t *testing.T) {
	t.Parallel()
	n := Naming{Types: map[string]string{"enhancement": "feat", "Polish:": "style", "security": "sec", "bug:": "bugfix", "bad": "NOPE"}}
	for _, c := range []struct {
		name, title string
		labels      []string
		paths       []string
		want, typ   string
	}{
		{"title prefix over built-in", "Polish: Tidy the list", nil, []string{"a.go"}, "style/5-tidy-the-list", "style"},
		{"title prefix any case", "polish: Tidy", nil, nil, "style/5-tidy", "style"},
		{"custom Bug: beats fix", "Bug: Crash", nil, nil, "bugfix/5-crash", "bugfix"},
		{"label over built-in", "Cover the router", []string{"security"}, []string{"a_test.go"}, "sec/5-cover-the-router", "sec"},
		{"label any case, built-in prefix cut", "Docs: Explain", []string{"Enhancement"}, nil, "feat/5-explain", "feat"},
		{"bad entry ignored", "Cover it", []string{"bad"}, []string{"a_test.go"}, "test/5-cover-it", "test"},
		{"no match: built-in", "Cover it", []string{"other"}, []string{"a_test.go"}, "test/5-cover-it", "test"},
	} {
		got, typ := n.Suggest("#5", c.title, c.paths, c.labels, "")
		if got != c.want || typ != c.typ {
			t.Errorf("%s: got %q, %q; want %q, %q", c.name, got, typ, c.want, c.typ)
		}
	}
}

// A saved pattern that can't be used never leaves a task without a branch,
// and Validate refuses it with the reason.
func TestSavedBranchNamingFallsBack(t *testing.T) {
	t.Parallel()
	got, _ := Naming{Pattern: "{type}/{slug}"}.Suggest("#7", "Add x", nil, nil, "")
	if got != "feat/7-add-x" {
		t.Errorf("bad pattern gave %q", got)
	}
	base := config.Default()
	st := Settings{AgentBranchName: "{type}/{slug}", AgentBranchTypes: map[string]string{"a": "Bad", "b": "fix"}}
	c := st.Apply(base)
	if c.Agents.BranchName != config.DefaultBranchName || len(c.Agents.BranchTypes) != 1 || c.Agents.BranchTypes["b"] != "fix" {
		t.Errorf("Apply: %q %v", c.Agents.BranchName, c.Agents.BranchTypes)
	}
	// Types add over the server's; the repository's win.
	base.Agents.BranchTypes = map[string]string{"b": "chore", "c": "ci"}
	c = Settings{AgentBranchName: "{issue}-{slug}", AgentBranchTypes: map[string]string{"b": "fix"}}.Apply(base)
	if c.Agents.BranchName != "{issue}-{slug}" || c.Agents.BranchTypes["b"] != "fix" || c.Agents.BranchTypes["c"] != "ci" {
		t.Errorf("Apply: %q %v", c.Agents.BranchName, c.Agents.BranchTypes)
	}
	if base.Agents.BranchTypes["b"] != "chore" {
		t.Error("Apply changed the server's types")
	}
	ok := Settings{Label: "x", MinAgents: 1, MaxAgents: 1, TargetMergeHours: MinMergeHours + 1, ClaimMinutes: MinClaimMinutes}
	bad := ok
	bad.AgentBranchName = "{type}/{slug}"
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "{issue} or {task}") {
		t.Errorf("Validate = %v, want the reason", err)
	}
	bad = ok
	bad.AgentBranchTypes = map[string]string{"a": "Bad"}
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "a-z, 0-9") {
		t.Errorf("Validate = %v, want the reason", err)
	}
	if err := ok.Validate(); err != nil {
		t.Errorf("empty naming refused: %v", err)
	}
}

func TestBranchTypeFromLabels(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, title string
		labels      []string
		types       map[string]string
		want        string
	}{
		{"bug label", "Login fails", []string{"agent-ready", "Bug"}, nil, "fix"},
		{"documentation label", "Explain setup", []string{"documentation"}, nil, "docs"},
		{"no label", "Add thing", []string{"launch"}, nil, "feat"},
		{"prefix wins over label", "Polish: tidy", []string{"bug"}, nil, "chore"},
		{"docs prefix wins over bug label", "Docs: x", []string{"bug"}, nil, "docs"},
		{"branch_types wins", "Login fails", []string{"bug"}, map[string]string{"bug": "bugfix"}, "bugfix"},
	}
	for _, c := range cases {
		_, typ := Naming{Types: c.types}.Suggest("#5", c.title, []string{"a.go"}, c.labels, "")
		if typ != c.want {
			t.Errorf("%s: type %q, want %q", c.name, typ, c.want)
		}
	}
	if b, _ := (Naming{}).Suggest("#5", "Login fails", nil, []string{"bug"}, ""); b != "fix/5-login-fails" {
		t.Errorf("branch %q", b)
	}
}

// Legacy names as branches were named before the shorter names: 40
// characters, a type prefix kept in the slug.
func TestNamingLegacy(t *testing.T) {
	t.Parallel()
	const title = "feat: A builder's push is refused when and the rest"
	if got, _ := (Naming{}).Suggest("#4220", title, nil, nil, ""); got != "feat/4220-a-builder-s-push" {
		t.Errorf("new = %q", got)
	}
	got, _ := Naming{}.Legacy().Suggest("#4220", title, nil, nil, "")
	if want := "feat/4220-feat-a-builder-s-push-is-refused-when"; got != want {
		t.Errorf("legacy = %q, want %q", got, want)
	}
}
