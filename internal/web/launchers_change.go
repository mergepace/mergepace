package web

import (
	"cmp"
	"context"
	"errors"
	"hash/fnv"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
)

// Change a connection (#3310; ui design, "Layout (amendment, 2026-11-20)"
// › "After launch" › Team › How agents start, and "Saving (one model)";
// mockup after-launch/ChangeStarter.dc.html): one small form per
// connection, opened from its row, with what it starts, its tier, the
// account it runs as and a new token, and one Save. A change that lets
// more through asks "Looser:" first, listing every line, and saves only
// on "Use it". The form also holds Remove, which asks first and lists
// what stops.

// LauncherChanger is a LauncherStore that saves a launcher's roles, tier,
// runs_as and secret in one go, only while it is still as it was read
// (store.DB.ChangeLauncher). *store.DB is one.
type LauncherChanger interface {
	ChangeLauncher(ctx context.Context, repo, id string, from launcher.Launcher, to store.LauncherChange) (bool, error)
}

// connChoice is one choice of the Change form: a role, a tier or an
// account.
type connChoice struct {
	Value, Word, Hint string
	Checked           bool
}

// connChange is the Change form of one connection ("connchange" in
// agents.html).
type connChange struct {
	Repo, ID string
	// Name is the connection's name on the page ("Reviewer · standard").
	Name string
	// Version is the connection as the form shows it (connVersion): a
	// Save from a form made before someone else changed it is refused.
	Version string
	// OneRole: its kind starts one role, so the roles are a radio group.
	OneRole bool
	Roles   []connChoice
	Tiers   []connChoice
	// Accounts are the accounts it may run as; empty when the account
	// can't be changed here (no sign-in), and AccountNote says why.
	Accounts    []connChoice
	AccountHint string
	AccountNote string
	// Token: its kind takes a pasted token, which may be replaced here;
	// TokenLabel is its name.
	Token      bool
	TokenLabel string
	// Stops is what Remove stops, each its own line. RemoveLooser, when
	// not nil, is what removing it lets through ("Looser:",
	// connRemoveLooser), and RemoveConfirm the value Remove sends for
	// exactly those lines (connConfirm).
	Stops         []string
	RemoveLooser  *uiLooser
	RemoveConfirm string
	// Ask is what the last Save answered in the form ("connask"); nil
	// before one.
	Ask *connAsk
}

// connAsk is the Change form's answer to a Save that saved nothing: what
// to fix, or the "Looser:" lines to confirm.
type connAsk struct {
	Repo, ID string
	Problem  string
	// Looser are the lines that get looser, and Confirm the value "Use
	// it" sends for exactly these lines (connConfirm).
	Looser  []string
	Confirm string
	// Again says to paste the token again (a page without htmx can't keep
	// it).
	Again string
}

// Words of the Change form.
const (
	connNoAccountNote    = "Sign in with GitHub to change the account it runs as."
	connChangedMeanwhile = "This connection changed since you opened the form. Here it is as it is now: make your change again."
	connGone             = "This connection isn't here any more. Reload the Team page."
	connNothing          = "Nothing changed: it was already set like this."
)

// connRoleWords are the roles the form offers, in order, with their words.
var connRoleWords = []struct {
	Role        launcher.Role
	Word, Group string
}{
	{launcher.RoleBuilder, "Builders", "builders"},
	{launcher.RoleReviewer, "Reviewers", "reviewers"},
	{launcher.RolePlanner, "Planner", "the planner"},
	{launcher.RoleImprover, "Improver", "the improver"},
}

// connRoleIndex is r's place in connRoleWords.
func connRoleIndex(r launcher.Role) int {
	for i, w := range connRoleWords {
		if w.Role == r {
			return i
		}
	}
	return len(connRoleWords)
}

// connTierWords are the tiers, lowest first, with what each means
// (mockup: Light, Standard, Strong).
var connTierWords = []struct{ Tier, Word, Hint string }{
	{"light", "Light", "Small tasks, cheapest model"},
	{"standard", "Standard", "Most tasks"},
	{"strong", "Strong", "Security and sensitive code"},
}

// connRoleGroup is role in a sentence ("reviewers", "the planner").
func connRoleGroup(r launcher.Role) string {
	for _, w := range connRoleWords {
		if w.Role == r {
			return w.Group
		}
	}
	return string(r) + "s"
}

// connTierRank is tier's place, lowest first; a tier not known ranks
// highest (fail closed: moving to it reads as looser).
func connTierRank(tier string) int {
	for i, w := range connTierWords {
		if w.Tier == tier {
			return i
		}
	}
	return len(connTierWords)
}

// connTierWord is tier's word ("Strong").
func connTierWord(tier string) string {
	for _, w := range connTierWords {
		if w.Tier == tier {
			return w.Word
		}
	}
	return tier
}

// connTierHint is what tier is for ("Security and sensitive code"), ""
// for a tier not known.
func connTierHint(tier string) string {
	for _, w := range connTierWords {
		if w.Tier == tier {
			return w.Hint
		}
	}
	return ""
}

// connName is a connection's name on the page: its roles and tier
// ("Reviewer · standard", "Builder, reviewer · strong"), never its ID.
func connName(l launcher.Launcher) string {
	var roles []string
	for _, r := range l.Serves() {
		roles = append(roles, string(r))
	}
	n := strings.Join(roles, ", ")
	if n != "" {
		n = strings.ToUpper(n[:1]) + n[1:]
	}
	return n + " · " + launcher.TierOf(l)
}

// connVersion is l as the Change form shows it: what it starts, its tier,
// its account and its secret (hashed). A Save whose version isn't the
// launcher's now is refused (connChangedMeanwhile).
func connVersion(l launcher.Launcher) string {
	h := fnv.New64a()
	for _, r := range l.Serves() {
		_, _ = io.WriteString(h, string(r)+",")
	}
	_, _ = io.WriteString(h, "\x00"+launcher.TierOf(l)+"\x00"+strings.ToLower(strings.TrimSpace(l.RunsAs))+"\x00")
	_, _ = h.Write(l.Sealed)
	return strconv.FormatUint(h.Sum64(), 16)
}

// connConfirm is the value "Use it" sends for exactly the looser lines
// lines: a Save whose lines differ asks again.
func connConfirm(lines []string) string {
	h := fnv.New64a()
	for _, l := range lines {
		_, _ = io.WriteString(h, l+"\x00")
	}
	return strconv.FormatUint(h.Sum64(), 16)
}

// connTakesToken reports whether a launcher of kind takes a pasted token
// that the Change form may replace: not a kind whose secret Mergepace
// makes, nor one that keeps none (the code host's start event, a label).
func (s *Server) connTakesToken(kind string) (label string, ok bool) {
	k, found := s.Launch.kindFor(kind)
	if !found || kind == launcher.KindWorker || !k.PastedSecret() {
		return "", false
	}
	if _, onHost := k.(launcher.CodeHostKind); onHost {
		return "", false
	}
	if _, label := k.(launcher.LabelKind); label {
		return "", false
	}
	label = "Token"
	if sp, ok := k.(interface{ Spec() integration.Spec }); ok {
		for _, sec := range sp.Spec().Secrets {
			if !sec.Made && sec.Label != "" {
				label = sec.Label
				break
			}
		}
	}
	return label, true
}

// connPerson is who l's runs approve as (teamPerson), "" when unknown.
func connPerson(l launcher.Launcher) string { return teamPerson(l) }

// connBuilders are the accounts the builders of all but skip run as,
// lower case, sorted, without repeats.
func connBuilders(all []launcher.Launcher, skip string) []string {
	var out []string
	for _, o := range all {
		if o.ID == skip || !o.ServesRole(launcher.RoleBuilder) {
			continue
		}
		if p := connPerson(o); p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// connOtherReviewer reports whether l's reviewer approvals count as
// another reviewer's: it starts reviewers, runs as a known account, and
// no builder (others, or l itself) runs as that account.
func connOtherReviewer(l launcher.Launcher, builders []string) bool {
	p := connPerson(l)
	if !l.ServesRole(launcher.RoleReviewer) || p == "" || slices.Contains(builders, p) {
		return false
	}
	return !l.ServesRole(launcher.RoleBuilder)
}

// connLooser is every line that gets looser when launcher was becomes
// now, among all (the repository's launchers): each role it starts that
// it didn't (more work), a higher tier (bigger tasks), and each connection,
// this one or another, whose reviewer approvals now count as another
// reviewer's (ui design, "Saving (one model)": "a connection whose
// approvals now count as another reviewer"; #3931). Empty when nothing
// gets looser.
func connLooser(was, now launcher.Launcher, all []launcher.Launcher) []string {
	var out []string
	for _, w := range connRoleWords {
		if now.ServesRole(w.Role) && !was.ServesRole(w.Role) {
			out = append(out, "It starts "+w.Group+" too.")
		}
	}
	if b, a := launcher.TierOf(was), launcher.TierOf(now); connTierRank(a) > connTierRank(b) {
		out = append(out, "Tier "+connTierWord(b)+" → "+connTierWord(a)+": it gets bigger tasks ("+connTierHint(a)+").")
	}
	// Whose approvals count as another reviewer's is read from the whole
	// list before and after: a builder that moves to another account, or
	// stops building, can make a different reviewer connection count.
	before, after := connBeforeAfter(was, now, all)
	return append(out, connCountingLines(before, after, now)...)
}

// connCountingLines are the "Looser:" lines for the connections whose
// reviewer approvals count as another reviewer's in after and didn't in
// before (connNowCounting), one each; self is the connection being
// changed, named "this connection" (none for a removal).
func connCountingLines(before, after []launcher.Launcher, self launcher.Launcher) []string {
	var out []string
	builders := connBuilders(after, "")
	for _, f := range connNowCounting(before, after) {
		line := "Reviewer approvals from \"" + connName(f) + "\" now count as another reviewer: it runs as " + connPerson(f)
		if self.ID != "" && f.ID == self.ID {
			line = "Reviewer approvals from this connection now count as another reviewer: it runs as " + cmp.Or(strings.TrimSpace(self.RunsAs), connPerson(self))
		}
		if len(builders) > 0 {
			line += ", builders run as " + andList(builders)
		}
		out = append(out, line+".")
	}
	return out
}

// connRemoveLooser are the "Looser:" lines for removing l from all (the
// repository's launchers): each connection whose reviewer approvals then
// count as another reviewer's and didn't (a builder on its account goes,
// #4924), judged as a roles change is (connNowCounting). Empty when
// removing it makes no approvals count.
func connRemoveLooser(l launcher.Launcher, all []launcher.Launcher) []string {
	after := slices.DeleteFunc(slices.Clone(all), func(o launcher.Launcher) bool { return o.ID == l.ID })
	return connCountingLines(all, after, launcher.Launcher{})
}

// connBeforeAfter are all (the repository's launchers) with launcher was
// in it, then with now in its place: added at the end when all doesn't
// have it.
func connBeforeAfter(was, now launcher.Launcher, all []launcher.Launcher) (before, after []launcher.Launcher) {
	before, after = slices.Clone(all), slices.Clone(all)
	if i := slices.IndexFunc(all, func(l launcher.Launcher) bool { return l.ID == was.ID }); i >= 0 {
		before[i], after[i] = was, now
	} else {
		before, after = append(before, was), append(after, now)
	}
	return before, after
}

// connNowCounting are the connections of after whose reviewer approvals
// count as another reviewer's (connOtherReviewer, against after's
// builders) and didn't in before (against before's builders), in after's
// order. One missing from before didn't count.
func connNowCounting(before, after []launcher.Launcher) []launcher.Launcher {
	bb, ab := connBuilders(before, ""), connBuilders(after, "")
	var out []launcher.Launcher
	for _, a := range after {
		if !connOtherReviewer(a, ab) {
			continue
		}
		i := slices.IndexFunc(before, func(b launcher.Launcher) bool { return b.ID == a.ID })
		if i < 0 || !connOtherReviewer(before[i], bb) {
			out = append(out, a)
		}
	}
	return out
}

// connChanges are what changed from was to now, in words, for "Saved:".
func connChanges(was, now launcher.Launcher, token bool) []string {
	var out []string
	if !slices.Equal(was.Serves(), now.Serves()) {
		out = append(out, "it starts "+connStartsWords(was)+" → "+connStartsWords(now))
	}
	if b, a := launcher.TierOf(was), launcher.TierOf(now); a != b {
		out = append(out, "tier "+connTierWord(b)+" → "+connTierWord(a))
	}
	if b, a := strings.TrimSpace(was.RunsAs), strings.TrimSpace(now.RunsAs); !strings.EqualFold(a, b) {
		out = append(out, "runs as "+cmp.Or(b, runsAsNobody)+" → "+cmp.Or(a, runsAsNobody))
	}
	if token {
		out = append(out, "new token")
	}
	return out
}

// connStartsWords is the roles l starts, in words ("builders and
// reviewers").
func connStartsWords(l launcher.Launcher) string {
	var g []string
	for _, r := range l.Serves() {
		g = append(g, connRoleGroup(r))
	}
	return andList(g)
}

// connStops is what removing l stops, each its own line (ui design: Remove
// "asks first and lists what stops"): for each role it starts, whether
// another connection that isn't paused or stopped still starts it.
func connStops(l launcher.Launcher, all []launcher.Launcher) []string {
	var out []string
	for _, r := range l.Serves() {
		n := 0
		for _, o := range all {
			if o.ID != l.ID && !o.Paused && o.Broken == "" && o.ServesRole(r) {
				n++
			}
		}
		g := connRoleGroup(r)
		switch n {
		case 0:
			out = append(out, upperFirst(g)+" stop starting: no other connection starts them.")
		case 1:
			out = append(out, upperFirst(g)+" stop starting through it; 1 other connection still starts them.")
		default:
			out = append(out, upperFirst(g)+" stop starting through it; "+strconv.Itoa(n)+" other connections still start them.")
		}
	}
	return append(out, "Runs already going finish.")
}

// connChangeOf is the Change form of l, one of all, for whoever is signed
// in as login ("" when no one is). picked, when not nil, is what the last
// Save asked for, shown again instead of l's values.
func (s *Server) connChangeOf(repo string, l launcher.Launcher, all []launcher.Launcher, login string, picked *launcher.Launcher) connChange {
	show := l
	if picked != nil {
		show = *picked
	}
	c := connChange{Repo: repo, ID: l.ID, Name: connName(l), Version: connVersion(l), OneRole: launcher.SingleRoleKind(l.Kind)}
	for _, w := range connRoleWords {
		c.Roles = append(c.Roles, connChoice{Value: string(w.Role), Word: w.Word, Checked: show.ServesRole(w.Role)})
	}
	for _, w := range connTierWords {
		c.Tiers = append(c.Tiers, connChoice{Value: w.Tier, Word: w.Word, Hint: w.Hint, Checked: launcher.TierOf(show) == w.Tier})
	}
	if accounts := connAccounts(l, all, login); accounts != nil {
		cur := strings.TrimSpace(show.RunsAs)
		for _, a := range accounts {
			a.Checked = strings.EqualFold(a.Value, cur)
			c.Accounts = append(c.Accounts, a)
		}
		c.AccountHint = "Approvals count once per account."
		if b := connBuilders(all, l.ID); len(b) > 0 {
			c.AccountHint += " Builders run as " + andList(b) + ", so a reviewer on another account makes 2-reviewer rules possible."
		}
	} else {
		c.AccountNote = connNoAccountNote
	}
	c.TokenLabel, c.Token = s.connTakesToken(l.Kind)
	c.Stops = connStops(l, all)
	if lines := connRemoveLooser(l, all); len(lines) > 0 {
		c.RemoveLooser, c.RemoveConfirm = uiLooserAsk("remove-looser-"+l.ID, nil, nil, lines...), connConfirm(lines)
	}
	return c
}

// connAccounts are the accounts l may run as, picked rather than typed
// (ui design: "runs as picked from the accounts Mergepace knows"): the
// signed-in person's, every account the repository's connections run as,
// and l's own ("Not set" when it runs as no one). nil without a signed-in
// person: the account a change runs as is made in their name.
func connAccounts(l launcher.Launcher, all []launcher.Launcher, login string) []connChoice {
	if login == "" {
		return nil
	}
	var out []connChoice
	seen := map[string]bool{}
	add := func(v, word string) {
		if k := strings.ToLower(v); !seen[k] {
			seen[k] = true
			out = append(out, connChoice{Value: v, Word: word})
		}
	}
	if cur := strings.TrimSpace(l.RunsAs); cur == "" {
		add("", "Not set")
	}
	add(login, login+" (you)")
	var others []string
	for _, o := range append([]launcher.Launcher{l}, all...) {
		if v := strings.TrimSpace(o.RunsAs); v != "" && !seen[strings.ToLower(v)] && !slices.Contains(others, v) {
			others = append(others, v)
		}
	}
	slices.SortFunc(others, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	for _, v := range others {
		add(v, v)
	}
	return out
}

// launcherChangeForm is GET /r/{owner}/{name}/agents/launcher-change with
// ?launcher=<id>: the Change form of one connection, which its row's
// Change fold asks for over htmx. Only a repository admin (asked fresh)
// gets it; a page load (no htmx) goes to the Team page.
func (s *Server) launcherChangeForm(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	if !isHX(r) {
		http.Redirect(w, r, teamPath(repo)+"#how-agents-start", http.StatusSeeOther)
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("launcher"))
	ask := func(problem string) {
		s.renderHX(w, r, "agents", "connask", connAsk{Repo: repo, ID: id, Problem: problem})
	}
	if id == "" || len(id) > launcher.MaxID || notPlain(id) {
		ask("Pick the connection to change from the list on the Team page.")
		return
	}
	ctx := r.Context()
	switch may, problem := s.mayEdit(ctx, r, repo); {
	case problem != "":
		ask(problem)
		return
	case !may:
		ask("Only the admins of " + repo + " can change its connections. Ask one of them.")
		return
	}
	if s.Launch.Store == nil {
		ask(launchersNoDBNow)
		return
	}
	all, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		ask(s.storeFail(err, "change form", launchersCantRead).msg)
		return
	}
	i := slices.IndexFunc(all, func(l launcher.Launcher) bool { return l.ID == id && strings.EqualFold(l.Repo, repo) })
	if i < 0 || all[i].Kind == launcher.KindWorker {
		ask(connGone)
		return
	}
	login, _ := s.userID(r)
	s.renderHX(w, r, "agents", "connchange", s.connChangeOf(repo, all[i], all, login, nil))
}

// launcherChangePage is POST /r/{owner}/{name}/agents/launcher-change, the
// Change form's Save: a repository admin (asked fresh) changes what one
// connection starts ("role", one or more), its tier ("tier"), the account
// it runs as ("runs_as", one of connAccounts) and, for a kind that takes
// one, its token ("token"; empty keeps it). "v" is the connection as the
// form showed it: a Save from before someone else's change is refused. A
// change that lets more through (connLooser) saves only with "confirm"
// matching its lines ("Use it"); otherwise the form shows them. Nothing is
// saved half: the store saves it all, only while the connection is as it
// was read (LauncherChanger). Each change goes in What happened (roles,
// tier, runs as); a new token is sealed (store.SealLauncherSecret), never
// shown, logged or put in a message. Over htmx, a Save that worked
// answers the row with "Saved: …"; one that didn't answers in the form
// (HX-Retarget), so a token typed there is kept. Keys can't: this is a
// page form.
func (s *Server) launcherChangePage(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Change a connection on Team.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	id := strings.TrimSpace(r.PostFormValue("launcher"))
	if id == "" || len(id) > launcher.MaxID || notPlain(id) {
		http.Error(w, "Pick the connection to change from the list on the Team page, then try again.", http.StatusUnprocessableEntity)
		return
	}
	token := strings.TrimSpace(r.PostFormValue("token"))
	// The token never goes back to the page, in a log or in a message.
	r.PostForm.Del("token")
	r.Form.Del("token")
	ask := func(status int, a connAsk) {
		a.Repo, a.ID = repo, id
		if token != "" && !isHX(r) {
			a.Again = "Paste the new token again: it isn't kept on the page."
		}
		if isHX(r) {
			w.Header().Set("HX-Retarget", "#change-ask-"+id)
			w.Header().Set("HX-Reswap", "innerHTML")
			s.renderHX(w, r, "agents", "connask", a)
			return
		}
		msg := a.Problem
		if len(a.Looser) > 0 {
			msg = "Looser: " + strings.Join(a.Looser, " ")
		}
		http.Error(w, msg, status)
	}
	ctx := r.Context()
	switch may, problem := s.mayEdit(ctx, r, repo); {
	case problem != "":
		ask(http.StatusServiceUnavailable, connAsk{Problem: problem})
		return
	case !may:
		ask(http.StatusForbidden, connAsk{Problem: "Only the admins of " + repo + " can change its connections. Ask one of them."})
		return
	}
	changer, ok := s.Launch.Store.(LauncherChanger)
	if s.Launch.Store == nil || !ok {
		ask(http.StatusServiceUnavailable, connAsk{Problem: launchersNoDBNow})
		return
	}
	all, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		f := s.storeFail(err, "change", launchersCantRead)
		ask(f.status, connAsk{Problem: f.msg})
		return
	}
	i := slices.IndexFunc(all, func(l launcher.Launcher) bool { return l.ID == id && strings.EqualFold(l.Repo, repo) })
	if i < 0 || all[i].Kind == launcher.KindWorker {
		ask(http.StatusNotFound, connAsk{Problem: connGone})
		return
	}
	was := all[i]
	login, uid := s.userID(r)
	if r.PostFormValue("v") != connVersion(was) {
		// Someone changed it since the form was made: the form again, as
		// it is now, so nothing is saved over their change.
		if isHX(r) {
			c := s.connChangeOf(repo, was, all, login, nil)
			c.Ask = &connAsk{Repo: repo, ID: id, Problem: connChangedMeanwhile}
			w.Header().Set("HX-Retarget", "#change-body-"+id)
			w.Header().Set("HX-Reswap", "innerHTML")
			s.renderHX(w, r, "agents", "connchange", c)
			return
		}
		http.Error(w, connChangedMeanwhile, http.StatusConflict)
		return
	}
	now, problem := s.connPicked(r, was, all, login)
	if problem != "" {
		ask(http.StatusUnprocessableEntity, connAsk{Problem: problem})
		return
	}
	tokenLabel, takesToken := s.connTakesToken(was.Kind)
	switch {
	case token != "" && !takesToken:
		ask(http.StatusUnprocessableEntity, connAsk{Problem: "This connection takes no token here. Leave it empty."})
		return
	case token != "" && (strings.ContainsFunc(token, func(c rune) bool { return c <= ' ' || c == 0x7f }) || len(token) > launcher.MaxSecret):
		ask(http.StatusUnprocessableEntity, connAsk{Problem: "Paste the " + strings.ToLower(tokenLabel) + " again, on one line."})
		return
	case token != "" && s.Launch.Sealer == nil:
		ask(http.StatusServiceUnavailable, connAsk{Problem: routineNoStore})
		return
	}
	changes := connChanges(was, now, token != "")
	if len(changes) == 0 {
		if s.rowDone(w, r, repo, launcherRow(id), connNothing, "") {
			return
		}
		http.Redirect(w, r, teamPath(repo)+"#how-agents-start", http.StatusSeeOther)
		return
	}
	if looser := connLooser(was, now, all); len(looser) > 0 && r.PostFormValue("confirm") != connConfirm(looser) {
		ask(http.StatusOK, connAsk{Looser: looser, Confirm: connConfirm(looser)})
		return
	}
	to := store.LauncherChange{Roles: now.Serves(), Tier: launcher.TierOf(now), RunsAs: strings.TrimSpace(now.RunsAs), By: pagePauseBy(login), ByID: uid, At: s.Now().UTC()}
	moved := !strings.EqualFold(to.RunsAs, strings.TrimSpace(was.RunsAs))
	if moved && to.RunsAs != "" {
		id, status, msg := s.runsAsID(ctx, repo, to.RunsAs)
		if msg != "" {
			ask(status, connAsk{Problem: msg})
			return
		}
		to.RunsAsID = id
	}
	if token != "" {
		sealed, err := store.SealLauncherSecret(ctx, s.Launch.Sealer, was, token)
		token = ""
		if err != nil {
			f := s.storeFail(err, "change", launchersCantSave)
			ask(f.status, connAsk{Problem: f.msg})
			return
		}
		to.Sealed = sealed
	}
	saved, err := changer.ChangeLauncher(ctx, repo, was.ID, was, to)
	switch {
	case err != nil:
		f := s.storeFail(err, "change", launchersCantSave)
		ask(f.status, connAsk{Problem: f.msg})
		return
	case !saved:
		ask(http.StatusConflict, connAsk{Problem: connChangedMeanwhile + " Reload the Team page."})
		return
	}
	s.recordConnChange(was, now, all, pagePauseBy(login), to.Sealed != nil)
	s.forgetSameAccount(repo) // roles, tier and account can each clear or make a reviewer hold
	s.Launch.kick(repo)
	note := "Saved: " + strings.Join(changes, "; ") + "."
	if to.Sealed != nil {
		note += " Press Test to check that it connects with the new token."
	}
	if s.rowDone(w, r, repo, launcherRow(id), note, "") {
		return
	}
	http.Redirect(w, r, teamPath(repo)+"#how-agents-start", http.StatusSeeOther)
}

// launcherRow picks launcher id's row on the Team page.
func launcherRow(id string) func(agentRow) bool {
	return func(a agentRow) bool { return a.Name == id && a.IsLauncher }
}

// connPicked is was with what the Change form asks for (r's "role",
// "tier" and "runs_as"), or what to fix. Only the choices the form offers
// are taken: anything else is refused, never taken for another choice.
func (s *Server) connPicked(r *http.Request, was launcher.Launcher, all []launcher.Launcher, login string) (launcher.Launcher, string) {
	now := was
	var roles []launcher.Role
	for _, v := range r.PostForm["role"] {
		role := launcher.Role(strings.TrimSpace(v))
		if !role.Valid() {
			return was, "Pick what it starts again from the list."
		}
		if !slices.Contains(roles, role) {
			roles = append(roles, role)
		}
	}
	switch {
	case len(roles) == 0:
		return was, "Pick at least one thing it starts."
	case len(roles) > 1 && launcher.SingleRoleKind(was.Kind):
		return was, "This connection starts one role. Pick one."
	}
	// The order of the list, so the same choice always saves the same.
	slices.SortFunc(roles, func(a, b launcher.Role) int { return connRoleIndex(a) - connRoleIndex(b) })
	now.Role, now.Roles = roles[0], nil
	if len(roles) > 1 {
		now.Roles = roles
	}
	tier := strings.TrimSpace(r.PostFormValue("tier"))
	if connTierRank(tier) >= len(connTierWords) {
		return was, "Pick the tier again: Light, Standard or Strong."
	}
	now.Tier = tier
	if _, sent := r.PostForm["runs_as"]; sent {
		v := strings.TrimSpace(r.PostFormValue("runs_as"))
		accounts := connAccounts(was, all, login)
		i := slices.IndexFunc(accounts, func(a connChoice) bool { return strings.EqualFold(a.Value, v) })
		if i < 0 {
			if accounts == nil {
				return was, connNoAccountNote
			}
			return was, "Pick the account it runs as again from the list."
		}
		now.RunsAs = accounts[i].Value
	}
	if len(now.Serves()) > 1 && strings.TrimSpace(now.RunsAs) == "" {
		return was, "A connection that starts more than one role needs the account it runs as. Pick one, or pick one role."
	}
	return now, ""
}

// recordConnChange puts a Change in What happened, by who, one line for
// each part that changed (roles, tier, account), as Your team, the
// launcher API and Setup record them. A new token is logged without the
// token.
// A roles change is judged against all, the repository's launchers before
// it (rolesDetail).
func (s *Server) recordConnChange(was, now launcher.Launcher, all []launcher.Launcher, who string, token bool) {
	repo := was.Repo
	if !slices.Equal(was.Serves(), now.Serves()) {
		s.Events.Add(events.Event{Repo: repo, Kind: events.LauncherRolesChanged, Agent: who, Launcher: now.ID, Detail: rolesDetail(was, now, all, all != nil)})
	}
	if b, a := launcher.TierOf(was), launcher.TierOf(now); a != b {
		s.Events.Add(events.Event{Repo: repo, Kind: events.LauncherTierChanged, Agent: who, Launcher: now.ID, Detail: describe(now) + ": now " + a})
	}
	if b, a := strings.TrimSpace(was.RunsAs), strings.TrimSpace(now.RunsAs); !strings.EqualFold(a, b) {
		s.Events.Add(events.Event{Repo: repo, Kind: events.LauncherRunsAsChanged, Agent: who, Launcher: now.ID,
			Detail: describe(now) + ": now runs as " + cmp.Or(a, runsAsNobody) + " (was " + cmp.Or(b, runsAsNobody) + ")"})
	}
	if token {
		s.Events.Add(events.Event{Repo: repo, Kind: events.LauncherSecretReplaced, Agent: who, Launcher: now.ID, Detail: describe(now)})
	}
	s.Log.Info("launchers: a connection changed on the Team page", "repo", repo, "launcher", now.ID, "by", who,
		"from", describe(was), "to", describe(now), "tier", launcher.TierOf(now), "runs_as", now.RunsAs, "new_token", token)
}

// How a launcher_roles_changed event's Detail ends (rolesDetail): the
// roles the launcher had, then whose reviewer approvals the change makes
// count, if any. Today › Needs you reads them (rolesChangeOf, #4496).
const (
	rolesWas         = ": was "
	rolesCountsSelf  = "; its approvals now count"
	rolesCountsOther = "; the reviewer's approvals of its pull requests now count"
	rolesCountsMaybe = "; approvals may now count"
)

// rolesDetail is the Detail of a launcher_roles_changed event for was
// becoming now, among all, the repository's launchers before the change
// (read false when they couldn't be read): the launcher as describe says
// it, the roles it had, and whether the change makes reviewer approvals
// count as another reviewer's that didn't, with the Change form's own
// check (connNowCounting, as connLooser asks first): its own, or another
// connection's (a builder that stops building makes a reviewer on its
// account count). Launchers not read count as looser (fail closed).
func rolesDetail(was, now launcher.Launcher, all []launcher.Launcher, read bool) string {
	d := describe(now) + rolesWas + strings.Join(roleNames(was), "+")
	if !read {
		return d + rolesCountsMaybe
	}
	counting := connNowCounting(connBeforeAfter(was, now, all))
	switch {
	case slices.ContainsFunc(counting, func(l launcher.Launcher) bool { return l.ID == now.ID }):
		d += rolesCountsSelf
	case len(counting) > 0:
		d += rolesCountsOther
	}
	return d
}

// launcherLevelsReader is a LauncherStore that also reads a repository's
// launchers in force with "Pause here" kept apart, and sets it
// (store.DB.LaunchersInForceHere and SetPausedHere, #4423).
type launcherLevelsReader interface {
	LaunchersInForceHere(ctx context.Context, r store.LauncherRepo) (store.LauncherLevelsHere, error)
	SetPausedHere(ctx context.Context, r store.LauncherRepo, launcherID, by string, paused bool) (bool, error)
}

// inheritedLauncher says where a launcher on the Team page comes from, and
// whether it is paused there or here.
type inheritedLauncher struct {
	// From is "organization <login>" or "project <name>".
	From string
	// PausedAtLevel: paused where it is set, so this repository can't
	// resume it and Pause here has nothing to add. PausedHere: this
	// repository paused it (Resume here undoes that).
	PausedAtLevel, PausedHere bool
}

// pausedText is the row's line when it is paused.
func (i inheritedLauncher) pausedText() string {
	if i.PausedAtLevel {
		return "Paused at " + i.From + " · Mergepace starts no agents with it until it is resumed there"
	}
	return "Paused here · Mergepace starts no agents with it for this repository until you resume it here"
}

// inheritedRow is a launcher set at an organization or a project, with
// where it comes from.
type inheritedRow struct {
	l    launcher.Launcher
	info *inheritedLauncher
}

// inheritedLaunchers are repo's launchers in force that are set at its
// organization or project, with Paused true when it is paused here too.
// None when the store can't tell or the levels can't be read now: the
// Team page then shows only the repository's own.
func (s *Server) inheritedLaunchers(ctx context.Context, repo string) []inheritedRow {
	rd, ok := s.Launch.Store.(launcherLevelsReader)
	if !ok {
		return nil
	}
	host, id := s.CurrentRepoID(ctx, repo)
	got, err := rd.LaunchersInForceHere(ctx, store.LauncherRepo{Name: repo, Host: host, RepoID: id})
	if err != nil {
		if !errors.Is(err, store.ErrLauncherLevelsUnknown) {
			s.Log.Warn("team: reading the launchers in force", "repo", repo, "err", err)
		}
		return nil
	}
	var out []inheritedRow
	for _, l := range got.Launchers {
		if !l.Shared() {
			continue
		}
		info := &inheritedLauncher{From: "organization " + l.Repo, PausedAtLevel: l.Paused, PausedHere: got.PausedHere[l.ID]}
		if l.Level == launcher.LevelProject {
			info.From = "project"
			if got.ProjectName != "" {
				info.From += " " + got.ProjectName
			}
		}
		l.Paused = l.Paused || info.PausedHere
		out = append(out, inheritedRow{l: l, info: info})
	}
	return out
}

// launcherPauseHerePage is POST /r/{owner}/{name}/agents/launcher-pause-here
// (paused true) or /launcher-resume-here with the form field "launcher": a
// repository admin (asked fresh) pauses or resumes, for this repository
// only, a launcher set at its organization or project (store.SetPausedHere,
// #221). It is never looser to pause, so nothing asks first; a resume only
// takes this repository's own pause away.
func (s *Server) launcherPauseHerePage(paused bool) http.HandlerFunc {
	verb, done := "resume", "resumed"
	if paused {
		verb, done = "pause", "paused"
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "Pause or resume a connection on Team.", http.StatusForbidden)
			return
		}
		repo, ok := s.pathRepo(w, r)
		if !ok {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
			return
		}
		id := strings.TrimSpace(r.PostFormValue("launcher"))
		if id == "" || len(id) > launcher.MaxID || notPlain(id) {
			http.Error(w, "Pick the connection to "+verb+" from the list on Team, then try again.", http.StatusUnprocessableEntity)
			return
		}
		ctx := r.Context()
		match := func(a agentRow) bool { return a.Name == id && a.IsLauncher }
		may, problem := s.mayEdit(ctx, r, repo)
		switch {
		case problem != "":
			s.rowFail(w, r, repo, match, problem, http.StatusServiceUnavailable)
			return
		case !may:
			s.rowFail(w, r, repo, match, "Only the admins of "+repo+" can "+verb+" its connections here. Ask one of them.", http.StatusForbidden)
			return
		}
		st, ok := s.Launch.Store.(launcherLevelsReader)
		if !ok {
			s.rowFail(w, r, repo, match, launchersNoDBNow, http.StatusServiceUnavailable)
			return
		}
		host, rid := s.CurrentRepoID(ctx, repo)
		login, _ := s.userID(r)
		_, err := st.SetPausedHere(ctx, store.LauncherRepo{Name: repo, Host: host, RepoID: rid}, id, pagePauseBy(login), paused)
		switch {
		case errors.Is(err, store.ErrPauseHereOwn), errors.Is(err, store.ErrPauseHereNotInForce):
			s.rowFail(w, r, repo, match, err.Error(), http.StatusConflict)
			return
		case errors.Is(err, store.ErrLauncherLevelsUnknown):
			s.rowFail(w, r, repo, match, err.Error(), http.StatusServiceUnavailable)
			return
		case err != nil:
			s.Log.Warn("launchers: "+verb+" here", "repo", repo, "launcher", id, "err", err)
			s.rowFail(w, r, repo, match, tryAgainText("Couldn't "+verb+" this connection", "Nothing changed"), http.StatusServiceUnavailable)
			return
		}
		if s.rowDone(w, r, repo, match, "Saved.", "launcher="+done) {
			return
		}
		http.Redirect(w, r, teamPath(repo)+"?launcher="+done, http.StatusSeeOther)
	}
}
