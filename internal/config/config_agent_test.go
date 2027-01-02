package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/match"
)

func TestValidSourceName(t *testing.T) {
	for name, want := range map[string]bool{
		"claude-code":           true,
		"Claude Code":           false,
		"":                      false,
		strings.Repeat("a", 40): true,
		strings.Repeat("a", 41): false,
	} {
		if got := ValidSourceName(name); got != want {
			t.Errorf("ValidSourceName(%q) = %v, want %v", name, got, want)
		}
	}
}
func TestStartEventIsOptIn(t *testing.T) {
	if Default().Launch.StartEvent {
		t.Fatal("the start event is on by default; it must be opt-in")
	}
	p := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(p, []byte("launch:\n  start_event: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Launch.StartEvent {
		t.Fatal("launch.start_event: true wasn't read")
	}
}
func TestQuestionLabel(t *testing.T) {
	if got := Default().Tasks.QuestionLabel; got != "needs-answer" {
		t.Fatalf("default question label %q, want needs-answer", got)
	}
	p := filepath.Join(t.TempDir(), FileName)
	load := func(yml string) (Config, error) {
		t.Helper()
		if err := os.WriteFile(p, []byte(yml), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(p)
	}
	c, err := load("tasks:\n  question_label: \" asked \"\n")
	if err != nil || c.Tasks.QuestionLabel != "asked" {
		t.Fatalf("question label %q, err %v", c.Tasks.QuestionLabel, err)
	}
	for name, yml := range map[string]string{
		"empty":       "tasks:\n  question_label: \"\"\n",
		"spaces":      "tasks:\n  question_label: \"  \"\n",
		"too long":    "tasks:\n  question_label: " + strings.Repeat("q", 51) + "\n",
		"comma":       "tasks:\n  question_label: \"a,b\"\n",
		"task label":  "tasks:\n  question_label: Agent-Ready\n",
		"urgent":      "tasks:\n  question_label: agent-urgent\n",
		"strong":      "tasks:\n  question_label: agent-strong\n",
		"light":       "tasks:\n  question_label: agent-light\n",
		"same as new": "tasks:\n  label: asked\n  question_label: asked\n",
	} {
		if _, err := load(yml); err == nil || !strings.Contains(err.Error(), "question_label") {
			t.Errorf("%s: err %v, want a question_label error", name, err)
		}
	}
	if _, err := load("tasks:\n  question_label: " + strings.Repeat("é", 50) + "\n"); err != nil {
		t.Fatalf("50 characters refused: %v", err)
	}
}
func TestFocusValidation(t *testing.T) {
	c := Default()
	if err := c.Validate(); err != nil || len(c.Tasks.Focus) != 0 {
		t.Fatalf("default: focus %v, err %v", c.Tasks.Focus, err)
	}
	c.Tasks.Focus = []string{"security", "docs"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string][]string{
		"twice":    {"docs", "Docs"},
		"comma":    {"a,b"},
		"empty":    {" "},
		"too many": {"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11"},
	} {
		c.Tasks.Focus = f
		if err := c.Validate(); err == nil {
			t.Fatalf("%s: want an error", name)
		}
	}
}

// agents.labels loads from the file, is empty by default, and a list
// Mergepace can't use is refused.
func TestAgentLabels(t *testing.T) {
	t.Parallel()

	if c := Default(); len(c.Agents.Labels) != 0 || c.Validate() != nil {
		t.Fatalf("default: labels %v, err %v", c.Agents.Labels, c.Validate())
	}
	p := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(p, []byte("agents:\n  labels: [jules, codex-run]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Agents.Labels; len(got) != 2 || got[0] != "jules" || got[1] != "codex-run" {
		t.Fatalf("labels = %v", got)
	}
	for name, f := range map[string][]string{
		"twice":      {"jules", "Jules"},
		"comma":      {"a,b"},
		"empty":      {" "},
		"too long":   {strings.Repeat("x", 51)},
		"hidden":     {"jul\u200bes"},
		"task label": {"Agent-Ready"},
		"too many":   {"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12", "13", "14", "15", "16", "17", "18", "19", "20", "21"},
	} {
		c := Default()
		c.Tasks.Label = "agent-ready"
		c.Agents.Labels = f
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "agents.labels") {
			t.Errorf("%s: err %v, want an agents.labels error", name, err)
		}
	}
}

// docs_tasks, docs and release_notes load from the file; docs tasks need
// docs.watch, and a release_notes value Mergepace can't read is refused in
// the file and counts as off.
func TestTeamTaskSettings(t *testing.T) {
	c := Default()
	if c.DocsTasksOn() || c.ReleaseNotesPath != "CHANGELOG.md" || len(c.Docs.Paths) != 2 {
		t.Fatalf("defaults: on %v, path %q, docs %v", c.DocsTasksOn(), c.ReleaseNotesPath, c.Docs.Paths)
	}
	if _, _, on := c.ReleaseNotesEvery(); on {
		t.Fatal("release notes on by default")
	}
	p := filepath.Join(t.TempDir(), FileName)
	body := "docs_tasks: on\ndocs:\n  watch: [internal/**]\nrelease_notes: every_20_merges\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !c.DocsTasksOn() || c.Docs.Paths[0] != "docs/**" {
		t.Fatalf("docs tasks: on %v, paths %v", c.DocsTasksOn(), c.Docs.Paths)
	}
	if weekly, every, on := c.ReleaseNotesEvery(); weekly || every != 20 || !on {
		t.Fatalf("release notes: weekly %v, every %d, on %v", weekly, every, on)
	}
	c.Docs.Watch = nil
	if c.DocsTasksOn() {
		t.Fatal("docs tasks on without docs.watch")
	}
	for _, v := range []string{"weekly", "WEEKLY", "every_5_merges", "every_200_merges"} {
		c.ReleaseNotes = v
		if _, _, on := c.ReleaseNotesEvery(); !on || c.Validate() != nil {
			t.Errorf("%q: off or refused", v)
		}
	}
	for _, v := range []string{"monthly", "every_4_merges", "every_201_merges", "every_merges"} {
		c.ReleaseNotes = v
		if _, _, on := c.ReleaseNotesEvery(); on {
			t.Errorf("%q counts as on, want off", v)
		}
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "every_N_merges") {
			t.Errorf("%q: %v, want refused", v, err)
		}
	}
	c.ReleaseNotes = "weekly"
	for name, edit := range map[string]func(*Config){
		"docs_tasks":    func(c *Config) { c.DocsTasks = "maybe" },
		"docs.watch":    func(c *Config) { c.Docs.Watch = []string{"../x"} },
		"docs.paths":    func(c *Config) { c.Docs.Paths = []string{" "} },
		"notes path":    func(c *Config) { c.ReleaseNotesPath = "docs/*.md" },
		"notes no path": func(c *Config) { c.ReleaseNotesPath = "" },
	} {
		bad := c
		edit(&bad)
		if bad.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The generated-files default covers common languages' build output, not
// only Go-style names (#1356).
func TestDefaultGeneratedCoversCommonLanguages(t *testing.T) {
	gen := Default().Generated
	for _, f := range []string{
		"api.gen.ts", "store_gen.go", "x.pb.go", "internal/generated/x.go",
		"web/dist/app.js", "static/jquery.min.js", "proto/x_pb2.py", "proto/x_pb2_grpc.py",
		"src/__generated__/schema.ts", "api/client.generated.cs",
	} {
		if !match.Any(gen, f) {
			t.Errorf("%s: not a generated file", f)
		}
	}
	for _, f := range []string{"main.go", "web/src/app.js", "proto/x.proto", "docs/distribution.md"} {
		if match.Any(gen, f) {
			t.Errorf("%s: generated, want ordinary", f)
		}
	}
}
func TestPrivacyAndTermsFiles(t *testing.T) {
	t.Parallel()

	c, err := parse(Default(), "x.yml", []byte("privacy_file: /etc/mergepace/privacy.md\nterms_file: terms.md\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.PrivacyFile != "/etc/mergepace/privacy.md" || c.TermsFile != "terms.md" {
		t.Errorf("got %q and %q", c.PrivacyFile, c.TermsFile)
	}
	if c, err = parse(Default(), "x.yml", nil); err != nil || c.PrivacyFile != "" || c.TermsFile != "" {
		t.Errorf("unset: got %q, %q, %v; want no pages", c.PrivacyFile, c.TermsFile, err)
	}
	if _, err := parse(Default(), "x.yml", []byte("terms_file: \"  \"\n")); err == nil || !strings.Contains(err.Error(), "terms_file") {
		t.Errorf("a path of only spaces: got %v, want an error naming terms_file", err)
	}
}
func TestOutbound(t *testing.T) {
	t.Parallel()

	c, err := parse(Default(), "x.yml", nil)
	if err != nil {
		t.Fatal(err)
	}
	if o, err := c.OutboundRules(); err != nil || !o.Empty() {
		t.Errorf("unset: got %+v, %v; want the default (no private addresses, no proxy)", o, err)
	}
	c, err = parse(Default(), "x.yml", []byte("outbound:\n  allow: [10.0.0.0/8, tracker.corp.example]\n  proxy: http://proxy.corp.example:3128\n"))
	if err != nil {
		t.Fatal(err)
	}
	o, err := c.OutboundRules()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(o.AllowList(), " "); got != "10.0.0.0/8 tracker.corp.example" {
		t.Errorf("allow = %q", got)
	}
	if o.Proxy() != "http://proxy.corp.example:3128" {
		t.Errorf("proxy = %q", o.Proxy())
	}
	for _, bad := range []string{
		"outbound:\n  allow: [0.0.0.0/0]\n",
		"outbound:\n  proxy: ftp://proxy\n",
		"outbound:\n  alow: [10.0.0.0/8]\n", // a typo is refused, not ignored
	} {
		if _, err := parse(Default(), "x.yml", []byte(bad)); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

// A label in .mergepace.yml (task, urgent, strong, light, question or
// focus) holding a character that hides text (an invisible filler, a line
// separator, a zero-width or direction mark) can't be read: the file fails
// as other bad config does (#1992, #2017). Accents and emoji, joined emoji
// too, still pass, as on the Settings page.
func TestLabelsRefuseHiddenCharacters(t *testing.T) {
	t.Parallel()
	for name, h := range map[string]string{"hangul filler": "\u3164", "braille blank": "\u2800", "line separator": "\u2028",
		"zero width space": "\u200b", "right-to-left": "\u202e", "control": "\x01"} {
		c := Default()
		c.Tasks.QuestionLabel = "on" + h + "hold"
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "tasks.question_label") {
			t.Errorf("question label with a %s: %v", name, err)
		}
		for _, o := range []struct {
			name  string
			label *string
		}{{"tasks.label", &c.Tasks.Label}, {"tasks.urgent_label", &c.Tasks.UrgentLabel},
			{"tasks.strong_label", &c.Tasks.StrongLabel}, {"tasks.light_label", &c.Tasks.LightLabel}} {
			c = Default()
			*o.label = "agent" + h + "ready"
			if err := c.Validate(); err == nil || !strings.Contains(err.Error(), o.name+" has an invisible") {
				t.Errorf("%s with a %s: %v", o.name, name, err)
			}
		}
		c = Default()
		c.Tasks.Focus = []string{"docs", "sec" + h + "urity"}
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "tasks.focus") {
			t.Errorf("focus label with a %s: %v", name, err)
		}
	}
	p := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(p, []byte("tasks:\n  question_label: \"on\\u3164hold\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "invisible or control character") {
		t.Fatalf("file with a hidden character in the question label: %v", err)
	}
	c := Default()
	c.Tasks.QuestionLabel, c.Tasks.Focus = "prêt 🚀", []string{"déjà-vu", "🐛 bugs"}
	if err := c.Validate(); err != nil {
		t.Fatalf("accents and emoji: %v", err)
	}
	// A joined emoji (U+200D between its parts) saves on the Settings page,
	// so it loads from the file too.
	const dev = "\U0001F469\u200d\U0001F4BB" // 👩‍💻
	c = Default()
	c.Tasks.Label, c.Tasks.UrgentLabel, c.Tasks.QuestionLabel, c.Tasks.Focus = dev+" ready", dev+" now", dev+" asks", []string{dev}
	if err := c.Validate(); err != nil {
		t.Fatalf("joined emoji: %v", err)
	}
}

// The server's mode: (#1160): read from the file, unset is Full, an
// unknown value is refused naming the three, and lock.mode takes open,
// locked and stricter.
func TestServerMode(t *testing.T) {
	t.Parallel()
	if c := Default(); c.Mode != "" || c.ServerMode() != ModeFull {
		t.Errorf("default: %q, %q; want unset, full", c.Mode, c.ServerMode())
	}
	for body, want := range map[string]string{
		"mode: watch_only\n":      ModeWatchOnly,
		"mode: hand_out_work\n":   ModeHandOutWork,
		"mode: full\n":            ModeFull,
		"mode: Watch_Only \n":     ModeWatchOnly,
		"pace: {max_agents: 4}\n": ModeFull,
	} {
		c, err := parse(Default(), "x.yml", []byte(body))
		if err != nil || c.ServerMode() != want {
			t.Errorf("%q: %q, %v; want %q", body, c.ServerMode(), err, want)
		}
	}
	for _, v := range []string{"watch", "hand-out-work", "on", "off"} {
		_, err := parse(Default(), "x.yml", []byte("mode: "+v+"\n"))
		if err == nil || !strings.Contains(err.Error(), "mode must be one of watch_only, hand_out_work, full") || !strings.Contains(err.Error(), v) {
			t.Errorf("%q: %v, want refused naming the three", v, err)
		}
	}
	// A value that got past the file anyway counts as Watch only.
	if c := (Config{Mode: "bogus"}); c.ServerMode() != ModeWatchOnly {
		t.Errorf("unreadable: %q, want watch_only", c.ServerMode())
	}
	for _, m := range []string{LockOpen, LockLocked, LockStricter} {
		c, err := parse(Default(), "x.yml", []byte("mode: hand_out_work\nlock:\n  mode: {mode: "+m+"}\n"))
		if err != nil || c.Lock.Mode("mode") != m {
			t.Errorf("lock.mode %s: %q, %v", m, c.Lock.Mode("mode"), err)
		}
	}
	if c := Default(); c.Lock.Mode("mode") != LockOpen {
		t.Errorf("lock.mode default: %q, want open", c.Lock.Mode("mode"))
	}
	if _, err := parse(Default(), "x.yml", []byte("lock:\n  mode: {mode: strict}\n")); err == nil || !strings.Contains(err.Error(), "it can be open, locked or stricter") {
		t.Errorf("lock.mode strict: %v, want refused", err)
	}
}

// The server's file can write a principle: its keys load, it reaches
// repositories as a principle from above ("server:p1"), and plain blocks
// read as before principles.
func TestServerFileWritesPrinciples(t *testing.T) {
	t.Parallel()
	body := "agent_rules:\n  - title: Small changes\n    text: Keep pull requests small.\n    id: p1\n    checked_by: rule\n    when_fails: block_merge\n    applies_to: [docs/**]\n    check: {kind: max_lines, max: 400}\n  - title: Plain\n    text: x\n"
	c, err := parse(Default(), FileName, []byte(body))
	if err != nil || len(c.AgentRules) != 2 {
		t.Fatalf("principle: %+v, %v", c.AgentRules, err)
	}
	p := c.AgentRules[0]
	if !p.IsPrinciple() || p.ID != "p1" || p.Fails() != "block_merge" || p.Check == nil || p.Check.Max != 400 || len(p.AppliesTo) != 1 {
		t.Errorf("principle read as %+v", p)
	}
	if c.AgentRules[1].IsPrinciple() || c.AgentRules[1].Fails() != "advise" {
		t.Errorf("plain block read as %+v", c.AgentRules[1])
	}
	rules := agentrules.Stack(agentrules.Server(c.AgentRules), agentrules.Repository("acme/app", nil))
	if len(rules) != 2 || rules[0].ID != "server:p1" || rules[0].From.Level != agentrules.LevelServer || rules[1].ID != "" {
		t.Errorf("stack: %+v", rules)
	}
}

// A principle in the server file without an id, or with a repeated or
// unreadable one, stops the server at start saying what to write.
func TestServerFilePrincipleNeedsID(t *testing.T) {
	t.Parallel()
	one := "  - title: T\n    text: x\n    checked_by: reviewer\n"
	wantRefused(t, map[string]struct{ body, want string }{
		"missing":  {"agent_rules:\n" + one, "has no id"},
		"repeated": {"agent_rules:\n" + one + "    id: p1\n" + one + "    id: p1\n", "which another principle there has"},
		"unread":   {"agent_rules:\n" + one + "    id: repo:p1\n", "p and a number"},
	})
}

// The server's file lists references: they load cleaned, none by default,
// and a bad one stops the server at start saying what to fix. Who added one
// is never read from the file.
func TestServerFileReferences(t *testing.T) {
	t.Parallel()
	if c := Default(); len(c.AgentReferences) != 0 {
		t.Fatalf("default references: %+v, want none", c.AgentReferences)
	}
	body := "agent_references:\n  - source: Web\n    address: ' https://docs.example.com/handbook '\n    title: Handbook\n  - source: git\n    address: acme/handbook:docs/rules.md\n    title: Rules\n"
	c, err := parse(Default(), FileName, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	want := []agentrules.Reference{
		{Source: "web", Address: "https://docs.example.com/handbook", Title: "Handbook"},
		{Source: "git", Address: "acme/handbook:docs/rules.md", Title: "Rules"},
	}
	if !reflect.DeepEqual(c.AgentReferences, want) {
		t.Errorf("references read as %+v, want %+v", c.AgentReferences, want)
	}
	wantRefused(t, map[string]struct{ body, want string }{
		"unknown source": {"agent_references:\n  - source: wiki\n    address: x\n    title: T\n", "this server (agent_references)"},
		"no title":       {"agent_references:\n  - source: web\n    address: https://docs.example.com\n", "has no title"},
		"added_by":       {"agent_references:\n  - source: web\n    address: https://docs.example.com\n    title: T\n    added_by: '1'\n", "added_by"},
	})
}

// branch_updates is on where nobody set it (owner, 2027-01-01; #1916):
// the default is "not set", which counts as on and as the default, so the
// server tells a repository before the first update there. "off" stays
// off, and a value Mergepace can't read counts as off.
func TestBranchUpdatesOnByDefault(t *testing.T) {
	t.Parallel()

	c := Default()
	if !c.BranchUpdatesOn() || !c.BranchUpdatesDefault() {
		t.Fatal("branch_updates isn't on by default")
	}
	for v, want := range map[string]bool{"": true, "off": false, " OFF ": false, "on": true, " ON ": true, "yes": false, "false": false} {
		c.BranchUpdates = v
		if got := c.BranchUpdatesOn(); got != want {
			t.Errorf("BranchUpdatesOn(%q) = %v, want %v", v, got, want)
		}
		if got := c.BranchUpdatesDefault(); got != (v == "") {
			t.Errorf("BranchUpdatesDefault(%q) = %v", v, got)
		}
	}
	c.BranchUpdates = "sometimes"
	if err := c.Validate(); err == nil {
		t.Error("Validate accepted branch_updates: sometimes")
	}
	// The server's file saying off turns the default off.
	f, err := parse(Default(), "mergepace.yml", []byte("branch_updates: off\n"))
	if err != nil || f.BranchUpdatesOn() || f.BranchUpdatesDefault() {
		t.Fatalf("file off: on %v, default %v, %v", f.BranchUpdatesOn(), f.BranchUpdatesDefault(), err)
	}
}

func TestNotMineOtherPRs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, val string
		want      int
	}{
		{"unset", "", 0},
		{"2", "2", 2},
		{"3", "3", 3},
		{"20", "20", 20},
		{"1", "1", 0},
		{"21", "21", 0},
		{"0", "0", 0},
		{"abc", "abc", 0},
		{"quoted", `"5"`, 0},
		{"float", "2.5", 0},
		{"negative", "-4", 0},
	} {
		file := ""
		if c.val != "" {
			file = "ci:\n  not_mine_other_prs: " + c.val + "\n"
		}
		if got := RepoNotMineOtherPRs([]byte(file)); got != c.want {
			t.Errorf("repository file %s: got %d, want %d", c.name, got, c.want)
		}
		p := filepath.Join(t.TempDir(), FileName)
		if err := os.WriteFile(p, []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("server file %s: %v", c.name, err)
		}
		if got := int(cfg.CI.NotMineOtherPRs); got != c.want {
			t.Errorf("server file %s: got %d, want %d", c.name, got, c.want)
		}
	}
	for _, f := range []string{"ci: [\n", "ci:\n  not_mine_other_prs: 5\n" + strings.Repeat("#", maxRepoFile)} {
		if got := RepoNotMineOtherPRs([]byte(f)); got != 0 {
			t.Errorf("unreadable file gave %d", got)
		}
	}
	for _, c := range []struct {
		server NotMineOtherPRs
		repo   int
		want   int
	}{{0, 0, 3}, {5, 0, 5}, {0, 4, 4}, {5, 4, 4}, {1, 0, 3}, {0, 99, 3}, {7, 1, 7}} {
		if got := NotMineOtherPRsFor(c.server, c.repo); got != c.want {
			t.Errorf("For(%d, %d) = %d, want %d", c.server, c.repo, got, c.want)
		}
	}
}
func TestRepoFilesSettings(t *testing.T) {
	t.Parallel()
	c := Default()
	got := c.RepoFilesInForce()
	if len(got) < 10 {
		t.Fatalf("default: %v, want every kind", got)
	}
	for k, v := range got {
		want := RepoFileRecommended
		if k == "skills" {
			want = RepoFileOff
		}
		if v != want {
			t.Errorf("default %s is %q, want %s (none required)", k, v, want)
		}
	}
	p := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(p, []byte("repo_files:\n  agents: Required\n  license: off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	got = c.RepoFilesInForce()
	if got["agents"] != RepoFileRequired || got["license"] != RepoFileOff || got["readme"] != RepoFileRecommended {
		t.Fatalf("loaded: %v", got)
	}
	for name, yml := range map[string]string{
		"unknown kind":  "repo_files:\n  changelog: required\n",
		"unknown value": "repo_files:\n  agents: maybe\n",
		"empty value":   "repo_files:\n  agents: \"\"\n",
	} {
		if err := os.WriteFile(p, []byte(yml), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "repo_files") {
			t.Errorf("%s: %v, want refused with repo_files named", name, err)
		}
	}
	// Read without Validate, a value or kind Mergepace can't read is required.
	bad := Config{RepoFiles: map[string]string{"readme": "sometimes", "nope": "off"}}
	got = bad.RepoFilesInForce()
	if got["readme"] != RepoFileRequired || got["nope"] != RepoFileRequired {
		t.Errorf("unreadable: %v, want required", got)
	}
}

// A server skill is an agent_references entry with kind: skill, name,
// when and roles; a bad one stops the server at start saying what to fix.
func TestServerFileSkills(t *testing.T) {
	t.Parallel()
	body := "agent_references:\n  - source: git\n    address: acme/skills:debugging\n    kind: skill\n    name: Debugging\n    when: Before fixing any bug\n    roles: [builder, Reviewer]\n"
	c, err := parse(Default(), FileName, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	want := []agentrules.Reference{{Source: "git", Address: "acme/skills:debugging", Title: "debugging", Kind: agentrules.KindSkill,
		Name: "debugging", When: "Before fixing any bug", Roles: []string{"builder", "reviewer"}}}
	if !reflect.DeepEqual(c.AgentReferences, want) {
		t.Errorf("skills read as %+v, want %+v", c.AgentReferences, want)
	}
	wantRefused(t, map[string]struct{ body, want string }{
		"web":          {"agent_references:\n  - source: web\n    address: https://docs.example.com\n    kind: skill\n    name: x\n    when: y\n", "a skill is a folder"},
		"no when":      {"agent_references:\n  - source: git\n    address: acme/skills:x\n    kind: skill\n    name: x\n", "is a skill with no when"},
		"unknown role": {"agent_references:\n  - source: git\n    address: acme/skills:x\n    kind: skill\n    name: x\n    when: y\n    roles: [tester]\n", `names the role "tester"`},
	})
}

// wantRefused checks that each server file body is refused with an error
// naming its want.
func wantRefused(t *testing.T, cases map[string]struct{ body, want string }) {
	t.Helper()
	for name, tc := range cases {
		if _, err := parse(Default(), FileName, []byte(tc.body)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}
