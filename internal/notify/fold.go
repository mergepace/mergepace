package notify

import (
	"fmt"
	"regexp"
	"strings"
)

// oldLauncher is a launcher as older lines named it, "l-1a2b (claude_code_task
// builder+reviewer, api.example.com)": lines kept before launchers were named
// by their roles still hold it.
var oldLauncher = regexp.MustCompile(`\b[Ll]-[0-9a-z]+ \(([^,()]*)(?:,[^()]*)?\)`)

// plainLauncher says an old line's launcher by its roles ("the builder and
// reviewer agent"), never its ID, kind or host.
func plainLauncher(text string) string {
	return oldLauncher.ReplaceAllStringFunc(text, func(m string) string {
		return "the " + launcherRoles(m)
	})
}

// A problem notification and the line that ends it: tests failing on main
// and passing again, a launcher that stopped and works again.
var fixedBy = map[string]string{KindMainRed: KindMainGreen, KindLauncherBroken: KindLauncherFixed}

// family says which problem an item is about (its repository, and for a
// launcher which one), and whether the item is the fix line.
func family(it Item) (key string, problem, fix bool) {
	for p, f := range fixedBy {
		if it.Kind != p && it.Kind != f {
			continue
		}
		key = strings.ToLower(it.Repo) + "|" + p
		if p == KindLauncherBroken {
			_, rest, _ := strings.Cut(it.Key, ":")
			id, _, _ := strings.Cut(rest, ":")
			key += "|" + id
		}
		return key, it.Kind == p, it.Kind == f
	}
	return "", false, false
}

// Fold makes the repeats of a problem one line, so a list doesn't say the
// same thing seven times. items are newest first. For each repository's
// problem (tests failing on main, a launcher that stopped):
//   - when the newest line is its fix, the problem lines and the fix lines
//     become one line, "Tests failed on main in acme/app 7 times, each
//     fixed." (a single failure and its fix say "…failed and passes
//     again."), at the fix's place;
//   - when the newest line is the problem, still open, only it stays, and
//     says how many times before it failed;
//   - the folded line is New when any line it replaces is.
//
// Recovery notices that came within RecoveryFoldFor of each other fold
// into one line too (foldRecovery).
func Fold(items []Item) []Item {
	items = foldRecovery(items)
	type group struct {
		first    int // index of the newest line
		problems int
		anyNew   bool
		fixed    bool // the newest line is the fix
	}
	groups := map[string]*group{}
	for i, it := range items {
		k, problem, fix := family(it)
		if k == "" || (!problem && !fix) {
			continue
		}
		g := groups[k]
		if g == nil {
			g = &group{first: i, fixed: fix}
			groups[k] = g
		}
		if problem {
			g.problems++
		}
		g.anyNew = g.anyNew || it.New
	}
	out := make([]Item, 0, len(items))
	for i, it := range items {
		if it.Kind == KindLauncherBroken || it.Kind == KindLauncherFixed {
			it.Text = plainLauncher(it.Text)
		}
		k, _, _ := family(it)
		g := groups[k]
		if g == nil {
			out = append(out, it)
			continue
		}
		if g.first != i {
			continue // folded into the newest line
		}
		it.New = g.anyNew
		switch {
		case g.fixed && it.Kind == KindMainGreen:
			if g.problems > 1 {
				it.Text = fmt.Sprintf("Tests failed on main in %s %d times, each fixed.", it.Repo, g.problems)
			} else if g.problems == 1 {
				it.Text = "Tests failed on main in " + it.Repo + " and pass again."
			}
		case g.fixed && it.Kind == KindLauncherFixed:
			if g.problems > 1 {
				it.Text = fmt.Sprintf("%s stopped starting %d times, each fixed.", launcherNoun(it.Text), g.problems)
			}
		case g.problems > 1:
			it.Text = strings.TrimSuffix(it.Text, ".") + fmt.Sprintf(". It has failed %d times lately.", g.problems)
		}
		out = append(out, it)
	}
	return out
}

// launcherNoun is "The reviewer agent" from "The reviewer agent starts
// again in acme/app.", or "Agents" when it names none.
func launcherNoun(text string) string {
	if n, _, ok := strings.Cut(text, " starts again"); ok && strings.HasPrefix(n, "The ") {
		return n
	}
	return "Agents"
}
