package taskcheck

import (
	"fmt"
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	t.Parallel()
	files := []string{"a/b.go", "a/b_test.go", "a/c.go", "a/c_lru_test.go", "x/y_test.go", "docs/x.md"}
	for i := range WideFiles {
		files = append(files, fmt.Sprintf("many/%d.txt", i))
		if i > 0 {
			files = append(files, fmt.Sprintf("some/%d.txt", i))
		}
	}
	known := func(n int) bool { return n == 5 }
	const done = "\n## Done when\n- [ ] it works\n"
	cases := map[string]struct {
		task Task
		want []Kind
	}{
		"none":                           {Task{Body: "Paths: a/b.go, a/b_test.go" + done, Paths: []string{"a/b.go", "a/b_test.go"}, After: []int{5}}, nil},
		"test missing":                   {Task{Body: done, Paths: []string{"a/b.go"}}, []Kind{NoTestFile}},
		"test by folder":                 {Task{Body: done, Paths: []string{"a/b.go", "a/"}}, nil},
		"test by glob":                   {Task{Body: done, Paths: []string{"a/b.go", "a/*_test.go"}}, nil},
		"other test new":                 {Task{Body: done + "\nPaths: a/b.go, a/b_lru_test.go (new)", Paths: []string{"a/b.go", "a/b_lru_test.go"}}, nil},
		"other test old":                 {Task{Body: done, Paths: []string{"a/b.go", "a/c_lru_test.go"}}, nil},
		"test elsewhere":                 {Task{Body: done, Paths: []string{"a/b.go", "x/y_test.go"}}, []Kind{NoTestFile}},
		"no test exists":                 {Task{Body: done, Paths: []string{"a/c.go", "docs/x.md"}}, nil},
		"glob and folder":                {Task{Body: done, Paths: []string{"a/*.go", "docs/"}}, nil},
		"folder and glob":                {Task{Body: done, Paths: []string{"a/", "docs/*.md"}}, nil},
		"no paths":                       {Task{Body: done}, []Kind{NoPaths}},
		"no match":                       {Task{Body: "Paths: a/zzz.go" + done, Paths: []string{"a/zzz.go"}}, []Kind{PathNoMatch}},
		"marked new":                     {Task{Body: "Paths: a/zzz.go (new)" + done, Paths: []string{"a/zzz.go"}}, nil},
		"whats new":                      {Task{Body: done, Paths: []string{"docs/guide/whats-new/????-??-??-5-*.md"}}, nil},
		"whats new, other":               {Task{Body: done, Paths: []string{"docs/guide/whats-new/????-??-??-5-*.md", "a/zzz.go"}}, []Kind{PathNoMatch}},
		"unknown after":                  {Task{Body: done, Paths: []string{"a/c.go"}, After: []int{5, 9}}, []Kind{UnknownAfter}},
		"nil known":                      {Task{Body: done, Paths: []string{"a/c.go"}, After: []int{5}}, nil},
		"no done when":                   {Task{Body: "Paths: a/c.go", Paths: []string{"a/c.go"}}, []Kind{NoDoneWhen}},
		"empty checklist":                {Task{Body: "Done when:\n\nPaths: a/c.go", Paths: []string{"a/c.go"}}, []Kind{NoDoneWhen}},
		"one line under label":           {Task{Body: "Done when:\nit works", Paths: []string{"a/c.go"}}, nil},
		"paths heading new":              {Task{Body: done + "\n## Paths\n- a/zzz.go (new)\n", Paths: []string{"a/zzz.go"}}, nil},
		"done when ends at how to check": {Task{Body: "Done when:\n- [ ] it works\nHow to check: go test\nPaths: a/c.go", Paths: []string{"a/c.go"}}, nil},
		"long":                           {Task{Body: strings.Repeat("x", LongBody+1) + done, Paths: []string{"a/c.go"}}, []Kind{LongText}},
		"long, many paths": {Task{Body: strings.Repeat("x", LongBody+1) + done,
			Paths: []string{"a/b.go", "a/b_test.go", "docs/x.md", "docs/"}}, nil},
		"heading plain bullets": {Task{Body: "## Done when\n- it works\n- docs\n", Paths: []string{"a/c.go"}}, nil},
		"heading numbered":      {Task{Body: "## Done when\n1. it works\n", Paths: []string{"a/c.go"}}, nil},
		"bold label bullets":    {Task{Body: "**Done when:**\n* it works\n", Paths: []string{"a/c.go"}}, nil},
		"inline bold label":     {Task{Body: "**Done when:** it works.", Paths: []string{"a/c.go"}}, nil},
		"inline plain label":    {Task{Body: "Done when: it works.", Paths: []string{"a/c.go"}}, nil},
		"heading no items":      {Task{Body: "## Done when\n\n", Paths: []string{"a/c.go"}}, []Kind{NoDoneWhen}},
		"prose is not a label":  {Task{Body: "Done when the tests pass.", Paths: []string{"a/c.go"}}, []Kind{NoDoneWhen}},
		"wide glob":             {Task{Body: done, Paths: []string{"many/**"}}, []Kind{WidePath}},
		"wide folder":           {Task{Body: done, Paths: []string{"many/"}}, []Kind{WidePath}},
		"just under wide":       {Task{Body: done, Paths: []string{"some/**"}}, nil},
		"new test file":         {Task{Body: done, Paths: []string{"a/c.go", "a/c_new_test.go"}}, []Kind{NewFileNote}},
		"new doc file":          {Task{Body: done, Paths: []string{"a/c.go", "docs/new.md"}}, []Kind{NewFileNote}},
		"new source file":       {Task{Body: done, Paths: []string{"a/new.go"}}, []Kind{PathNoMatch}},
		"new test, no folder":   {Task{Body: done, Paths: []string{"zz/new_test.go"}}, []Kind{PathNoMatch}},
		"new test glob":         {Task{Body: done, Paths: []string{"a/new*_test.go"}}, []Kind{PathNoMatch}},
		"several":               {Task{Body: "x", Paths: nil, After: []int{9}}, []Kind{NoPaths, UnknownAfter, NoDoneWhen}},
	}
	for name, c := range cases {
		k := known
		if name == "nil known" {
			k = func(int) bool { return true }
		}
		got := Check(c.task, k, files)
		var kinds []Kind
		for _, p := range got {
			kinds = append(kinds, p.Kind)
			if p.Message == "" {
				t.Errorf("%s: %s has no message", name, p.Kind)
			}
			if p.Warning != (p.Kind == LongText || p.Kind == WidePath || p.Kind == NoTestFile || p.Kind == NewFileNote || p.Kind == PathNoMatch) {
				t.Errorf("%s: %s warning = %v", name, p.Kind, p.Warning)
			}
		}
		if len(kinds) != len(c.want) {
			t.Errorf("%s: got %v, want %v", name, kinds, c.want)
			continue
		}
		for i := range kinds {
			if kinds[i] != c.want[i] {
				t.Errorf("%s: got %v, want %v", name, kinds, c.want)
			}
		}
	}
}

func TestCheckNoTree(t *testing.T) {
	t.Parallel()
	got := Check(Task{Body: "Done when:\n- [ ] x", Paths: []string{"a/b.go"}}, nil, nil)
	for _, p := range got {
		if p.Kind == NoTestFile {
			t.Errorf("warned without a tree: %v", p)
		}
	}
}

func TestCheckNilKnownRefusesAfter(t *testing.T) {
	t.Parallel()
	got := Check(Task{Body: "Done when:\n- [ ] x", Paths: []string{"a"}, After: []int{1}}, nil, []string{"a"})
	if len(got) != 1 || got[0].Kind != UnknownAfter {
		t.Errorf("got %v", got)
	}
}
