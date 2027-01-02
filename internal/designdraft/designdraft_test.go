package designdraft

import (
	"errors"
	"strings"
	"testing"
)

const goodText = `# Export to CSV (design)

## Problem

People can't get their numbers out.

## What a person sees

One button on ` + "`internal/web/report.go`" + `'s page.

## What changes

` + "`internal/export/csv.go`" + ` (new) writes the file; ` + "`internal/web/report.go`" + ` calls it.

## Not in this design

Other formats.

## Build order

1. The writer.
`

func rules() Rules {
	have := map[string]bool{"internal/web/report.go": true}
	return Rules{Paths: []string{"docs/design/**"}, Exists: func(f string) (bool, error) { return have[f], nil }}
}

func good() Draft {
	return Draft{Issue: 12, Path: "docs/design/export/README.md", Text: goodText, Questions: []Question{
		{Text: "Which separator?", Choices: []Choice{{Text: "Comma", Recommended: true}, {Text: "Semicolon"}}},
	}}
}

func TestCheckAcceptsAGoodDesign(t *testing.T) {
	t.Parallel()
	if err := Check(good(), rules()); err != nil {
		t.Fatal(err)
	}
}

func TestCheckRefusals(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("line\n", MaxLines)
	tests := map[string]struct {
		edit func(d *Draft, r *Rules)
		want string
	}{
		"no issue":       {func(d *Draft, _ *Rules) { d.Issue = 0 }, "Name the issue"},
		"not markdown":   {func(d *Draft, _ *Rules) { d.Path = "docs/design/x.txt" }, "ends in .md"},
		"outside paths":  {func(d *Draft, _ *Rules) { d.Path = "docs/guide/x.md" }, "outside this repository's design paths"},
		"dots":           {func(d *Draft, _ *Rules) { d.Path = "docs/design/../../x.md" }, "plain path"},
		"absolute":       {func(d *Draft, _ *Rules) { d.Path = "/docs/design/x.md" }, "plain path"},
		"too many lines": {func(d *Draft, _ *Rules) { d.Text = goodText + long }, "at most 300"},
		"empty":          {func(d *Draft, _ *Rules) { d.Text = "  \n" }, "empty"},
		"no build order": {func(d *Draft, _ *Rules) { d.Text = strings.Replace(goodText, "## Build order", "## Plan", 1) }, "the build order"},
		"no problem":     {func(d *Draft, _ *Rules) { d.Text = strings.Replace(goodText, "## Problem", "## Why", 1) }, "the problem"},
		"heading in code": {func(d *Draft, _ *Rules) {
			d.Text = strings.Replace(goodText, "## Build order", "```\n## Build order\n```", 1)
		}, "the build order"},
		"missing file": {func(d *Draft, _ *Rules) { d.Text += "\nSee `internal/nowhere/x.go`.\n" }, "internal/nowhere/x.go"},
		"five questions": {func(d *Draft, _ *Rules) {
			for range 4 {
				d.Questions = append(d.Questions, d.Questions[0])
			}
		}, "at most 4 questions"},
		"one choice": {func(d *Draft, _ *Rules) { d.Questions[0].Choices = d.Questions[0].Choices[:1] }, "2 to 4"},
		"five choices": {func(d *Draft, _ *Rules) {
			d.Questions[0].Choices = append(d.Questions[0].Choices, make([]Choice, 3)...)
		}, "2 to 4"},
		"two recommended": {func(d *Draft, _ *Rules) { d.Questions[0].Choices[1].Recommended = true }, "at most one"},
		"blank question":  {func(d *Draft, _ *Rules) { d.Questions[0].Text = " " }, "Question 1 needs its text"},
		"a key in text":   {func(d *Draft, _ *Rules) { d.Text += "\napi_key = \"abcdefghij1234567890\"\n" }, "key or a password"},
		"a key in choice": {func(d *Draft, _ *Rules) { d.Questions[0].Choices[0].Text = "tok_" + strings.Repeat("a1", 12) }, "key or a password"},
		"tree unread":     {func(_ *Draft, r *Rules) { r.Exists = nil }, "couldn't read the files"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, r := good(), rules()
			d.Questions = append([]Question(nil), d.Questions...)
			d.Questions[0].Choices = append([]Choice(nil), d.Questions[0].Choices...)
			tc.edit(&d, &r)
			err := Check(d, r)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want it to say %q", err, tc.want)
			}
		})
	}
}

// Agent rules, CI files and .mergepace.yml are refused also when a design
// path would match them, in any case.
func TestCheckRefusesProtectedFilesEvenWhenDesignPathsMatch(t *testing.T) {
	t.Parallel()
	for _, p := range []string{"AGENTS.md", "docs/CLAUDE.md", ".circleci/x.md", ".buildkite/x.md", ".mergepace.yml", "agents.md", ".claude/notes.md", ".CircleCI/x.md", ".cursor/rules.md"} {
		d := good()
		d.Path = p
		r := rules()
		r.Paths = []string{"**", "**/*.md", ".circleci/**", "*"}
		err := Check(d, r)
		if err == nil || !strings.Contains(err.Error(), "never goes in agent rules, CI files or .mergepace.yml") && !strings.Contains(err.Error(), "ends in .md") {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestCheckFailsClosedWhenFilesCantBeRead(t *testing.T) {
	t.Parallel()
	r := rules()
	r.Exists = func(string) (bool, error) { return false, errors.New("down") }
	if err := Check(good(), r); !errors.Is(err, ErrUnread) {
		t.Fatalf("got %v", err)
	}
	// A text naming no file needs no read.
	d := good()
	d.Text = strings.ReplaceAll(goodText, "`", "")
	if err := Check(d, r); err != nil {
		t.Fatalf("no files named: %v", err)
	}
}

func TestFiles(t *testing.T) {
	t.Parallel()
	text := "A `a/b.go` and `c.md` (new), not `go test ./...`, `docs/**`, `https://x.y/z.go`, `word`, `a/b.go` again.\n```\n`in/fence.go`\n```\n"
	names, isNew := Files(text)
	if strings.Join(names, ",") != "a/b.go,c.md" || !isNew["c.md"] || isNew["a/b.go"] {
		t.Fatalf("names %q new %v", names, isNew)
	}
}

func TestStartIssue(t *testing.T) {
	t.Parallel()
	want := map[[2]string]int{{"design", "#12"}: 12}
	for _, in := range [][2]string{{"design", "#0"}, {"design", "12"}, {"design", "#1x"}, {"design", "#"},
		{"planner", "#12"}, {"", "#12"}, {"design", "#1234567890"}} {
		want[in] = 0
	}
	for in, n := range want {
		if got, ok := StartIssue(in[0], in[1]); got != n || ok != (n != 0) {
			t.Errorf("StartIssue(%q, %q) = %d, %v", in[0], in[1], got, ok)
		}
	}
	if ChangeName(7) != "design-7" {
		t.Fatal(ChangeName(7))
	}
}

func TestCheckPath(t *testing.T) {
	t.Parallel()
	paths := []string{"docs/design/**"}
	for _, ok := range []string{"docs/design/export/README.md"} {
		if err := CheckPath(3, ok, paths); err != nil {
			t.Errorf("CheckPath(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "/docs/design/x.md", "docs/design/../x.md", "docs/design/x.txt", "docs/other/x.md", "AGENTS.md", "docs/design/a\nb.md"} {
		if err := CheckPath(3, bad, paths); err == nil {
			t.Errorf("CheckPath(%q) = nil, want a refusal", bad)
		}
	}
	if err := CheckPath(0, "docs/design/x.md", paths); err == nil {
		t.Error("CheckPath without an issue passed")
	}
}
