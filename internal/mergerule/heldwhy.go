package mergerule

import (
	"strconv"

	"github.com/mergepace/mergepace/internal/wording"
)

// heldFilesShown is how many files a held reason names; the rest are
// counted ("and 2 more").
const heldFilesShown = 3

// HeldWhy is, in one or two sentences, why decision d of p for f waits for
// a review, naming the file or the rule that asks for it (#1807): "It also
// changes src/app.py, which isn't in its task. A reviewer must say that's
// fine." It is worked out once, with the decision, from the same facts, so
// a page shows it as saved and never works it out again. "" when d doesn't
// wait for an approval, or when its line names no file (the page then says
// what its line asks, as before).
func HeldWhy(p Policy, f Facts, d Decision) string {
	if d.Allowed || d.ChecksOnly || f.Draft || d.Rule <= 0 || d.Rule > len(p.Rules) {
		return ""
	}
	who := heldWho(d.Outcome)
	if who == "" {
		return ""
	}
	when := p.WithRiskyFiles(f.RiskyFiles).Rules[d.Rule-1].When
	switch {
	case when.OutsidePaths && f.Task != "":
		if f.OutsideUnread || f.Partial {
			return "Not every file it changes could be read, so some may be outside its task. " + who + " must say that's fine."
		}
		if len(f.Outside) == 0 {
			return ""
		}
		verb := "aren't"
		if len(f.Outside) == 1 {
			verb = "isn't"
		}
		return "It also changes " + heldFiles(f.Outside, "file", "files") + ", which " + verb + " in its task. " + who + " must say that's fine."
	case len(when.Touches) > 0:
		var hit []string
		for _, file := range f.touched() {
			if anyFold(when.Touches, file) {
				hit = append(hit, file)
			}
		}
		switch len(hit) {
		case 0:
			return ""
		case 1:
			return "It changes " + hit[0] + ", a risky file. " + who + " must approve it."
		}
		return "It changes risky files: " + heldFiles(hit, "", "") + ". " + who + " must approve it."
	}
	return ""
}

// heldWho is who must look at a pull request whose line asks for o: "A
// reviewer", "2 reviewer agents", "A person"; "" for an outcome that asks
// for no approval.
func heldWho(o Outcome) string {
	switch o.Kind {
	case ReviewerAgent:
		if n := o.ReviewersNeeded(); n > 1 {
			return strconv.Itoa(n) + " reviewer agents"
		}
		return "A reviewer"
	case People:
		if n := o.PeopleNeeded(); n > 1 {
			return strconv.Itoa(n) + " people"
		}
		return "A person"
	}
	return ""
}

// heldFiles names at most heldFilesShown of files, and counts the rest:
// "a, b, c and 2 more files" (or "a, b, c and 2 more" with no noun).
func heldFiles(files []string, one, many string) string {
	if len(files) <= heldFilesShown {
		return wording.AndList(files)
	}
	more := len(files) - heldFilesShown
	rest := strconv.Itoa(more) + " more"
	if one != "" {
		rest += " " + wording.Plural(more, one, many)
	}
	return wording.AndList(append(files[:heldFilesShown:heldFilesShown], rest))
}
