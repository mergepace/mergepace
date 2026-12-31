package web

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/looser"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// Skills waiting for an admin (#179; docs/design/projects, "Skills:
// references agents follow", "Who changes them"): adding a skill, changing
// its when or roles, or accepting a new version of one is a Needs-you item
// for every admin of the skill's level, since a skill's text is
// instructions agents act on: "Skill systematic-debugging added for
// builders by octo", with Keep and Remove. Keep closes the item; Remove
// takes the skill out of the level's references (a "Looser:" change, its
// line shown before the press) and closes the item. Both go in the level's
// audit (store.DB.DecideSkillReview). The items are saved, so a restart or
// another server copy shows the same ones. A repository's show in Today's
// Needs you for its admins; an organization's or a project's in its Rules
// for agents section, for its admins. Only a code host role decides, from
// a web sign-in, as for adding a reference: a role given in Mergepace alone
// never does, and neither does an access key.

// The actions of a skill review: the level pages post them to their Rules
// for agents section, a repository's Today to skillReviewPath.
const (
	skillKeepAction   = "skill_keep"
	skillRemoveAction = "skill_remove"
	// skillKeepAllAction keeps the group the posted skill is in.
	skillKeepAllAction = "skill_keep_all"
)

// skillEachParam is the query that shows a group's skills one by one.
const skillEachParam = "skills"

// skillReviewPath is, under a repository's path, where Today's Keep and
// Remove post.
const skillReviewPath = "/skills/review"

// skillReviewFormMax bounds the form Keep or Remove posts.
const skillReviewFormMax = 8 << 10

const (
	skillReviewGone     = "That skill isn't waiting any more. The list below is as it is now."
	skillReviewNoDB     = "This server keeps no database, so skills can't be kept or removed here. Whoever runs it sets DATABASE_URL."
	skillReviewProblem  = "Nothing changed: the skill couldn't be kept or removed just now. Try again in a minute."
	skillReviewRefused  = "Only an admin of this repository can keep or remove its skills. Ask one of them."
	skillReviewNoLooser = "Nothing was removed: the change it makes looser wasn't confirmed. Open Remove and press Remove it."
)

// skillNeed is one thing waiting for an admin, as Today keeps it: a skill,
// or (Together, all of them with the first one's fields above) the skills
// added in one save, which are one item (groupSkillReviews). So counting
// the items counts what needs a person once.
type skillNeed struct {
	store.SkillReview
	Together []store.SkillReview
}

// SkillReviewStore keeps the skills waiting for an admin (*store.DB),
// found on the launcher store by type assertion as ReferenceStore is.
type SkillReviewStore interface {
	AskSkillReview(ctx context.Context, r store.SkillReview) error
	SkillReviews(ctx context.Context, level, at string) ([]store.SkillReview, error)
	DecideSkillReview(ctx context.Context, level, at string, id int64, decision string, by store.Who, levelRef levels.Ref, now time.Time) (store.SkillReview, bool, error)
}

var _ SkillReviewStore = (*store.DB)(nil)

// skillReviewStore is the store skill reviews use, or nil.
func (s *Server) skillReviewStore() SkillReviewStore {
	if s.Launch.Store != nil {
		if rs, ok := s.Launch.Store.(SkillReviewStore); ok {
			return rs
		}
	}
	return nil
}

// skillChanges are the reviews a save of a level's references from was to
// next asks for: a skill that wasn't there (added, or renamed), and one
// whose when or roles changed. A document, a skill removed and a skill
// whose title alone changed ask for none. Level, At and By are the
// caller's.
func skillChanges(was, next []agentrules.Reference) []store.SkillReview {
	before := map[string]agentrules.Reference{}
	for _, r := range agentrules.CleanReferences(was) {
		if r.IsSkill() {
			before[r.Key()] = r
		}
	}
	var out []store.SkillReview
	for _, r := range agentrules.CleanReferences(next) {
		if !r.IsSkill() {
			continue
		}
		change := store.SkillAdded
		if old, ok := before[r.Key()]; ok && old.Name == r.Name {
			if old.When == r.When && slices.Equal(old.Roles, r.Roles) {
				continue
			}
			change = store.SkillChanged
		}
		out = append(out, store.SkillReview{Name: r.Name, RefKey: r.Key(), Roles: r.Roles, Change: change})
	}
	return out
}

// removedSkillKeys are the keys of the skills in was that next no longer
// lists.
func removedSkillKeys(was, next []agentrules.Reference) map[string]bool {
	now := map[string]bool{}
	for _, r := range agentrules.CleanReferences(next) {
		now[r.Key()] = true
	}
	gone := map[string]bool{}
	for _, r := range agentrules.CleanReferences(was) {
		if r.IsSkill() && !now[r.Key()] {
			gone[r.Key()] = true
		}
	}
	return gone
}

// closeRemovedSkillReviews closes the open reviews of the skills a save of
// the level's references (level, at) took away, as removed by who: the
// skill is gone already, so its item has nothing left to ask (#965). It
// reads nothing from the code host unless a removed skill has an open
// review: levelRef, the level for the audit, is asked for only then. A
// review that can't be closed is logged: the save it follows is made, and
// pressing Remove on the item still closes it.
func closeRemovedSkillReviews(ctx context.Context, db SkillReviewStore, log *slog.Logger, now time.Time, level, at string, who store.Who, levelRef func() (levels.Ref, error), was, next []agentrules.Reference) {
	gone := removedSkillKeys(was, next)
	if len(gone) == 0 || db == nil {
		return
	}
	open, err := db.SkillReviews(ctx, level, at)
	if err != nil {
		log.Warn("skills: couldn't read the items waiting for the level's admins", "level", level, "at", at, "err", err)
		return
	}
	var ref levels.Ref
	for _, rv := range open {
		if !gone[rv.RefKey] {
			continue
		}
		if ref.ID == "" {
			var err error
			if ref, err = levelRef(); err != nil {
				log.Warn("skills: couldn't read the level to close the items of removed skills", "level", level, "at", at, "err", err)
				return
			}
		}
		if _, _, err := db.DecideSkillReview(ctx, level, at, rv.ID, store.SkillRemoved, who, ref, now); err != nil {
			log.Warn("skills: couldn't close the item of a removed skill", "level", level, "at", at, "skill", rv.Name, "err", err)
		}
	}
}

// askSkillReviews saves reviews for the level (level, at) as done by by,
// now. A review that can't be saved is logged: the save it follows is
// made already, and the audit has it.
func (s *Server) askSkillReviews(ctx context.Context, level, at, by string, reviews []store.SkillReview) {
	if len(reviews) == 0 {
		return
	}
	db := s.skillReviewStore()
	if db == nil {
		return
	}
	now := s.Now() // one moment for the whole save: it is what groups them
	for _, rv := range reviews {
		rv.Level, rv.At, rv.By, rv.Made = level, at, by, now
		if err := db.AskSkillReview(ctx, rv); err != nil {
			s.Log.Warn("skills: couldn't save the item for the level's admins", "level", level, "at", at, "skill", rv.Name, "err", err)
		}
	}
}

// levelSkillsChanged asks for the reviews a saved change of the call's
// organization's or project's references makes (skillChanges, from the
// references the level had before), done by by: every save of a level's
// references comes here (saveLevelChangesAs), the Rules page's and the
// settings API's alike.
func (s *Server) levelSkillsChanged(ctx context.Context, by heldBy, c *levelCall, changes []store.Change) {
	i := slices.IndexFunc(changes, func(ch store.Change) bool { return ch.Setting == levels.References })
	level, at, ok := levelRefSpot(c)
	if i < 0 || !ok || by.server {
		return
	}
	var was, next []agentrules.Reference
	if c.own != nil {
		was, _ = c.own.Level.Settings[levels.References].Value.([]agentrules.Reference)
	}
	if changes[i].Op == store.SetValue {
		next, _ = changes[i].Value.([]agentrules.Reference)
	}
	s.askSkillReviews(ctx, level, at, by.who().Login, skillChanges(was, next))
	closeRemovedSkillReviews(ctx, s.skillReviewStore(), s.Log, s.Now(), level, at, by.who(), func() (levels.Ref, error) { return c.ref, nil }, was, next)
}

// askSkillAccepted asks for the review of ref's new version, accepted by
// by, when ref is a skill.
func (s *Server) askSkillAccepted(ctx context.Context, level, at, by string, ref agentrules.Reference) {
	if !ref.IsSkill() {
		return
	}
	s.askSkillReviews(ctx, level, at, by, []store.SkillReview{{Name: ref.Name, RefKey: ref.Key(), Roles: ref.Roles, Change: store.SkillAccepted}})
}

// skillReviewTitle is a review's sentence: "Skill debugging added for
// builders by octo".
func skillReviewTitle(r store.SkillReview) string {
	what := "added"
	switch r.Change {
	case store.SkillChanged:
		what = "changed"
	case store.SkillAccepted:
		what = "updated to a new version"
	}
	out := "Skill " + r.Name + " " + what + " for " + skillRolesText(r.Roles)
	if by := strings.TrimSpace(r.By); by != "" {
		out += " by " + by
	}
	return out
}

// skillRemoveLooser is the "Looser:" line Remove makes: the skill is no
// longer sent, from where ("this repository", "organization acme").
func skillRemoveLooser(where, name string) []string {
	return []string{settings.ReferencesNotSentLine(where, []string{name})}
}

// skillReviewRow is one review as a Needs-you row: Keep (filled) posts
// keep, and Remove folds the "Looser:" line over remove's button. keep
// and remove are the two buttons, built by the page that shows the row.
func skillReviewRow(r store.SkillReview, where string, keep, remove *uiAction) uiRow {
	id := "skill-review-" + strconv.FormatInt(r.ID, 10)
	ask := uiLooserAsk(id+"-ask", remove, nil, skillRemoveLooser(where, r.Name)...).In(looser.Of(looser.RemoveSkill))
	return uiRow{ID: id, Title: "Keep or remove: " + lowerFirst(skillReviewTitle(r)), Line: "Agents act on a skill's text. Keep it, or remove it from " + where + ".",
		Pill:   &uiPill{Text: "Skill", Tone: toneWarn},
		Fold:   &uiFold{Summary: "Remove", Looser: ask},
		Action: keep}
}

// skillReviewsOf are the open reviews of a level; nil without a database,
// or when they can't be read (logged).
func (s *Server) skillReviewsOf(ctx context.Context, level, at string) []store.SkillReview {
	db := s.skillReviewStore()
	if db == nil {
		return nil
	}
	got, err := db.SkillReviews(ctx, level, at)
	if err != nil {
		s.Log.Warn("skills: couldn't read the items waiting for the level's admins", "level", level, "at", at, "err", err)
		return nil
	}
	return got
}

// skillNeedsFor are repo's skills waiting for its admins, for Today's
// Needs you: only for a viewer who may change its settings (an access
// answer from the pages, never an agent), read from the database only.
func (s *Server) skillNeedsFor(ctx context.Context, r *http.Request, repo string) []skillNeed {
	if agentCall(r) || s.skillReviewStore() == nil {
		return nil
	}
	if ok, err := s.editAccess(ctx, r, repo, false); err != nil || !ok {
		return nil
	}
	at := strings.ToLower(repo)
	return skillNeedItems(s.skillReviewsOf(ctx, store.RefLevelRepository, at), s.skillAlone(ctx, store.RefLevelRepository, at), r.URL.Query().Get(skillEachParam) == "each")
}

// skillNeedRow is one of repo's skills waiting, as Today's Needs-you row.
func (d liveData) skillNeedRow(rv store.SkillReview) uiRow {
	id := strconv.FormatInt(rv.ID, 10)
	lines := skillRemoveLooser("this repository", rv.Name)
	return skillReviewRow(rv, "this repository",
		d.needPost("Keep", skillReviewPath, "skill", id, "decision", "keep"),
		d.needPost("Remove it", skillReviewPath, "skill", id, "decision", "remove", "confirm", looserKey(lines)))
}

// skillNeedRows are repo's skills waiting as Today's rows: a group of skills
// added together is one.
func (d liveData) skillNeedRows() []uiRow {
	var out []uiRow
	for _, n := range d.Skills {
		if len(n.Together) < 2 {
			out = append(out, d.skillNeedRow(n.SkillReview))
			continue
		}
		out = append(out, skillGroupRow(n.Together,
			d.needPost("Keep all", skillReviewPath, "skill", strconv.FormatInt(n.ID, 10), "decision", "keep_all"),
			repoPath(d.Repo)+"?"+skillEachParam+"=each#waiting"))
	}
	return out
}

// skillReviewDecide is POST /r/{owner}/{name}/skills/review: Keep or
// Remove (form fields skill, its ID, and decision, keep or remove) on one
// of the repository's skills waiting. Only a person on the pages who may
// change the repository's settings, asked fresh from the code host; an
// access key, the shared token or the connector never. Remove takes the
// skill out of the repository's references only with its "Looser:" line
// confirmed (confirm), saved through the settings lock, then closes the
// item; Keep only closes it. Anything that can't be checked or saved
// changes nothing (fail closed).
func (s *Server) skillReviewDecide(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Only a person on Mergepace's pages can keep or remove a skill: access keys, the server-wide access key and the connector can't. Open the repository's Today page and press Keep or Remove under Needs you.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, skillReviewFormMax)
	if err := r.ParseForm(); err != nil {
		s.liveFail(w, r, repo, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	if agentCall(r) {
		s.liveFail(w, r, repo, msgAgentsCantChangeSettings, http.StatusForbidden)
		return
	}
	switch may, problem := s.mayEdit(r.Context(), r, repo); {
	case problem != "":
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, problem, http.StatusServiceUnavailable)
		return
	case !may:
		s.liveFail(w, r, repo, skillReviewRefused, http.StatusForbidden)
		return
	}
	db := s.skillReviewStore()
	if db == nil || s.Settings == nil {
		s.liveFail(w, r, repo, skillReviewNoDB, http.StatusServiceUnavailable)
		return
	}
	remove := r.PostFormValue("decision") == "remove"
	keepAll := r.PostFormValue("decision") == "keep_all"
	if !remove && !keepAll && r.PostFormValue("decision") != "keep" {
		s.liveFail(w, r, repo, "Nothing changed. Reload the page and try again.", http.StatusUnprocessableEntity)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	at := strings.ToLower(repo)
	id, _ := strconv.ParseInt(r.PostFormValue("skill"), 10, 64)
	rv, found := findSkillReview(s.skillReviewsOf(ctx, store.RefLevelRepository, at), id)
	if !found || (keepAll && skillGroupOf(s.skillReviewsOf(ctx, store.RefLevelRepository, at), s.skillAlone(ctx, store.RefLevelRepository, at), id) == nil) {
		s.liveFail(w, r, repo, skillReviewGone, http.StatusConflict)
		return
	}
	// The decision goes in the repository's audit, so its level is needed
	// first: without it nothing changes.
	sr, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil {
		s.Log.Warn("skills: couldn't read the repository for the audit, so nothing changed", "repo", repo, "err", err)
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, "Nothing changed: the repository can't be read from the code host just now. Try again in a minute.", http.StatusServiceUnavailable)
		return
	}
	by := s.heldByOf(r)
	decision := store.SkillKept
	if keepAll {
		level := levels.Ref{Kind: levels.Repo, ID: store.RepoKey(sr.Host, sr.RepoID), Name: sr.Name}
		kept, err := s.keepSkillGroup(ctx, store.RefLevelRepository, at, id, by.who(), level)
		if err != nil {
			s.Log.Warn("skills: couldn't close the items", "repo", repo, "err", err)
			w.Header().Set("Retry-After", "60")
			s.liveFail(w, r, repo, skillReviewProblem, http.StatusServiceUnavailable)
			return
		}
		s.Log.Info("skills kept together", "repo", repo, "skills", len(kept), "by", s.user(r))
		if s.liveApply(w, r, repo, func(d *liveData) {
			d.Skills = slices.DeleteFunc(d.Skills, func(x skillNeed) bool {
				return slices.ContainsFunc(kept, func(k store.SkillReview) bool { return k.ID == x.ID })
			})
		}) {
			return
		}
		http.Redirect(w, r, repoPath(repo)+"#waiting", http.StatusSeeOther)
		return
	}
	if remove {
		decision = store.SkillRemoved
		if postedConfirm(r) != looserKey(skillRemoveLooser("this repository", rv.Name)) {
			s.liveFail(w, r, repo, skillReviewNoLooser, http.StatusConflict)
			return
		}
		removed := false
		if _, _, err := s.updateHeld(ctx, by, repo, func(st *settings.Settings) {
			next, gone := withoutSkill(st.AgentReferences, rv.Name)
			if removed = gone; gone {
				st.AgentReferences = next
				st.UpdatedBy, st.UpdatedAt = s.user(r), s.Now().UTC()
			}
		}); err != nil {
			code, msg, held := heldRefused(err, saveErrCode(w, err))
			if !held {
				msg = "Nothing was removed: " + msg
			}
			s.liveFail(w, r, repo, msg, code)
			return
		}
		if removed {
			s.Log.Info("settings change", "repo", repo, "by", s.user(r), "change", skillRemoveLooser("this repository", rv.Name)[0])
			s.afterAgentRules(repo)
		}
	}
	level := levels.Ref{Kind: levels.Repo, ID: store.RepoKey(sr.Host, sr.RepoID), Name: sr.Name}
	if _, done, err := db.DecideSkillReview(ctx, store.RefLevelRepository, at, rv.ID, decision, by.who(), level, s.Now()); err != nil {
		s.Log.Warn("skills: couldn't close the item", "repo", repo, "skill", rv.Name, "err", err)
		w.Header().Set("Retry-After", "60")
		s.liveFail(w, r, repo, skillReviewProblem, http.StatusServiceUnavailable)
		return
	} else if !done && !remove {
		s.liveFail(w, r, repo, skillReviewGone, http.StatusConflict)
		return
	}
	s.Log.Info("skill "+decision, "repo", repo, "skill", rv.Name, "by", s.user(r))
	if s.liveApply(w, r, repo, func(d *liveData) {
		d.Skills = slices.DeleteFunc(d.Skills, func(x skillNeed) bool { return x.ID == rv.ID })
	}) {
		return
	}
	http.Redirect(w, r, repoPath(repo)+"#waiting", http.StatusSeeOther)
}

// findSkillReview is the review with id among reviews.
func findSkillReview(reviews []store.SkillReview, id int64) (store.SkillReview, bool) {
	i := slices.IndexFunc(reviews, func(x store.SkillReview) bool { return x.ID == id })
	if id <= 0 || i < 0 {
		return store.SkillReview{}, false
	}
	return reviews[i], true
}

// withoutSkill is refs without the skill named name, and whether it was
// there.
func withoutSkill(refs []agentrules.Reference, name string) ([]agentrules.Reference, bool) {
	out := slices.DeleteFunc(slices.Clone(refs), func(x agentrules.Reference) bool {
		return isSkillRef(x) && strings.EqualFold(strings.TrimSpace(x.Name), name)
	})
	return out, len(out) != len(refs)
}

// levelWhere names the call's level as a "Looser:" line says it:
// "organization acme", "project Mobile app".
func levelWhere(c *levelCall) string {
	if c.ref.Kind == levels.Group {
		return "group " + cmpOr(c.project.Name, c.ref.Name)
	}
	return "workspace " + c.target.Owner
}

// levelSkillRows are the call's level's skills waiting, as rows of its
// Rules for agents section a (for its admins): Keep and Remove post to the
// section's own form handler (levelSkillDecide), as whole-page posts.
func (s *Server) levelSkillRows(ctx context.Context, a *agentRulesView, c *levelCall, each bool) []uiRow {
	level, at, ok := levelRefSpot(c)
	if !ok {
		return nil
	}
	where := levelWhere(c)
	var out []uiRow
	reviews := s.skillReviewsOf(ctx, level, at)
	groups := groupSkillReviews(reviews, s.skillAlone(ctx, level, at))
	if each {
		groups = nil
		for _, rv := range reviews {
			groups = append(groups, []store.SkillReview{rv})
		}
	}
	for _, g := range groups {
		if len(g) > 1 {
			id := strconv.FormatInt(g[0].ID, 10)
			keep := uiPostAction("Keep all", a.Post, "setting", a.Setting, "action", skillKeepAllAction, "skill", id)
			keep.Plain, keep.Primary = true, true
			out = append(out, skillGroupRow(g, keep, "?"+skillEachParam+"=each#skill-reviews"))
			continue
		}
		rv := g[0]
		id := strconv.FormatInt(rv.ID, 10)
		post := func(label, action string, pairs ...string) *uiAction {
			p := uiPostAction(label, a.Post, append([]string{"setting", a.Setting, "action", action, "skill", id}, pairs...)...)
			p.Plain = true
			return p
		}
		keep := post("Keep", skillKeepAction)
		keep.Primary = true
		out = append(out, skillReviewRow(rv, where, keep,
			post("Remove it", skillRemoveAction, "rv", a.RefsVersion, "confirm", looserKey(skillRemoveLooser(where, rv.Name)))))
	}
	return out
}

// levelSkillDecide is Keep or Remove (remove) on one of the call's level's
// skills waiting, posted to its Rules for agents section. The admin check
// is made already, fresh, with a role given in Mergepace alone refused.
// Remove takes the skill out of the level's references through the
// settings API's checks, only with its "Looser:" line confirmed, then
// closes the item; Keep only closes it. The decision is in the level's
// audit.
func (s *Server) levelSkillDecide(ctx context.Context, r *http.Request, c *levelCall, remove bool, show func(int, func(*agentRulesView))) {
	if r.PostFormValue("action") == skillKeepAllAction {
		s.levelSkillKeepAll(ctx, r, c, show)
		return
	}
	problem := func(code int, msg string) {
		show(code, func(a *agentRulesView) { a.Problem = msg })
	}
	db := s.skillReviewStore()
	level, at, ok := levelRefSpot(c)
	if db == nil || !ok {
		problem(http.StatusServiceUnavailable, skillReviewNoDB)
		return
	}
	id, _ := strconv.ParseInt(r.PostFormValue("skill"), 10, 64)
	rv, found := findSkillReview(s.skillReviewsOf(ctx, level, at), id)
	if !found {
		show(http.StatusConflict, func(a *agentRulesView) { a.Problem = skillReviewGone })
		return
	}
	decision := store.SkillKept
	if remove {
		decision = store.SkillRemoved
		where := levelWhere(c)
		if postedConfirm(r) != looserKey(skillRemoveLooser(where, rv.Name)) {
			problem(http.StatusConflict, skillReviewNoLooser)
			return
		}
		own, _ := c.own.Level.Settings[levels.References].Value.([]agentrules.Reference)
		if next, gone := withoutSkill(own, rv.Name); gone {
			version := c.own.Version(levels.References)
			if v, err := strconv.ParseInt(r.PostFormValue("rv"), 10, 64); err != nil || v != version {
				show(http.StatusConflict, func(a *agentRulesView) { a.Stale = true })
				return
			}
			ck, p := s.levelRulesChange(ctx, r, c, levels.References, next, len(next), []agentrules.Reference{}, version)
			if p == nil {
				p, _ = s.saveLevelChangesAs(ctx, s.heldByOf(r), c, ck)
			}
			if p != nil {
				problem(p.code, "Nothing was removed. "+p.detail)
				return
			}
			s.Log.Info("settings change", "owner", c.target.Owner, "by", s.user(r), "change", skillRemoveLooser(where, rv.Name)[0])
		}
	}
	if _, done, err := db.DecideSkillReview(ctx, level, at, rv.ID, decision, s.heldByOf(r).who(), c.ref, s.Now()); err != nil {
		s.Log.Warn("skills: couldn't close the item", "owner", c.target.Owner, "skill", rv.Name, "err", err)
		problem(http.StatusServiceUnavailable, skillReviewProblem)
		return
	} else if !done && !remove {
		show(http.StatusConflict, func(a *agentRulesView) { a.Problem = skillReviewGone })
		return
	}
	s.Log.Info("skill "+decision, "owner", c.target.Owner, "skill", rv.Name, "by", s.user(r))
	show(http.StatusOK, func(a *agentRulesView) {
		if remove {
			a.Saved = "Removed: agents no longer get the skill " + rv.Name + "."
		} else {
			a.Saved = "Kept: agents keep getting the skill " + rv.Name + "."
		}
	})
}

// groupSkillReviews splits open reviews into what Needs you shows as one
// item each (docs/design/knowledge, "What is used"): skills added in one
// save (the same person, the same moment) are one group of 2 or more; a
// skill that brings scripts (alone says so), a changed or updated one and a
// lone one are asked on their own. The order is the reviews' own.
func groupSkillReviews(rs []store.SkillReview, alone func(store.SkillReview) bool) [][]store.SkillReview {
	var out [][]store.SkillReview
	at := map[int]int{} // index in out of a group, by its first review's place in rs
	for i, r := range rs {
		if r.Change != store.SkillAdded || alone(r) {
			out = append(out, []store.SkillReview{r})
			continue
		}
		j := slices.IndexFunc(rs[:i], func(x store.SkillReview) bool {
			return x.Change == store.SkillAdded && !alone(x) && x.By == r.By && x.Made.Equal(r.Made)
		})
		if k, ok := at[j]; j >= 0 && ok {
			out[k] = append(out[k], r)
			continue
		}
		at[i] = len(out)
		out = append(out, []store.SkillReview{r})
	}
	return out
}

// skillAlone returns, for the reviews of the level (level, at), whether a
// skill is asked on its own: it brings scripts, or its files weren't read
// (fail closed). Without the saved references every skill is.
func (s *Server) skillAlone(ctx context.Context, level, at string) func(store.SkillReview) bool {
	rs := s.referenceStore()
	if rs == nil {
		return func(store.SkillReview) bool { return true }
	}
	saved, err := rs.References(ctx, level, at)
	if err != nil {
		s.Log.Warn("skills: couldn't read the skills' files, so each is asked on its own", "level", level, "at", at, "err", err)
		return func(store.SkillReview) bool { return true }
	}
	alone := map[string]bool{}
	for _, st := range saved {
		alone[st.Reference.Key()] = st.Pin == "" || len(skillScripts(st.PinnedText)) > 0 || (st.HeldPin != "" && len(skillScripts(st.HeldText)) > 0)
	}
	return func(r store.SkillReview) bool {
		a, ok := alone[r.RefKey]
		return a || !ok
	}
}

// skillNeedItems are the reviews as Today's items: a group is one. each
// shows every skill on its own.
func skillNeedItems(rs []store.SkillReview, alone func(store.SkillReview) bool, each bool) []skillNeed {
	var out []skillNeed
	for _, g := range groupSkillReviews(rs, alone) {
		if len(g) > 1 && !each {
			out = append(out, skillNeed{SkillReview: g[0], Together: g})
			continue
		}
		for _, r := range g {
			out = append(out, skillNeed{SkillReview: r})
		}
	}
	return out
}

// skillGroupTitle is a group's sentence: "4 skills added for builders by
// octo".
func skillGroupTitle(g []store.SkillReview) string {
	roles := skillRolesText(g[0].Roles)
	for _, r := range g[1:] {
		if skillRolesText(r.Roles) != roles {
			roles = "several roles"
		}
	}
	out := strconv.Itoa(len(g)) + " skills added for " + roles
	if by := strings.TrimSpace(g[0].By); by != "" {
		out += " by " + by
	}
	return out
}

// skillGroupRow is a group as a Needs-you row: Keep all, or open the skills
// one by one (each, a link) to keep or remove some.
func skillGroupRow(g []store.SkillReview, keepAll *uiAction, each string) uiRow {
	names := make([]string, len(g))
	for i, r := range g {
		names[i] = r.Name
	}
	return uiRow{ID: "skill-group-" + strconv.FormatInt(g[0].ID, 10), Title: "Keep or remove: " + lowerFirst(skillGroupTitle(g)),
		Line:    "Agents act on a skill's text. Keep them all, or open them to keep or remove some.",
		Pill:    &uiPill{Text: "Skills", Tone: toneWarn},
		Details: []string{strings.Join(names, ", ")},
		Also:    []*uiAction{{Label: "Keep or remove some", Href: each}},
		Action:  keepAll}
}

// skillGroupOf is the group of reviews (grouped as groupSkillReviews does,
// from fresh reads) that holds the review id, or nil when it isn't in one
// of 2 or more: a skill with scripts never is.
func skillGroupOf(rs []store.SkillReview, alone func(store.SkillReview) bool, id int64) []store.SkillReview {
	for _, g := range groupSkillReviews(rs, alone) {
		if len(g) > 1 && slices.ContainsFunc(g, func(x store.SkillReview) bool { return x.ID == id }) {
			return g
		}
	}
	return nil
}

// keepSkillGroup keeps every skill of the group of review id at the level
// (level, at), by who. It returns the skills kept, nil when the group isn't
// there (any more); a skill that brings scripts is never kept here.
func (s *Server) keepSkillGroup(ctx context.Context, level, at string, id int64, who store.Who, ref levels.Ref) ([]store.SkillReview, error) {
	db := s.skillReviewStore()
	g := skillGroupOf(s.skillReviewsOf(ctx, level, at), s.skillAlone(ctx, level, at), id)
	var kept []store.SkillReview
	for _, rv := range g {
		_, done, err := db.DecideSkillReview(ctx, level, at, rv.ID, store.SkillKept, who, ref, s.Now())
		if err != nil {
			return kept, err
		}
		if done {
			kept = append(kept, rv)
		}
	}
	return kept, nil
}

// levelSkillKeepAll is Keep all on the group of skills waiting that holds
// the posted one, at the call's level: only skills with no scripts, as
// keepSkillGroup says.
func (s *Server) levelSkillKeepAll(ctx context.Context, r *http.Request, c *levelCall, show func(int, func(*agentRulesView))) {
	level, at, ok := levelRefSpot(c)
	if s.skillReviewStore() == nil || !ok {
		show(http.StatusServiceUnavailable, func(a *agentRulesView) { a.Problem = skillReviewNoDB })
		return
	}
	id, _ := strconv.ParseInt(r.PostFormValue("skill"), 10, 64)
	kept, err := s.keepSkillGroup(ctx, level, at, id, s.heldByOf(r).who(), c.ref)
	switch {
	case err != nil:
		s.Log.Warn("skills: couldn't close the items", "owner", c.target.Owner, "err", err)
		show(http.StatusServiceUnavailable, func(a *agentRulesView) { a.Problem = skillReviewProblem })
	case len(kept) == 0:
		show(http.StatusConflict, func(a *agentRulesView) { a.Problem = skillReviewGone })
	default:
		s.Log.Info("skills kept together", "owner", c.target.Owner, "skills", len(kept), "by", s.user(r))
		show(http.StatusOK, func(a *agentRulesView) {
			a.Saved = "Kept: agents keep getting these " + strconv.Itoa(len(kept)) + " skills."
		})
	}
}
