package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// Repeated rules on an organization's and a project's Rules for agents
// (docs/design/projects, "Finding the gaps" › Repeated rules, and the
// visibility paragraph after it; #5346): a rules block or a reference set
// with the same text (spaces and letter case ignored) in levelRepeatedMin
// or more repositories of the level shows as "The same rule is set in 4
// repositories of Mobile app. Move it to the project?". Move it shows a
// preview (added here; removed from these repositories), and the move
// saves as one change (store.DB.MoveRules): the block or reference added at
// the level and removed from each repository in one transaction, refused
// when anything changed since the preview.
//
// What each repository sets comes from its saved settings in memory: the
// page reads nothing from the code host per repository, apart from the
// live write checks of a viewer who isn't the level's admin (at most
// levelRulesAsked, as the coverage lines). Principles aren't offered (their
// IDs name their level and their references are their level's), nor a
// reference a principle of that repository names.

// levelRepeatedMin is how many repositories make a rule repeated.
const levelRepeatedMin = 3

// Kinds of a repeated item, as the forms send them.
const (
	repeatedRule = "rule"
	repeatedRef  = "reference"
)

// Words of the section.
const (
	repeatedGoneText    = "Nothing was moved: this is no longer set in 3 or more repositories here. The list below is up to date."
	repeatedChangedText = "Nothing was moved: the repositories with this changed since the preview. Look at the new preview, then move it again."
	repeatedStaleText   = "Nothing was moved: the rules here changed since the preview. Look at the new preview, then move it again."
	repeatedFailedText  = "Nothing was moved: Mergepace couldn't save this just now. Try again in a minute."
	repeatedNoDBText    = "Nothing was moved: moving rules needs Mergepace's database, and this server can't reach it. Try again in a minute."
)

// levelRepeated is the section: one item per repeated rule or reference,
// and the preview or what a move did.
type levelRepeated struct {
	Items []levelRepeatedItem
	// Who says who may move, when the viewer may not.
	Who     string
	Post    string
	Preview *levelRepeatedPreview
	Problem string
	Saved   string
	// More says some repositories weren't looked at (levelCoverageMax).
	More bool
}

// levelRepeatedItem is one repeated rule or reference.
type levelRepeatedItem struct {
	ID, Kind string
	// Line is the design's sentence; Title the rule's or reference's.
	Line, Title string
	Repos       []uiRow
	// CanMove shows Move it; Blocked says why it can't move here (a lock
	// from above).
	CanMove bool
	Blocked string
}

// levelRepeatedPreview is Move it's preview, with what the confirming
// form sends back.
type levelRepeatedPreview struct {
	Title   string
	Added   string
	Removed []uiRow
	// Public says who won't see the rule on public repositories once it
	// moves; empty when every repository it leaves is known to be private.
	Public string
	Looser []string
	Fields []levelField
	Page   string
}

// repeatedFind is one repeated rule or reference found: its key (sameKey),
// its first repository's block or reference, and the repositories, by name
// in the order given.
type repeatedFind struct {
	key   string
	kind  string
	block agentrules.Block
	ref   agentrules.Reference
	repos []string
}

// id is the find's form ID: a hash of its key, so no rule text is sent.
func (f repeatedFind) id() string {
	sum := sha256.Sum256([]byte(f.key))
	return hex.EncodeToString(sum[:8])
}

func (f repeatedFind) title() string {
	if f.kind == repeatedRef {
		return f.ref.Title
	}
	return f.block.Title
}

// sameText is s with spaces and letter case ignored.
func sameText(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// ruleKey is what makes two blocks the same rule: title, text and the
// roles it is for.
func ruleKey(b agentrules.Block) string {
	roles := make([]string, 0, len(b.Roles))
	for _, r := range b.Roles {
		roles = append(roles, sameText(r))
	}
	slices.Sort(roles)
	return repeatedRule + "\x00" + sameText(b.Title) + "\x00" + sameText(b.Text) + "\x00" + strings.Join(roles, ",")
}

// refKey is what makes two references the same document.
func refKey(r agentrules.Reference) string {
	return repeatedRef + "\x00" + sameText(r.Source) + "\x00" + sameText(r.Address)
}

// repoOwn is one repository's own rules and references.
type repoOwn struct {
	rules []agentrules.Block
	refs  []agentrules.Reference
}

// findRepeated lists the rules and references set in levelRepeatedMin or
// more of repos (each counted once per repository), rules first, each in
// the order its first repository lists it. A principle isn't counted, nor
// a reference a principle of that repository names.
func findRepeated(repos []string, own map[string]repoOwn) []repeatedFind {
	var order []string
	found := map[string]*repeatedFind{}
	add := func(repo, key string, f repeatedFind) {
		got := found[key]
		if got == nil {
			f.key = key
			got = &f
			found[key] = got
			order = append(order, key)
		}
		if !slices.Contains(got.repos, repo) {
			got.repos = append(got.repos, repo)
		}
	}
	for _, repo := range repos {
		o := own[repo]
		named := map[string]bool{}
		for _, b := range o.rules {
			for _, ref := range b.References {
				named[strings.ToLower(ref)] = true
			}
		}
		for _, b := range o.rules {
			if !b.IsPrinciple() {
				add(repo, ruleKey(b), repeatedFind{kind: repeatedRule, block: b})
			}
		}
		for _, ref := range o.refs {
			if !named[strings.ToLower(ref.Ref())] {
				add(repo, refKey(ref), repeatedFind{kind: repeatedRef, ref: ref})
			}
		}
	}
	var out []repeatedFind
	for _, kind := range []string{repeatedRule, repeatedRef} {
		for _, key := range order {
			if f := found[key]; f.kind == kind && len(f.repos) >= levelRepeatedMin {
				out = append(out, *f)
			}
		}
	}
	return out
}

// repeatedOwn is the saved own rules and references of each of repos
// (none for a repository with no saved settings).
func (s *Server) repeatedOwn(repos []string) map[string]repoOwn {
	out := make(map[string]repoOwn, len(repos))
	if s.Settings == nil {
		return out
	}
	for _, repo := range repos {
		if st, ok := s.Settings.Get(repo); ok {
			out[repo] = repoOwn{rules: agentrules.Clean(st.AgentRules), refs: agentrules.CleanReferences(st.AgentReferences)}
		}
	}
	return out
}

// levelAdmin says the viewer has the code host role for the call's level
// (not a role given in Mergepace), or sign-in is off.
func (s *Server) levelAdmin(v *levelPage, c *levelCall) bool {
	return s.Auth == nil || v.CanEdit && !c.grant
}

// repeatedRepos is the repositories of repos (those the viewer can see at
// the level) repeated rules are found among: all of them for the level's
// admins, else those where the viewer has live code host write (at most
// levelRulesAsked asked; an answer that can't be read counts as no).
func (s *Server) repeatedRepos(ctx context.Context, r *http.Request, admin bool, repos []string) []string {
	if admin {
		return repos
	}
	u := s.Auth.Current(r)
	if u == nil {
		return nil
	}
	var out []string
	for _, repo := range repos[:min(len(repos), levelRulesAsked)] {
		if s.liveWrite(ctx, repo, u.Login, u.ID, false) == nil {
			out = append(out, repo)
		}
	}
	return out
}

// levelRepeatedOf builds the section for the call's level over repos (the
// repositories the viewer can see there). Nil when it shows nothing.
func (s *Server) levelRepeatedOf(ctx context.Context, r *http.Request, v *levelPage, c *levelCall, repos []string) *levelRepeated {
	if s.Settings == nil || len(repos) == 0 {
		return nil
	}
	admin := s.levelAdmin(v, c)
	out := &levelRepeated{Post: v.Post, More: len(repos) > levelCoverageMax}
	repos = s.repeatedRepos(ctx, r, admin, repos[:min(len(repos), levelCoverageMax)])
	finds := findRepeated(repos, s.repeatedOwn(repos))
	if len(finds) > 0 && !admin {
		seen := s.levelRefsSeen(ctx, r, repos)
		finds = slices.DeleteFunc(finds, func(f repeatedFind) bool { return f.kind == repeatedRef && !seen.shows(f.ref) })
	}
	canMove := admin && v.CanEdit
	if !canMove {
		out.Who = "Only " + codeHostRoleWho(c) + " can move rules here."
	}
	name, where := repeatedPlace(c)
	server, _ := s.serverLevel()
	eff, err := levels.Resolve(chainTo(c), server)
	for _, f := range finds {
		what := "rule"
		setting := levels.AgentRules
		if f.kind == repeatedRef {
			what, setting = "reference", levels.References
		}
		it := levelRepeatedItem{ID: f.id(), Kind: f.kind, Title: f.title(), CanMove: canMove,
			Line: "The same " + what + " is set in " + plural(len(f.repos), "repository", "repositories") + " of " + name + ". Move it to the " + where + "?"}
		for _, repo := range f.repos {
			it.Repos = append(it.Repos, uiRow{Title: repo, Href: rulesPageHere(repo)})
		}
		if err != nil {
			it.CanMove, it.Blocked = false, "Mergepace can't read the rules above "+name+" just now, so this can't be moved yet."
		} else if by := levelRulesLockName(c, eff, setting); by != "" {
			it.CanMove, it.Blocked = false, "🔒 "+by+" locked "+what+"s for agents, so this can't be moved to the "+where+"."
		}
		out.Items = append(out.Items, it)
	}
	if len(out.Items) == 0 && (v.Res == nil || v.Res.repeated == nil) {
		return nil
	}
	if v.Res != nil && v.Res.repeated != nil {
		v.Res.repeated(out)
	}
	return out
}

// repeatedPlace is the level's name and what the sentence calls it
// ("project", "organization").
func repeatedPlace(c *levelCall) (name, where string) {
	if c.ref.Kind == levels.Group {
		return c.project.Name, "project"
	}
	return c.target.Owner, "organization"
}

// repeatedMove is one move worked out from what is saved now: the find,
// the checked change at the level (nil when the level has it already) and
// each repository's lists after it.
type repeatedMove struct {
	find  repeatedFind
	ck    *checkedChange
	repos []store.RulesMoveRepo
}

// levelRepeatedPost answers Move it (act preview) and its confirmation
// (act move) on the call's level: only someone with the code host role
// for the level, from a web sign-in (settingsAccess, asked fresh); a role
// given in Mergepace never moves rules. Every answer is the page, the
// section showing what happened; an htmx post gets 200 whatever happened.
func (s *Server) levelRepeatedPost(ctx context.Context, w http.ResponseWriter, r *http.Request, sp levelSpot, c *levelCall, repos []string) {
	show := func(code int, edit func(*levelRepeated)) {
		if code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		if isHX(r) {
			code = http.StatusOK
		}
		s.renderLevel(w, r, sp, orgTabDefaults, code, &levelResult{repeated: edit}, "d5")
	}
	problem := func(code int, msg string) { show(code, func(v *levelRepeated) { v.Problem = msg }) }
	grant, ed := s.settingsAccess(ctx, r, c)
	switch {
	case !ed.OK && ed.Failed:
		problem(http.StatusServiceUnavailable, "Nothing was moved. "+ed.Why)
		return
	case !ed.OK:
		problem(http.StatusForbidden, "Nothing was moved. "+ed.Why)
		return
	case grant:
		problem(http.StatusForbidden, "Nothing was moved: moving rules for agents needs "+codeHostRoleWho(c)+".")
		return
	}
	act := r.PostFormValue("act")
	if act != "preview" && act != "move" {
		problem(http.StatusUnprocessableEntity, "Nothing was moved. Reload the page and try again.")
		return
	}
	mv, p := s.repeatedPlan(ctx, r, c, repos, r.PostFormValue("item"))
	if p != nil {
		problem(p.code, p.detail)
		return
	}
	preview := s.repeatedPreview(c, mv)
	again := func(code int, msg string) {
		show(code, func(v *levelRepeated) { v.Problem, v.Preview = msg, preview })
	}
	if act == "preview" {
		show(http.StatusOK, func(v *levelRepeated) { v.Preview = preview })
		return
	}
	// The confirmation: the same level version and the same repositories,
	// each with the rules the preview read.
	setting := repeatedSetting(mv.find.kind)
	if r.PostFormValue("v") != strconv.FormatInt(c.own.Version(setting), 10) {
		again(http.StatusConflict, repeatedStaleText)
		return
	}
	sent := r.PostForm["repo"]
	fps := r.PostForm["fp"]
	if len(sent) != len(mv.repos) || len(fps) != len(sent) {
		again(http.StatusConflict, repeatedChangedText)
		return
	}
	for i, mr := range mv.repos {
		if !strings.EqualFold(sent[i], mr.Name) {
			again(http.StatusConflict, repeatedChangedText)
			return
		}
		if fps[i] != mr.Fingerprint {
			again(http.StatusConflict, (&store.RepoRulesChangedError{Repo: mr.Name}).Error())
			return
		}
	}
	mover := s.rulesMover(c)
	if mover == nil {
		problem(http.StatusServiceUnavailable, repeatedNoDBText)
		return
	}
	m := store.RulesMove{Level: c.ref, Who: s.heldByOf(r).who(), Repos: mv.repos, At: s.Now(),
		Summary: "Moved " + repeatedNoun(mv.find) + " to " + repeatedPlaceText(c) + "."}
	if mv.ck != nil {
		m.Change = mv.ck.change
	}
	if err := mover.MoveRules(ctx, m); err != nil {
		var changed *store.RepoRulesChangedError
		var conflict *store.ConflictError
		var refused *store.RefusedError
		switch {
		case errors.As(err, &changed):
			again(http.StatusConflict, changed.Error())
		case errors.As(err, &conflict):
			again(http.StatusConflict, repeatedStaleText)
		case errors.As(err, &refused):
			problem(http.StatusConflict, "Nothing was moved. "+refused.Error())
		case errors.Is(err, store.ErrProjectNotFound):
			problem(http.StatusNotFound, "Nothing was moved. "+err.Error())
		default:
			s.Log.Warn("repeated rules: couldn't move", "owner", c.target.Owner, "err", err)
			problem(http.StatusServiceUnavailable, repeatedFailedText)
		}
		return
	}
	s.repeatedMoved(ctx, r, c, mv)
	show(http.StatusOK, func(v *levelRepeated) {
		v.Saved = "Moved: " + repeatedNoun(mv.find) + " is now set for " + repeatedPlaceText(c) + " and was removed from " +
			plural(len(mv.repos), "repository", "repositories") + ". Agents get it from their next request."
	})
}

// repeatedMoved is what follows a move: every copy reads the levels and the
// repositories' saved settings again, and the saved references follow the
// lists (a removed one goes with its text, a new one is read soon).
func (s *Server) repeatedMoved(ctx context.Context, r *http.Request, c *levelCall, mv repeatedMove) {
	s.LevelsChanged()
	for _, mr := range mv.repos {
		s.Settings.ReadFresh(mr.Name)
	}
	if mv.find.kind == repeatedRef {
		if mv.ck != nil {
			s.saveLevelReferences(ctx, c, []store.Change{mv.ck.change})
		}
		if db := s.referenceSaver(); db != nil {
			for _, mr := range mv.repos {
				if _, err := db.SaveReferences(ctx, store.RefLevelRepository, strings.ToLower(mr.Name), mr.References, s.Now()); err != nil {
					s.Log.Warn("repeated rules: couldn't save the repository's references; they are saved with its next settings change", "repo", mr.Name, "err", err)
				}
			}
		}
	}
	s.Log.Info("rules moved", "owner", c.target.Owner, "level", c.ref.Kind, "by", s.user(r), "kind", mv.find.kind, "repos", len(mv.repos))
}

// repeatedPlan works the move of item out from what is saved now: the
// level's admin sees every repository of the level (repos), each read
// fresh from the database first, so another server copy's change is seen.
func (s *Server) repeatedPlan(ctx context.Context, r *http.Request, c *levelCall, repos []string, item string) (repeatedMove, *levelProblem) {
	if s.Settings == nil {
		return repeatedMove{}, &levelProblem{code: http.StatusServiceUnavailable, detail: repeatedNoDBText}
	}
	repos = repos[:min(len(repos), levelCoverageMax)]
	find := func() (repeatedFind, bool) {
		for _, f := range findRepeated(repos, s.repeatedOwn(repos)) {
			if f.id() == item {
				return f, true
			}
		}
		return repeatedFind{}, false
	}
	f, ok := find()
	if ok {
		for _, repo := range f.repos {
			s.Settings.ReadFresh(repo)
		}
		f, ok = find()
	}
	if !ok {
		return repeatedMove{}, &levelProblem{code: http.StatusConflict, detail: repeatedGoneText}
	}
	mv := repeatedMove{find: f}
	for _, repo := range f.repos {
		st, _ := s.Settings.Get(repo)
		mr := store.RulesMoveRepo{Name: repo, Fingerprint: store.RulesFingerprint(st.AgentRules, st.AgentReferences),
			Rules: agentrules.Clean(st.AgentRules), References: agentrules.CleanReferences(st.AgentReferences)}
		if f.kind == repeatedRule {
			mr.Rules = slices.DeleteFunc(mr.Rules, func(b agentrules.Block) bool { return !b.IsPrinciple() && ruleKey(b) == f.key })
		} else {
			mr.References = slices.DeleteFunc(mr.References, func(x agentrules.Reference) bool { return refKey(x) == f.key })
		}
		mv.repos = append(mv.repos, mr)
	}
	// The level's own list with it added, unless the level has it already.
	setting := repeatedSetting(f.kind)
	d, _ := levels.Lookup(setting)
	var next any
	has := false
	switch f.kind {
	case repeatedRule:
		own, _ := c.own.Level.Settings[setting].Value.([]agentrules.Block)
		own = agentrules.Clean(own)
		has = slices.ContainsFunc(own, func(b agentrules.Block) bool { return ruleKey(b) == f.key })
		b := f.block
		b.Principle = agentrules.Principle{} // a plain block: its number is the level's
		next = append(slices.Clone(own), b)
	default:
		own, _ := c.own.Level.Settings[setting].Value.([]agentrules.Reference)
		own = agentrules.CleanReferences(own)
		has = slices.ContainsFunc(own, func(x agentrules.Reference) bool { return refKey(x) == f.key })
		ref := f.ref
		ref.AddedBy = ""
		next = append(slices.Clone(own), ref)
	}
	if has {
		return mv, nil
	}
	change := store.Change{Setting: setting, Op: store.SetValue, Value: next, Version: c.own.Version(setting),
		Summary: "Moved " + repeatedNoun(f) + " here from " + strings.Join(f.repos, ", ") + "."}
	ck, p := s.checkLevelChange(ctx, c, d, change)
	if p == nil {
		p = s.checkLevelReferences(r, c, ck)
	}
	if p != nil {
		return repeatedMove{}, &levelProblem{code: p.code, detail: "Nothing was moved. " + p.detail}
	}
	mv.ck = ck
	return mv, nil
}

// repeatedPreview is the move's preview, with the fields its confirmation
// sends back: the level's version and each repository with the
// fingerprint of the rules read.
func (s *Server) repeatedPreview(c *levelCall, mv repeatedMove) *levelRepeatedPreview {
	setting := repeatedSetting(mv.find.kind)
	p := &levelRepeatedPreview{Title: "Move " + repeatedNoun(mv.find) + " to " + repeatedPlaceText(c) + "?",
		Added: "Added here: " + repeatedNoun(mv.find) + "."}
	if mv.ck == nil {
		p.Added = "Already set here: " + repeatedNoun(mv.find) + "."
	} else {
		p.Looser = mv.ck.allLooser()
	}
	p.Fields = []levelField{{Name: "setting", Value: string(levels.AgentRules)}, {Name: "repeated", Value: "1"},
		{Name: "act", Value: "move"}, {Name: "item", Value: mv.find.id()}, {Name: "v", Value: strconv.FormatInt(c.own.Version(setting), 10)}}
	var public []string
	for _, mr := range mv.repos {
		// The visibility already kept (no read of the code host); one not
		// known counts as public (fail closed).
		if private, ok := s.knownPrivate(mr.Name); !ok || !private {
			public = append(public, mr.Name)
		}
		p.Removed = append(p.Removed, uiRow{Title: mr.Name, Href: rulesPageHere(mr.Name)})
		p.Fields = append(p.Fields, levelField{Name: "repo", Value: mr.Name}, levelField{Name: "fp", Value: mr.Fingerprint})
	}
	if len(public) > 0 {
		// Organization and project rules reach only callers with write on a
		// public repository (docs/design/projects, "Rules text on public
		// repositories"): say so before the rule moves up.
		p.Public = "On public repositories (" + strings.Join(public, ", ") + "), people and agents with read access only won't see this " +
			repeatedKind(mv.find) + " once it moves; those with write still get it."
	}
	return p
}

// repeatedKind is "rule" or "reference".
func repeatedKind(f repeatedFind) string {
	if f.kind == repeatedRef {
		return "reference"
	}
	return "rule"
}

// repeatedSetting is the level setting a kind of item moves into.
func repeatedSetting(kind string) levels.Setting {
	if kind == repeatedRef {
		return levels.References
	}
	return levels.AgentRules
}

// repeatedNoun names a find in sentences: the rule “Small PRs”.
func repeatedNoun(f repeatedFind) string {
	if f.kind == repeatedRef {
		return "the reference “" + f.title() + "”"
	}
	return "the rule “" + f.title() + "”"
}

// repeatedPlaceText is "organization acme" or "project Mobile app".
func repeatedPlaceText(c *levelCall) string {
	name, where := repeatedPlace(c)
	return where + " " + name
}

// rulesMover saves a move (store.DB.MoveRules).
type rulesMover interface {
	MoveRules(ctx context.Context, m store.RulesMove) error
}

// rulesMover is the call's store as a rulesMover, or nil.
func (s *Server) rulesMover(c *levelCall) rulesMover {
	db := c.db
	if k, ok := db.(keptChains); ok {
		db = k.LevelsStore
	}
	m, _ := db.(rulesMover)
	return m
}
