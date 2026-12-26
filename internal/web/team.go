package web

// "Set up my team" and Agents › "Your team" (docs/design/launch/README.md,
// "A ready-made team", part 1 and part 1a "Team v1"; #2411): one question
// with the answers Just me, Small team and Full team (internal/team), the
// one recommended for what is connected, and one short list before
// saving: what turns on, its cost and its "Looser:" lines first. Saving is
// admin only; it changes settings (and the roles of launchers that serve
// several roles) only, and goes in the settings' history and the log.
//
// The list before saving is a page (GET …/agents?team=<answer>#team), so
// the first run's step and the Agents screen open it with one link; only
// its Save posts (POST …/agents/team).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/team"
	"github.com/mergepace/mergepace/internal/web/agentspage"
	"github.com/mergepace/mergepace/internal/wording"
)

// teamSetUp is the ?team= value of "Set up my team": the list before
// saving for the recommended answer.
const teamSetUp = "set_up"

// teamSaved is the ?team= value after a save.
const teamSaved = "saved"

// teamView is "Your team" as the Agents screen shows it.
type teamView struct {
	Repo string
	// Now is the answer in force, by name ("Custom" when none matches).
	Now    string
	Custom bool
	// Choices are the three answers, in order.
	Choices []teamAnswer
	// Recommended is the recommended answer's name; Why says in one line
	// why it is Just me when review.other_person keeps a reviewer from
	// counting, else "".
	Recommended, Why string
	// CanEdit: the person is an admin and saved settings are loaded.
	CanEdit bool
	// Preview is the list before saving, while one is open.
	Preview *teamPreview
	// Missing are the roles the team in force needs with no agent, for
	// "What this repository needs" (teamMissing).
	Missing []planLine
	// Saved: the team was just saved. Problem says why nothing was
	// saved; Stale: the settings changed since the list was shown.
	Saved bool
	// Was is the answer before the save and Undo the link back to it, while
	// Saved and it was one of the three.
	Was, Undo string
	Problem   string
	Stale     bool
	// SoloRisky is set when nobody but you can approve and the rules in
	// force keep risky files on a person (#2784): the note, and for an
	// admin the Rules choice "Use a reviewer agent for risky files".
	SoloRisky *teamSoloRisky
	// Usage is the usage step (#2993): Setup's "Add the usage report"
	// button, while the agents' usage isn't reported; nil otherwise.
	Usage *teamUsageStep
}

// teamUsageStep is "Set up my team"'s usage step, and what its button
// answers in place (teamUsageAnswer).
type teamUsageStep struct {
	Repo string
	Add  *usageAdd
	// Edit: the person may press it (else "Ask a repository admin").
	Edit bool
	// Problem says why the press opened nothing.
	Problem string
}

// teamSoloRisky is the note under "Your team" for a solo owner whose
// risky pull requests wait for a person nobody here can give.
type teamSoloRisky struct {
	Repo, Text string
	// Answer, Version and Held are what the Rules pick needs (answer:<name>
	// with risky=reviewer); CanEdit shows its button.
	Answer, Version, Held string
	CanEdit               bool
}

// teamSoloRiskyText is the note: risky pull requests need a person other
// than you, and nobody here can give it.
const teamSoloRiskyText = "Risky pull requests need 1 person other than you, and nobody here can give that, so they wait for ever. Use a reviewer agent for them instead; the next screen shows what gets looser first."

// teamAnswer is one answer on the screen.
type teamAnswer struct {
	Key, Name, Line, Href string
	On, Recommended       bool
	// Direct: picking it adds no work, so one press saves it (with
	// "Saved: X → Y · Undo"); Version, Confirm and Held are what that
	// press sends. Custom has no button: it is the settings as they are.
	Direct                 bool
	Version, Confirm, Held string
	// Vals is what picking a Direct answer sends besides its key, as JSON
	// for htmx (every answer shares one radio name, so one form can't hold
	// each answer's own hidden fields).
	Vals string
}

// teamPreview is the short list shown before saving.
type teamPreview struct {
	Key, Name string
	// Version is the settings it was made from; Confirm the "Looser:"
	// lines as the Save sends them back.
	Version, Confirm string
	// Held is the versions of the repository's level the list was shown
	// with, as the Save sends them back (heldField), "" when there are none.
	Held          string
	Looser        []string
	TurnsOn, Cost []string
	// Changes are the settings that change, "<setting>: <was> → <now>".
	Changes []string
	// Same: nothing changes (the answer is already in force).
	Same bool
}

// teamState is what a post leaves for the page it renders.
type teamState struct {
	Preview *teamPreview
	Problem string
	Stale   bool
}

// teamLines says in one line what each answer turns on.
var teamLines = map[team.Answer]string{
	team.JustMe:    "Builders take tasks. Agents open pull requests under your account, so Merging says who approves them.",
	team.SmallTeam: "Builders, reviewer agents that check their pull requests, and a planner that answers their questions.",
	team.FullTeam:  "Small team, and the planner also writes tasks; an improver looks for improvements every 6 hours.",
	team.Custom:    "Your own mix of agents. Nothing changes until you pick another choice.",
}

// teamTurnsOn is what an answer turns on, a line each. Who may merge is
// Rules' to say, so no line here is about it.
func teamTurnsOn(a team.Answer) []string {
	switch a {
	case team.JustMe:
		return []string{"Builders take tasks."}
	case team.SmallTeam:
		return []string{"Builders take tasks.", "Reviewer agents check agent pull requests.", "Planner agent: answers builders' questions."}
	case team.FullTeam:
		return []string{"Builders take tasks.", "Reviewer agents check agent pull requests.", "Planner agent: everything (questions, plans and tasks).", "Improver agent: every 6 hours."}
	}
	return nil
}

// teamCost is what answer a costs under c (the settings with it applied):
// starts a day per role from its daily limit, and usage once measured.
func teamCost(a team.Answer, c config.Config) []string {
	var out []string
	if a == team.JustMe {
		out = append(out, fmt.Sprintf("Builders: up to %d agent starts a day.", c.Pace.DailyStarts))
	} else {
		out = append(out, fmt.Sprintf("Builders and reviewers: up to %d agent starts a day together.", c.Pace.DailyStarts))
	}
	if config.PlannerRank(c.PlannerLevel()) >= config.PlannerRank(config.PlannerQuestions) {
		out = append(out, fmt.Sprintf("Planner agent: up to %d starts a day.", c.PlannerDailyStarts()))
	}
	switch c.ImproverLevel() {
	case config.ImproverEvery6Hours:
		out = append(out, fmt.Sprintf("Improver agent: up to %d starts a day.", min(c.ImproverDailyStarts(), 4)))
	case config.ImproverOnceADay:
		out = append(out, "Improver agent: up to 1 start a day.")
	}
	switch c.QALevel() {
	case config.QAAfterDeploy:
		out = append(out, "QA tester: one start after each deploy, at most 1 at a time.")
	case config.QADaily:
		out = append(out, "QA tester: up to 1 start a day.")
	}
	switch c.SecurityLevel() {
	case config.SecurityRiskyMerges:
		out = append(out, "Security reviewer: one start after a merge that touched risky files, at most 1 at a time.")
	case config.SecurityWeekly:
		out = append(out, "Security reviewer: up to 1 start a week.")
	}
	if c.TriageLevel() == config.TriageOn {
		out = append(out, fmt.Sprintf("Triage agent: one start for each issue someone without write access opens, up to %d a day.", c.TriageDailyStarts()))
	}
	return append(out, "Usage: Measured after the first week.")
}

// teamVersion is the version of what an answer reads and changes: the
// merge rules, planner and improver in force, and each launcher's roles.
func teamVersion(c config.Config, ls []launcher.Launcher) string {
	type ln struct {
		ID     string          `json:"id"`
		Roles  []launcher.Role `json:"roles"`
		Paused bool            `json:"paused"`
	}
	v := struct {
		Merge     mergerule.Policy `json:"merge"`
		Planner   string           `json:"planner"`
		Improver  string           `json:"improver"`
		Launchers []ln             `json:"launchers"`
	}{Merge: c.Merge, Planner: c.PlannerLevel(), Improver: c.ImproverLevel()}
	for _, l := range ls {
		v.Launchers = append(v.Launchers, ln{l.ID, l.Serves(), l.Paused})
	}
	slices.SortFunc(v.Launchers, func(a, b ln) int { return strings.Compare(a.ID, b.ID) })
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

// teamPerson is who runs l's agents, for review.other_person: its runs_as
// account, else the signed-in person who added it; "" when unknown (a
// worker waited, or the server's own key added it).
func teamPerson(l launcher.Launcher) string {
	if p := strings.TrimSpace(l.RunsAs); p != "" {
		return strings.ToLower(p)
	}
	if l.CreatedByID != 0 {
		return strings.ToLower(strings.TrimSpace(l.CreatedBy))
	}
	return ""
}

// teamWhyJustMe is the line saying why Just me is recommended when only
// review.other_person keeps Small team from it.
const teamWhyJustMe = "Just me is recommended: this repository counts only another person's approval, and your reviewer agents would run as the same person as your builders, so their approvals wouldn't count."

// teamWhySolo is the line saying why Small team, not Just me, is
// recommended when nobody but whoever opens a pull request can approve it
// (#2760): Just me's "I'll approve" could never be met.
const teamWhySolo = "Small team is recommended. " + noApproversSentence + " A reviewer agent approves them instead."

// teamWhySoloNoKey is teamWhySolo when the only reviewers connected are a
// routine's that get no approval key, so their approvals wouldn't count
// (#2784): the fix is the account the routine runs as.
const teamWhySoloNoKey = "Small team is recommended. " + noApproversSentence + " The reviewer agents your routine starts can't approve yet: set the account the routine runs as on Agents."

// teamWhySoloOtherPerson is teamWhySolo when review.other_person also
// keeps the reviewers connected now from counting: the one fix is a
// reviewer that runs as another account.
const teamWhySoloOtherPerson = "Small team is recommended. " + noApproversSentence + " This repository counts only another person's approval, so add a reviewer agent that runs as another account."

// recommendTeam is the answer recommended for ls (repo's launchers) under
// c: Small team once a reviewer whose approvals count can serve the
// repository, else Just me. A reviewer counts when a launcher that isn't
// paused or stopped starts reviewers on its own key (a launcher of one
// role), or serves several roles (or would, once the answer adds the
// reviewer role) and gives its reviewer starts their own approval key
// (givesKey, #2375). With review.other_person on, it counts only when it
// runs as a known person other than everyone who runs the builders; when
// that is all that stops it, why says so.
//
// solo: nobody but whoever opens a pull request can approve one here
// (known, not guessed: approversForRules). Just me then can't work, as
// agents open pull requests under that person's account and GitHub
// doesn't let an author approve their own, so Small team is recommended
// with why saying so, even before a reviewer is connected ("What this
// repository needs" then shows the reviewer with Add).
func recommendTeam(c config.Config, ls []launcher.Launcher, givesKey func(launcher.Launcher) bool, solo bool) (a team.Answer, why string) {
	builders := map[string]bool{}
	for _, l := range ls {
		if !l.Paused && l.ServesRole(launcher.RoleBuilder) {
			builders[teamPerson(l)] = true
		}
	}
	found, noKey := false, false
	for _, l := range ls {
		if l.Paused || l.Broken != "" {
			continue
		}
		switch {
		case launcher.SingleRoleKind(l.Kind):
			if !l.ServesRole(launcher.RoleReviewer) {
				continue
			}
		case l.ServesRole(launcher.RoleReviewer) || l.ServesRole(launcher.RoleBuilder):
			with := l
			if !l.ServesRole(launcher.RoleReviewer) {
				with.Roles = append(slices.Clone(l.Serves()), launcher.RoleReviewer)
			}
			if givesKey == nil || !givesKey(with) {
				noKey = true
				continue
			}
		default:
			continue
		}
		found = true
		if !c.Merge.Review.OtherPerson {
			return team.SmallTeam, ""
		}
		if p := teamPerson(l); p != "" && !builders[p] {
			return team.SmallTeam, ""
		}
	}
	switch {
	case solo && found:
		return team.SmallTeam, teamWhySoloOtherPerson
	case solo && noKey:
		return team.SmallTeam, teamWhySoloNoKey
	case solo:
		return team.SmallTeam, teamWhySolo
	case found:
		return team.JustMe, teamWhyJustMe
	}
	return team.JustMe, ""
}

// teamLaunchers is repo's launchers for "Your team"; ok is false when they
// can't be read (then nothing is offered or saved: the "Looser:" lines
// depend on them). No launcher store: none.
func (s *Server) teamLaunchers(ctx context.Context, repo string) (ls []launcher.Launcher, ok bool) {
	if s.Launch.Store == nil {
		return nil, true
	}
	ls, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		s.Log.Warn("your team: reading the launchers", "repo", repo, "err", err)
		return nil, false
	}
	return ls, true
}

// teamForm is "Your team" for repo under cfg (the settings in force), or
// nil while the launchers can't be read. state is what a post left; the
// page's ?team= opens the list before saving.
func (s *Server) teamForm(r *http.Request, repo string, cfg config.Config, state *teamState) *teamView {
	ls, ok := s.teamLaunchers(r.Context(), repo)
	if !ok {
		return nil
	}
	if cfg, ok = s.teamRules(r.Context(), repo, cfg); !ok {
		return nil
	}
	now := team.InForce(cfg)
	n, known := s.teamApprovers(r.Context(), repo, cfg.Merge.Reviewers)
	solo := known && n == 0
	rec, why := recommendTeam(cfg, ls, s.givesApprovalKey, solo)
	base := agentsPath(repo) + "?team="
	v := &teamView{Repo: repo, Now: now.Title(), Custom: now == team.Custom, Recommended: rec.Title(), Why: why,
		CanEdit: s.canEdit(r.Context(), r, repo) && s.settingsReady()}
	held := ""
	if v.CanEdit {
		held = s.heldShown(r.Context(), repo)
	}
	for _, a := range team.Answers {
		c := teamAnswer{Key: string(a), Name: a.Title(), Line: teamLines[a], Href: base + string(a) + "#team",
			On: a == now, Recommended: a == rec}
		// An answer that adds no work saves at once.
		if p, err := teamPreviewOf(cfg, ls, a); v.CanEdit && err == nil && !p.Same && len(p.Looser) == 0 {
			c.Direct, c.Version, c.Confirm, c.Held = true, p.Version, p.Confirm, held
			vals := map[string]string{"v": c.Version, "confirm": c.Confirm}
			if held != "" {
				vals["lv"] = held
			}
			b, _ := json.Marshal(vals)
			c.Vals = string(b)
		}
		v.Choices = append(v.Choices, c)
	}
	v.Choices = append(v.Choices, teamAnswer{Key: string(team.Custom), Name: team.Custom.Title(), Line: teamLines[team.Custom], On: now == team.Custom})
	v.Missing = slices.Concat(teamMissing(repo, cfg, ls), s.qaMissing(r.Context(), repo, cfg, ls), securityMissing(repo, cfg, ls), triageMissing(repo, cfg, ls))
	v.Usage = s.teamUsage(r, repo)
	// The note stays for rules saved before #3066 (risky files still on
	// a person); a save of Small team or Full team now fixes them too.
	if solo && (now == team.SmallTeam || now == team.FullTeam) {
		v.SoloRisky = s.teamSoloRisky(r.Context(), repo, cfg, v.CanEdit)
	}
	q := r.URL.Query().Get("team")
	if a := r.URL.Query().Get("answer"); q == "" && team.Known(team.Answer(a)) {
		q = a // the choices are one radio group named "answer"
	}
	switch {
	case state != nil:
		v.Preview, v.Problem, v.Stale = state.Preview, state.Problem, state.Stale
	case q == teamSaved:
		v.Saved = true
		if was := team.Answer(r.URL.Query().Get("was")); was != now && (team.Known(was) || was == team.Custom) {
			v.Was = was.Title()
			if team.Known(was) {
				v.Undo = base + string(was) + "#team"
			}
		}
	case v.CanEdit && (q == teamSetUp || team.Known(team.Answer(q))):
		a := team.Answer(q)
		if q == teamSetUp {
			a = rec
		}
		if p, err := teamPreviewOf(cfg, ls, a); err == nil {
			v.Preview = p
		}
	}
	if v.Preview != nil {
		// Read with the list, so a save over a newer change is refused.
		v.Preview.Held = s.heldShown(r.Context(), repo)
	}
	return v
}

// teamUsage is "Your team"'s usage step: Setup's "Add the usage report"
// (the same button, posting to the same address), while the usage row is
// to do and Mergepace can open the pull request; nil otherwise (done, not
// read, only workers, which report by themselves, or no GitHub App). edit:
// the person may press it.
func (s *Server) teamUsage(r *http.Request, repo string) *teamUsageStep {
	if s.Setup == nil || s.changeHostOf() == nil {
		return nil
	}
	u, ok := s.usageFacts(r.Context(), repo)
	if !ok || setupcheck.UsageRow(u).State != setupcheck.Problem || s.onlyWorkers(r.Context(), repo) {
		return nil
	}
	// The hook is already on the default branch: nothing to add, as on
	// Setup (#3899). Same cached read, so no extra GitHub call.
	if s.usageHookOnMain(r.Context(), repo) {
		return nil
	}
	server, err := s.usageServer(r)
	agent := err != nil || s.usageViaConnector(r.Context(), repo)
	// Shown as every button is, from the kept answer; the press asks fresh.
	may := s.canEdit(r.Context(), r, repo)
	return &teamUsageStep{Repo: repo, Add: &usageAdd{Action: repoPath(repo) + "/setup/" + setupUsageReport, Line: usageAddLine(server, agent)}, Edit: may}
}

// teamUsageAnswer answers "Add the usage report" pressed on "Set up my
// team" (htmx, from=team) with its step alone: the pull request, or why
// nothing was opened with a link to Setup's copy steps. It reports false,
// and writes nothing, for any other press.
func (s *Server) teamUsageAnswer(w http.ResponseWriter, r *http.Request, repo string, opened *changeOpened, problem string) bool {
	if !isHX(r) || r.PostFormValue("from") != "team" {
		return false
	}
	server, err := s.usageServer(r)
	agent := err != nil || s.usageViaConnector(r.Context(), repo)
	step := teamUsageStep{Repo: repo, Edit: problem == "", Problem: problem,
		Add: &usageAdd{Action: repoPath(repo) + "/setup/" + setupUsageReport, Line: usageAddLine(server, agent), Opened: opened}}
	return s.renderHX(w, r, "agents", "team-usage", step)
}

// teamSoloRisky is the note for a solo owner whose rules in force keep
// risky files on a person, nil when they don't (or aren't one of the four
// answers, which the Rules pick can't start from).
func (s *Server) teamSoloRisky(ctx context.Context, repo string, cfg config.Config, canEdit bool) *teamSoloRisky {
	got, _, ok := mergerule.ReadBack(cfg.Merge)
	if !ok || got.Risky.Kind != mergerule.People {
		return nil
	}
	name, riskyReviewer := answerOf(cfg.Merge)
	if name == "" || riskyReviewer {
		return nil
	}
	own := s.Settings != nil && s.Settings.For(repo).Merge != nil
	return &teamSoloRisky{Repo: repo, Text: teamSoloRiskyText, Answer: name, Version: rulesVersion(cfg.Merge, own),
		Held: s.heldShown(ctx, repo), CanEdit: canEdit}
}

// teamRules is cfg (the settings in force for repo) with the merge rules
// in force as Your team reads and saves them: once this copy reads levels,
// the repository's own rules over those the levels above put in force
// (rulesBase), as saveTeam compares them. ok is false while they can't be
// read: then nothing is offered (fail closed).
func (s *Server) teamRules(ctx context.Context, repo string, cfg config.Config) (config.Config, bool) {
	if s.Settings == nil || !s.levelsOn(ctx) {
		return cfg, true
	}
	base, err := s.rulesBase(ctx, repo)
	if err != nil {
		return cfg, false
	}
	st, _, err := s.editChecked(ctx, repo)
	if editStop(err) {
		return cfg, false
	}
	cfg.Merge = st.Apply(base).Merge
	return cfg, true
}

// teamPreviewOf is the list before saving answer a over cfg and ls.
func teamPreviewOf(cfg config.Config, ls []launcher.Launcher, a team.Answer) (*teamPreview, error) {
	plan, err := team.Apply(cfg, ls, a)
	if err != nil {
		return nil, err
	}
	p := &teamPreview{Key: string(a), Name: a.Title(), Version: teamVersion(cfg, ls), Confirm: looserKey(plan.Looser),
		Looser: plan.Looser, TurnsOn: teamTurnsOn(a), Cost: teamCost(a, plan.Config), Same: len(plan.Changes) == 0}
	for _, c := range plan.Changes {
		p.Changes = append(p.Changes, c.Setting+": "+c.Was+" → "+c.Now)
	}
	return p, nil
}

// teamMissing are the roles the team in force (under cfg) needs that no
// launcher that isn't paused starts, for "What this repository needs":
// the planner and the improver, which the agent plan doesn't count
// (builders and reviewers are its own lines, with their Add). Each comes
// with its Add: "Your team" again when a launcher would take the role
// from the answer, else "Add agents".
func teamMissing(repo string, cfg config.Config, ls []launcher.Launcher) []planLine {
	a := team.InForce(cfg)
	var out []planLine
	for _, r := range team.Roles(a) {
		if r != launcher.RolePlanner && r != launcher.RoleImprover {
			continue
		}
		if slices.ContainsFunc(ls, func(l launcher.Launcher) bool { return !l.Paused && l.ServesRole(r) }) {
			continue
		}
		add := addFor(repo, r)
		if p, err := team.Apply(cfg, ls, a); err == nil && slices.ContainsFunc(p.Launchers, func(l launcher.Launcher) bool { return l.ServesRole(r) }) {
			add = agentsPath(repo) + "?team=" + string(a) + "#team"
		}
		out = append(out, planLine{Text: teamRoleText(r), Gap: true, Add: add})
	}
	return out
}

// qaMissing are the lines "What this repository needs" gets while the QA
// tester is on and can't start: no app address (Mergepace's one next
// action then: "Add the app's address", in its panel) or no agent for the role. Nothing when qa is off.
func (s *Server) qaMissing(ctx context.Context, repo string, cfg config.Config, ls []launcher.Launcher) []planLine {
	if cfg.QALevel() == config.QAOff {
		return nil
	}
	var out []planLine
	if addr, _, err := s.qaAddressOf(ctx, repo, cfg); err == nil && addr == "" {
		out = append(out, planLine{Text: "Add the app's address: the QA tester needs one to try the app", Gap: true, Add: agentsAt(repo, "qa")})
	}
	if !slices.ContainsFunc(ls, func(l launcher.Launcher) bool { return !l.Paused && l.ServesRole(launcher.RoleQA) }) {
		out = append(out, planLine{Text: "QA tester: it is turned on, and no agent starts it", Gap: true, Add: addFor(repo, launcher.RoleQA)})
	}
	return out
}

// addFor opens Add an agent with role picked.
func addFor(repo string, role launcher.Role) string {
	return agentsAt(repo, agentspage.Add) + "&role=" + string(role)
}

// roleMissing is the line text "What this repository needs" gets while a
// role is on and no agent of ls that isn't paused starts it (starts says
// which can); nothing while it is off.
func roleMissing(repo string, role launcher.Role, on bool, ls []launcher.Launcher, starts func(launcher.Launcher) bool, text string) []planLine {
	if !on || slices.ContainsFunc(ls, func(l launcher.Launcher) bool { return !l.Paused && starts(l) }) {
		return nil
	}
	return []planLine{{Text: text, Gap: true, Add: addFor(repo, role)}}
}

// securityMissing is roleMissing for the security reviewer.
func securityMissing(repo string, cfg config.Config, ls []launcher.Launcher) []planLine {
	return roleMissing(repo, launcher.RoleSecurity, cfg.SecurityLevel() != config.SecurityOff, ls,
		func(l launcher.Launcher) bool { return l.ServesRole(launcher.RoleSecurity) },
		"Security reviewer: it is turned on, and no agent starts it")
}

// triageMissing is roleMissing for the triage agent: only an agent whose
// one role is triage starts it (launcher.Launcher.TriageOnly), so one that
// also builds doesn't count.
func triageMissing(repo string, cfg config.Config, ls []launcher.Launcher) []planLine {
	return roleMissing(repo, launcher.RoleTriage, cfg.TriageLevel() == config.TriageOn, ls, launcher.Launcher.TriageOnly,
		"Triage agent: it is turned on, and no agent with only the triage role starts it")
}

// teamRoleText is the agent plan's line for role r with no agent.
func teamRoleText(r launcher.Role) string {
	switch r {
	case launcher.RolePlanner:
		return "Planner agent: your team needs one, and no agent starts it"
	case launcher.RoleImprover:
		return "Improver agent: your team needs one, and no agent starts it"
	}
	return string(r) + ": your team needs one, and no agent starts it"
}

// teamRoutes adds "Your team"'s Save.
func (s *Server) teamRoutes(mux *http.ServeMux) {
	mux.Handle("POST /r/{owner}/{name}/agents/team", s.settingsUI(s.saveTeam))
}

// teamBack renders the Agents screen with state.
func (s *Server) teamBack(w http.ResponseWriter, r *http.Request, repo string, code int, state teamState) {
	if s.teamHX(w, r, repo, &state) {
		return
	}
	if code != http.StatusOK {
		w.WriteHeader(code)
	}
	s.renderAgents(w, r, repo, &usageState{Team: &state})
}

// teamHX answers an htmx post (#2979) with only the "Your team" block as
// state leaves it, 200 whatever the state (a problem is said inside it).
// It reports false, and writes nothing, for any other request.
func (s *Server) teamHX(w http.ResponseWriter, r *http.Request, repo string, state *teamState) bool {
	if !isHX(r) {
		return false
	}
	d := s.connectPage(r, pageData{Repo: repo, Tab: tabAgents})
	d.Usage = s.usageForm(r, repo, usageBackAgents, &usageState{Team: state})
	if d.Usage == nil || d.Usage.Team == nil {
		return false
	}
	return s.renderHX(w, r, "agents", "team", d.Usage.Team)
}

// saveTeam is POST /r/{owner}/{name}/agents/team: Save under the list
// before saving. It saves only the version of the settings and launchers
// the list was made from, and only with the "Looser:" lines it showed
// sent back; otherwise it shows the list again, as it is now.
func (s *Server) saveTeam(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Set up your team on Agents.", http.StatusForbidden)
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
	fail := func(code int, problem string) { s.teamBack(w, r, repo, code, teamState{Problem: problem}) }
	answer := team.Answer(r.PostFormValue("answer"))
	if !team.Known(answer) {
		fail(http.StatusUnprocessableEntity, "Nothing was saved: pick Just me, Small team or Full team.")
		return
	}
	if s.Settings == nil {
		fail(http.StatusServiceUnavailable, "This server keeps no repository settings, so this can't be changed here. Whoever runs it sets up the database.")
		return
	}
	if may, problem := s.mayEdit(r.Context(), r, repo); !may {
		if problem != "" {
			fail(http.StatusServiceUnavailable, problem)
			return
		}
		fail(http.StatusForbidden, "Only the repository's admins can set up the team. Ask one of them.")
		return
	}
	if !s.settingsReady() {
		fail(http.StatusServiceUnavailable, "Saved settings are still loading. Try again in a minute.")
		return
	}
	_, _, err := s.editChecked(r.Context(), repo)
	if editStop(err) {
		w.Header().Set("Retry-After", "60")
		fail(http.StatusServiceUnavailable, err.Error())
		return
	}
	ls, ok := s.teamLaunchers(r.Context(), repo)
	if !ok {
		w.Header().Set("Retry-After", "60")
		fail(http.StatusServiceUnavailable, "Nothing was saved: Mergepace couldn't read this repository's agents. Try again in 1 minute.")
		return
	}
	sent, confirm := r.PostFormValue("v"), postedConfirm(r)
	// The settings a repository without its own follows: the server's,
	// or once levels are read, those in force from the levels above, as
	// the list showed them (teamRules).
	base, err := s.rulesBase(r.Context(), repo)
	if err != nil {
		w.Header().Set("Retry-After", "60")
		fail(http.StatusServiceUnavailable, "Nothing was saved: "+err.Error())
		return
	}
	by, at := s.user(r), s.Now().UTC()
	var (
		plan    team.Plan
		stale   bool
		ask     *teamPreview
		changed bool
		perr    error
	)
	before, after, err := s.updateHeld(r.Context(), s.heldByOf(r), repo, func(st *settings.Settings) {
		stale, ask, changed, perr = false, nil, false, nil
		cur := st.Apply(base)
		// Against the version the list was made from, re-read under the
		// lock; none sent counts as out of date (fail closed).
		if sent == "" || sent != teamVersion(cur, ls) {
			stale = true
			return
		}
		if plan, perr = team.Apply(cur, ls, answer); perr != nil {
			return
		}
		for _, l := range plan.Launchers {
			// The launcher's own error isn't shown: it may name its
			// address, which lists never show.
			if l.Validate() != nil {
				perr = fmt.Errorf("connection %s can't take the new roles", l.ID)
				return
			}
		}
		if confirm != looserKey(plan.Looser) {
			// Never looser without its "Looser:" lines shown first.
			ask, _ = teamPreviewOf(cur, ls, answer)
			return
		}
		next := *st
		// Saved only when they change what is in force, so a repository
		// following the server's value keeps following it.
		if plan.Config.Planner != cur.PlannerLevel() {
			next.Planner = plan.Config.Planner
		}
		if plan.Config.Improver != cur.ImproverLevel() {
			next.Improver = plan.Config.Improver
		}
		if changed = next.Planner != st.Planner || next.Improver != st.Improver; !changed {
			return
		}
		next.UpdatedBy, next.UpdatedAt = by, at
		*st = next
	})
	switch {
	case err != nil:
		fail(saveErrCode(w, err), "Nothing was saved: "+err.Error())
		return
	case perr != nil:
		fail(http.StatusUnprocessableEntity, "Nothing was saved: "+perr.Error()+". Change it on Agents, then try again.")
		return
	case stale:
		s.teamBack(w, r, repo, http.StatusConflict, teamState{Stale: true})
		return
	case ask != nil:
		s.teamBack(w, r, repo, http.StatusConflict, teamState{Preview: ask})
		return
	}
	for _, l := range plan.Looser {
		s.Log.Info("settings change", "repo", repo, "by", by, "change", l)
	}
	if changed {
		was, now := before.Apply(base), after.Apply(base)
		if was.PlannerLevel() != now.PlannerLevel() {
			s.Log.Info("planner change", "repo", repo, "by", by, "from", was.PlannerLevel(), "to", now.PlannerLevel())
		}
		if was.ImproverLevel() != now.ImproverLevel() {
			s.Log.Info("improver change", "repo", repo, "by", by, "from", was.ImproverLevel(), "to", now.ImproverLevel())
		}
		s.Log.Info("settings saved", "repo", repo, "by", by, "setting", "team_"+string(answer))
		s.afterSettings(repo)
	}
	if problem := s.teamRoles(r.Context(), repo, by, plan.Launchers); problem != "" {
		s.teamBack(w, r, repo, http.StatusServiceUnavailable, teamState{Problem: problem})
		return
	}
	// The team's roles with no agent: the screen goes on into "Add
	// agents", filled in for the first of them.
	savedReq := r.Clone(r.Context())
	wasQ := "team=" + teamSaved + "&was=" + string(team.InForce(before.Apply(base)))
	savedReq.URL.RawQuery = wasQ
	to := agentsPath(repo) + "?" + wasQ + "#team"
	if fresh, ok := s.teamLaunchers(r.Context(), repo); ok {
		if miss := teamMissing(repo, after.Apply(base), fresh); len(miss) > 0 {
			if u, err := url.Parse(miss[0].Add); err == nil {
				q := u.Query()
				q.Set("team", teamSaved)
				q.Set("was", string(team.InForce(before.Apply(base))))
				u.RawQuery = q.Encode()
				to = u.String()
			}
		}
	}
	if isHX(r) {
		if !strings.Contains(to, "?"+wasQ+"#team") {
			// On to "Add agents" for a role with no agent: another page.
			w.Header().Set("HX-Redirect", to)
			w.WriteHeader(http.StatusOK)
			return
		}
		if s.teamHX(w, savedReq, repo, nil) {
			return
		}
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// teamRoles gives each launcher in ls its new roles, as Your team's
// answer planned: each is read again first and changed only when it is
// still there with the roles the plan was made from, so a launcher
// removed or changed meanwhile is left alone. The change goes in the log.
// It says what couldn't be changed, "" when all were.
func (s *Server) teamRoles(ctx context.Context, repo, by string, ls []launcher.Launcher) string {
	if len(ls) == 0 || s.Launch.Store == nil {
		return ""
	}
	now, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		s.Log.Warn("your team: reading the launchers again", "repo", repo, "err", err)
		return "Couldn't give the connections their new roles. Your team's settings are saved. Press Save again in 1 minute."
	}
	var failed []string
	kick := false
	for _, want := range ls {
		i := slices.IndexFunc(now, func(l launcher.Launcher) bool { return l.ID == want.ID })
		if i < 0 {
			continue // removed meanwhile: left removed
		}
		l := now[i]
		if !teamRolesFrom(l.Serves(), want.Roles) {
			continue // changed meanwhile: shown again on the page
		}
		was := describe(l)
		l.Roles = slices.Clone(want.Roles)
		ok, err := s.Launch.Store.SetLauncherRoles(ctx, repo, l.ID, now[i].Serves(), want.Roles)
		if err != nil {
			s.Log.Warn("your team: giving a launcher its roles", "repo", repo, "launcher", l.ID, "err", err)
			failed = append(failed, l.ID)
			continue
		}
		if !ok {
			continue // removed or changed since it was read: left alone
		}
		kick = true
		s.Log.Info("launcher roles change", "repo", repo, "by", by, "launcher", l.ID, "from", was, "to", describe(l))
		if s.Events != nil {
			// Judged as the Change form judges it, against the
			// launchers with this answer's earlier changes in (#4496).
			s.Events.Add(events.Event{Repo: repo, Kind: events.LauncherRolesChanged, Agent: by, Launcher: l.ID, Detail: rolesDetail(now[i], l, now, true)})
		}
		now[i] = l
	}
	if kick {
		s.Launch.kick(repo)
	}
	if len(failed) > 0 {
		return "Couldn't give the connection " + wording.AndList(failed) + " its new roles. Your team's settings are saved. Press Save again in 1 minute."
	}
	return ""
}

// teamRolesFrom reports whether next is have with roles added at its end
// only: the launcher still has the roles the plan was made from.
func teamRolesFrom(have, next []launcher.Role) bool {
	return len(next) > len(have) && slices.Equal(next[:len(have)], have)
}

// SavedUI is "Saved: Just me → Small team · Undo" ("saved" in layout.html).
func (v teamView) SavedUI() *uiSaved {
	what := v.Now
	if v.Was != "" {
		what = v.Was + " → " + v.Now
	}
	sv := &uiSaved{What: what}
	if v.Undo != "" {
		sv.Undo = &uiAction{Label: "Undo", Href: v.Undo, Get: v.Undo, Target: "#team", Swap: "outerHTML"}
	}
	return sv
}
