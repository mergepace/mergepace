package web

import (
	"context"
	"net/http"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
)

// Picking Careful, Balanced or Fast, on Rules itself (rulesparts.go) or on the
// first run (firstrun.go). The pick goes through saveAnswer, as every answer
// does, and is answered where it was made: a stricter level saves at once, one
// that lets more through is asked about under the choice, and so is said there
// why nothing was saved ("level-ask" in parts.html). Change who may merge
// (changemerge.go) answers its own picks, with every choice and each open pull
// request.

// rulesLevelPage is the form field a pick on Rules sends (page=rules).
const rulesLevelPage = "rules"

// pickedLevel reports whether r picks a level where the three are asked about.
func pickedLevel(r *http.Request) bool {
	page := r.PostFormValue("page")
	return page == rulesLevelPage || page == firstRunPage
}

// showPick marks level name in levels, picked but not saved, as the person
// left it.
func showPick(levels *uiChoices, name string) {
	for i := range levels.Items {
		level, _, _ := strings.Cut(strings.TrimPrefix(levels.Items[i].Value, "answer:"), ":")
		levels.Items[i].On = level == name
	}
}

// riskyReader is who reads risky files under level name, as the three levels
// don't say: a reviewer agent (agent) when one reads them now,
// as a new level changes nothing it doesn't say, and when nobody but whoever
// opens a pull request can approve one here (alone), as a person never could;
// else a person. The level in force keeps the reader it has.
func (s *Server) riskyReader(ctx context.Context, repo, name string, base config.Config) (agent, alone bool) {
	st, _, err := s.editChecked(ctx, repo)
	if err != nil {
		st = s.Settings.For(repo)
	}
	cur := st.Apply(base).Merge
	on, agent := answerOf(cur)
	if agent || on == name {
		return agent, false
	}
	n, known := s.approversForRules(ctx, repo, cur.Reviewers)
	alone = known && n == 0
	return alone, alone
}

// renderPick answers a pick that saved nothing on the page it was made on:
// with pick's question when it asks first, else with what f.Answers says. On
// Rules only the part under the choice is drawn, unless the page was out of
// date (its version would refuse the next pick too).
func (s *Server) renderPick(w http.ResponseWriter, r *http.Request, repo string, f *mergeForm, pick *answerConfirm) {
	v := s.changeMergeViewFor(r, repo, f)
	if pick != nil {
		v = s.changeMergeAsk(r, repo, f, pick)
	}
	if !pickedLevel(r) {
		s.renderChangeMerge(w, r, repo, v)
		return
	}
	v.Held = s.heldShown(r.Context(), repo)
	f.Level = v
	if f.Answers.Problem == "" {
		f.Answers.Problem = strings.Join(f.Answers.Refused, " ")
	}
	switch {
	case v.Page == firstRunPage:
		s.firstRunAnswer(w, r, repo, f)
	case r.Header.Get("HX-Target") != rulesBodyID || f.Answers.Stale:
		s.renderRules(w, r, repo, f, nil)
	default:
		w.Header().Set("HX-Retarget", "#level-ask")
		w.Header().Set("HX-Reswap", "innerHTML")
		s.renderHX(w, r, "rules", "level-ask", f)
	}
}

// levelAnswered reports whether r is Rules answering a pick of its choice: all
// it says stands around the choice, so the folds stay closed.
func levelAnswered(r *http.Request) bool {
	if r.Method == http.MethodPost {
		return pickedLevel(r)
	}
	return r.URL.Query().Get("saved") == savedAnswer
}

// SaidUI is why the pick just made changed nothing; nil when it has nothing
// to say.
func (v *answersView) SaidUI() *uiNotice {
	switch {
	case v.Problem != "":
		return uiToneNotice(toneBad, v.Problem, nil)
	case v.Stale:
		return uiToneNotice(toneWarn, "Nothing was saved: these rules changed since you opened the page. Here they are as they are now; pick again if you still want to change them.", nil)
	case v.Unchanged:
		return &uiNotice{Text: "Nothing changed. This was already the choice."}
	}
	return nil
}

// Question is the heading of a level that asks first.
func (v *changeMergeView) Question() string {
	now := v.Current
	if now == ownRulesNow {
		now = "your own rules"
	}
	return v.Pick.Title + " instead of " + now + "?"
}

// About is what the level picked does, in the answers' own sentences.
func (v *changeMergeView) About() string {
	about := answerText(v.Pick.Name, v.Answers.Merges, v.Pick.Risky == riskyReviewerChoice, v.Answers.NoApprovers)
	return strings.TrimSuffix(about, " Fastest.") // said of a card among others
}

// AloneText is why a reviewer agent reads risky files where nobody else can
// approve; the link to add a reviewer account follows it.
func (*changeMergeView) AloneText() string {
	return noApproversSentence + " A reviewer agent reads risky files instead."
}

// OpenNow is what the open pull requests would do under the pick, "" when
// that isn't known for any.
func (v *changeMergeView) OpenNow() string {
	if l := v.PRs; l == nil || l.Merge+l.Wait == 0 {
		return ""
	}
	return "Your open pull requests: " + v.PRs.counts() + "."
}
