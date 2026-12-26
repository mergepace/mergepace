package weakspot

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/taskform"
	"github.com/mergepace/mergepace/internal/wording"
)

// maxTitle is the longest an issue's title may be (docs/design/messages).
const maxTitle = 60

// ExactFrom is the fewest workspaces an exact number is written for: a
// smaller number could point to someone.
const ExactFrom = 10

// Title is the title of s's issue, and how the issue is found again: no two
// spots share one.
func Title(s Spot) string {
	t, _ := Words(s)
	if t = strings.ReplaceAll(t, "`", ""); len([]rune(t)) <= maxTitle {
		return t
	}
	sum := sha256.Sum256([]byte(string(s.Kind) + " " + s.What))
	id := " (" + hex.EncodeToString(sum[:3]) + ")"
	return wording.Clip(t, maxTitle-len(id)) + id
}

// Task is the text of f's issue, made only from fixed words and numbers
// that can't point to anyone. versions are the server's versions to name.
func Task(f Found, versions []string) (title, body string, err error) {
	if !Known(f.Spot) {
		return "", "", fmt.Errorf("weak spots: %s has no words, so it opens no task", f.Spot.Kind)
	}
	title = Title(f.Spot)
	what, line := Words(f.Spot)
	m := message.Message{What: what, Why: line + " Seen in the last " + fmt.Sprint(WindowDays) + " days in " + Where(f),
		Detail: details(f, versions)}
	if f.Proposal {
		m.Next = "a person decides. A default or a rule that gets looser changes for every team, so no agent takes this. If it should change, write a task for it; if not, close this."
		return title, message.Issue(m).Body, nil
	}
	m.Next = "make it happen in a test first, then fix the cause. If you can't make it happen, give the task back and say what you tried."
	t := taskform.Task{Title: title, DoneWhen: []string{prove(f.Spot.Kind), "The cause is fixed, and what it shows or counts stays as strict as before."},
		Design: "docs/design/weakspots/README.md", NotInTask: "changing a default, a limit, a permission or who may approve. Say so on the issue if the fix needs one."}
	r, err := message.TaskIssue(m, "", t)
	return title, r.Body, err
}

// prove is what shows the problem before the fix.
func prove(k Kind) string {
	switch k {
	case SetupStopped, PressFailed, SlowPage:
		return "A test that opens the page or sends the form as a person does fails before the fix and passes after it."
	}
	return "A case in the simulator (`internal/sim`), or a test, fails before the fix and passes after it."
}

// Where says which workspaces f was seen in, for a public text: an exact
// number only from ExactFrom on.
func Where(f Found) string {
	switch {
	case f.Workspaces >= ExactFrom:
		return fmt.Sprintf("%d workspaces", f.Workspaces)
	case f.Why == SharedBy3:
		return fmt.Sprintf("%d or more workspaces", MinWorkspaces)
	case f.Why == OwnWorkspace:
		return "our own workspaces"
	}
	return "one or two workspaces"
}

var commit = regexp.MustCompile(`^[0-9A-Za-z._-]{1,40}$`)

func details(f Found, versions []string) []string {
	out := []string{"- Weak spot: `" + string(f.Spot.Kind) + "`, `" + f.Spot.What + "`."}
	if f.Tally.Chances >= MinChances && f.Spot.Kind != WrongDefault {
		out = append(out, "- How often: "+share(f.Tally)+" of the times it could have.")
	}
	if f.Why == SharedBy3 { // each is shared by MinWorkspaces workspaces
		var ts []string
		for _, t := range f.Types {
			if w := TypeWords(t); w != "" {
				ts = append(ts, w)
			}
		}
		if len(ts) > 0 {
			out = append(out, "- Shared by most of those repositories: "+strings.Join(ts, ", ")+".")
		}
	}
	var vs []string
	for _, v := range versions {
		if commit.MatchString(v) && len(vs) < 5 {
			vs = append(vs, "`"+v+"`")
		}
	}
	if len(vs) > 0 {
		out = append(out, "- "+wording.Plural(len(vs), "Version", "Versions")+": "+strings.Join(vs, ", ")+". This doesn't say which change did it.")
	}
	out = append(out, "- No names are here on purpose: Mergepace adds up numbers and never says whose they are.")
	if f.Proposal {
		return out
	}
	return append(out, fmt.Sprintf("- %d days after the fix is live, Mergepace compares it with the %d days before this task and says here whether it helped.", CheckDays, CheckDays))
}

func share(t Tally) string {
	p := 100 * t.Count / t.Chances
	if p == 0 {
		return "under 1%"
	}
	return fmt.Sprintf("about %d%%", min(p, 100))
}

// List is the found spots as the server's own improver gets them: kinds,
// whats and numbers, never whose.
func List(found []Found) []Item {
	var out []Item
	for _, f := range found {
		if title, _ := Words(f.Spot); title != "" && Known(f.Spot) && len(out) < listMax {
			out = append(out, Item{Kind: f.Spot.Kind, What: f.Spot.What, Says: title, Where: Where(f), Count: f.Tally.Count, OutOf: f.Tally.Chances})
		}
	}
	return out
}

const listMax = 50

// Item is one line of List.
type Item struct {
	Kind  Kind   `json:"kind"`
	What  string `json:"what"`
	Says  string `json:"says"`
	Where string `json:"where"`
	Count int    `json:"count"`
	OutOf int    `json:"out_of"`
}
