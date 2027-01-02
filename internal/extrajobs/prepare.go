package extrajobs

import (
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/team"
	"github.com/mergepace/mergepace/internal/web/agentspage"
)

// Pick is one ticked row, with what it asks for: the QA tester's address
// and the docs writer's folders.
type Pick struct {
	ID      string
	Address string
	Folders []string
}

// Change is one value the save sets: Key is a setting of internal/levels or
// another key of the feature list (docs_tasks, docs.watch, docs.paths,
// release_notes, release_notes_path); Value is a string, or a []string for
// the lists. Row is the row it belongs to.
type Change struct {
	Row, Key string
	Value    any
}

// Job is a connection that gets one or more jobs with the save: Was as it
// was read, Now with the roles added. Rows are the rows that give them.
type Job struct {
	Rows     []string
	Was, Now launcher.Launcher
}

// Plan is what saving the picks does: every change and job, and the
// "Looser:" lines of all of them together, so they are asked once.
type Plan struct {
	Changes []Change
	Jobs    []Job
	Looser  []string
}

// RowError says which row can't be saved, and why, in words for the screen.
type RowError struct {
	Row, Name, Why string
	// locked: a lock or a stricter level above leaves it out.
	locked bool
}

func (e *RowError) Error() string {
	if e.Name == "" {
		return e.Why
	}
	return e.Name + ": " + e.Why
}

// Locked reports whether a lock or a stricter level above leaves the row out.
func (e *RowError) Locked() bool { return e.locked }

// The words of a refusal.
const (
	unknownRow   = "It isn't one of the jobs offered here."
	alreadyOn    = "It is on already. Change it in its own panel."
	askedTwice   = "It was picked twice."
	needAddress  = "Give your app's address, so it knows where to test."
	needFolders  = "Give the folders whose changes need docs, one a line, like src/."
	badFolders   = "The folders must be paths inside the repository, like src/."
	noModel      = "It needs a model: this server has none of its own. Add your workspace's own model key first."
	levelsUnread = "Mergepace can't read the settings above this repository just now. Try again in a minute."
)

// Prepare is what saving picks does, or the first row that can't be saved
// and why (a *RowError): one unknown or on already, one that a lock or a
// stricter level above leaves out, a job no connected agent can do, the QA
// tester without an address or the docs writer without folders.
func Prepare(f Facts, picks []Pick) (Plan, error) { return f.prepare(picks, true) }

// prepare is Prepare; full false leaves out what a tick asks for (the
// address, the folders), for a row's own preview.
func (f Facts) prepare(picks []Pick, full bool) (Plan, error) {
	b := builder{f: f, cfg: f.Config, was: map[string]launcher.Launcher{}, rows: map[string][]string{}}
	b.state = slices.Clone(f.Launchers)
	seen := map[string]bool{}
	for _, o := range featurelist.Offers() {
		i := slices.IndexFunc(picks, func(p Pick) bool { return p.ID == o.ID })
		if i < 0 {
			continue
		}
		if seen[o.ID] || slices.ContainsFunc(picks[i+1:], func(p Pick) bool { return p.ID == o.ID }) {
			return Plan{}, &RowError{Row: o.ID, Name: o.Name, Why: askedTwice}
		}
		seen[o.ID] = true
		if err := b.add(o, picks[i], full); err != nil {
			return Plan{}, err
		}
	}
	for _, p := range picks {
		if !seen[p.ID] {
			return Plan{}, &RowError{Row: p.ID, Why: unknownRow}
		}
	}
	if err := b.levels(); err != nil {
		return Plan{}, err
	}
	return b.plan(), nil
}

// builder puts a plan together, row by row.
type builder struct {
	f   Facts
	cfg config.Config
	// state is the connections with the jobs given so far; was as read.
	state []launcher.Launcher
	was   map[string]launcher.Launcher
	rows  map[string][]string
	order []string

	changes []Change
	looser  []string
}

// add adds row o, picked as p.
func (b *builder) add(o featurelist.Offer, p Pick, full bool) error {
	refuse := func(why string) error { return &RowError{Row: o.ID, Name: o.Name, Why: why} }
	if !b.f.TasksGiven && o.ID != featurelist.OfferHelper && o.Of != featurelist.OfferHelper {
		return refuse(unknownRow)
	}
	if b.f.on(o.ID) {
		return refuse(alreadyOn)
	}
	set := func(key string, v any) { b.changes = append(b.changes, Change{Row: o.ID, Key: key, Value: v}) }
	switch o.ID {
	case featurelist.OfferPlanner:
		return b.team(o, config.PlannerQuestions, "", launcher.RolePlanner)
	case featurelist.OfferImprover:
		return b.team(o, "", config.ImproverOnceADay, launcher.RoleImprover)
	case featurelist.OfferHelper:
		v := b.helper()
		if v == "" {
			return refuse(noModel)
		}
		set(string(levels.RecoveryHelper), v)
	case featurelist.OfferFix:
		set(string(levels.RecoveryMode), string(recovery.ModeFix))
	case featurelist.OfferSecurity:
		if err := b.give(o); err != nil {
			return err
		}
		set(string(levels.Security), config.SecurityWeekly)
	case featurelist.OfferQA:
		addr := strings.TrimSpace(p.Address)
		switch {
		case addr == "" && full:
			return refuse(needAddress)
		case config.QAURLError(addr) != nil:
			return refuse(config.QAURLError(addr).Error())
		}
		if err := b.give(o); err != nil {
			return err
		}
		when := config.QADaily
		if strings.TrimSpace(b.f.Deploy) != "" {
			when = config.QAAfterDeploy
		}
		set(string(levels.QA), when)
		if addr != "" && addr != strings.TrimSpace(b.f.Deploy) {
			set(string(levels.QAURL), addr)
		}
	case featurelist.OfferDocs:
		return b.docs(o, p, full)
	case featurelist.OfferReleaseNotes:
		set("release_notes", "weekly")
		if strings.TrimSpace(b.cfg.ReleaseNotesPath) == "" {
			set("release_notes_path", config.DefaultReleaseNotesPath)
		}
	}
	return nil
}

// team adds the planner's or the improver's row through internal/team, as
// "Who works here" gives those roles: refused when no connected agent does
// role and none can be given it.
func (b *builder) team(o featurelist.Offer, planner, improver string, role launcher.Role) error {
	p, err := team.Give(b.cfg, b.state, planner, improver)
	if err != nil {
		return &RowError{Row: o.ID, Name: o.Name, Why: err.Error()}
	}
	does := slices.ContainsFunc(b.state, func(l launcher.Launcher) bool { return agentspage.Starts(l, role) })
	if !does && len(p.Launchers) == 0 {
		return &RowError{Row: o.ID, Name: o.Name, Why: needs(o.ID)}
	}
	for _, l := range p.Launchers {
		b.gave(o.ID, l)
	}
	b.cfg = p.Config
	b.looser = append(b.looser, p.Looser...)
	if planner != "" {
		b.changes = append(b.changes, Change{Row: o.ID, Key: string(levels.Planner), Value: planner})
	} else {
		b.changes = append(b.changes, Change{Row: o.ID, Key: string(levels.Improver), Value: improver})
	}
	return nil
}

// give gives row o's job to a connected agent, as its panel's "Turn on"
// does: none when one does it already, else the first that may take it.
func (b *builder) give(o featurelist.Offer) error {
	role, ok := jobRole(o.ID)
	if !ok || slices.ContainsFunc(b.state, func(l launcher.Launcher) bool { return agentspage.Starts(l, role) }) {
		return nil
	}
	may := agentspage.MayTake(b.state, b.f.Repo, role)
	if len(may) == 0 {
		return &RowError{Row: o.ID, Name: o.Name, Why: needs(o.ID)}
	}
	now := agentspage.Give(may[0], role)
	if now.Validate() != nil {
		return &RowError{Row: o.ID, Name: o.Name, Why: needs(o.ID)}
	}
	b.looser = append(b.looser, team.RoleLooser(may[0], role))
	b.gave(o.ID, now)
	return nil
}

// gave records that row gave connection l its new roles.
func (b *builder) gave(row string, l launcher.Launcher) {
	i := slices.IndexFunc(b.state, func(x launcher.Launcher) bool { return x.ID == l.ID })
	if i < 0 {
		return
	}
	if _, ok := b.was[l.ID]; !ok {
		b.was[l.ID] = b.state[i]
		b.order = append(b.order, l.ID)
	}
	b.state[i] = l
	b.rows[l.ID] = append(b.rows[l.ID], row)
}

// helper is the AI helper's value: the server's own model, else the
// workspace's own model key; "" when the server offers neither.
func (b *builder) helper() string {
	if slices.Contains(b.f.HelperChoices, string(recovery.HelperHosted)) {
		return string(recovery.HelperHosted)
	}
	for _, v := range b.f.HelperChoices {
		if strings.HasPrefix(v, string(recovery.HelperModel)+":") {
			return v
		}
	}
	return ""
}

// docs adds the docs writer's row: its folders, and the docs' own paths
// when none are set.
func (b *builder) docs(o featurelist.Offer, p Pick, full bool) error {
	var folders []string
	for _, d := range p.Folders {
		if d = strings.TrimSpace(d); d != "" && !slices.Contains(folders, d) {
			folders = append(folders, d)
		}
	}
	if len(folders) == 0 && !full {
		folders = []string{"src/"} // only to check the rest: the tick asks for them
	}
	if len(folders) == 0 {
		return &RowError{Row: o.ID, Name: o.Name, Why: needFolders}
	}
	c := b.cfg
	c.DocsTasks, c.Docs.Watch = "on", folders
	if len(c.Docs.Paths) == 0 {
		c.Docs.Paths = config.Default().Docs.Paths
	}
	if !c.DocsTasksOn() {
		return &RowError{Row: o.ID, Name: o.Name, Why: badFolders}
	}
	b.changes = append(b.changes, Change{Row: o.ID, Key: "docs_tasks", Value: "on"}, Change{Row: o.ID, Key: "docs.watch", Value: folders})
	if len(b.cfg.Docs.Paths) == 0 {
		b.changes = append(b.changes, Change{Row: o.ID, Key: "docs.paths", Value: c.Docs.Paths})
	}
	b.cfg = c
	return nil
}

// levels checks every change of a setting of internal/levels against the
// locks and "stricter" levels above the repository, and adds its "Looser:"
// lines. The planner's and the improver's lines come from internal/team.
// Levels Mergepace can't read refuse the save (fail closed).
func (b *builder) levels() error {
	eff, err := levels.Resolve(b.f.Chain, b.f.Server)
	if err != nil {
		return &RowError{Why: levelsUnread, locked: true}
	}
	after := b.f.Chain
	repo := levels.Level{Ref: levels.Ref{Kind: levels.Repo, Name: b.f.Repo}, Settings: map[levels.Setting]levels.Entry{}}
	if b.f.Chain.Repo != nil {
		repo.Ref = b.f.Chain.Repo.Ref
		for s, e := range b.f.Chain.Repo.Settings {
			repo.Settings[s] = e
		}
	}
	var sets []levels.Setting
	for _, c := range b.changes {
		s := levels.Setting(c.Key)
		if _, ok := levels.Lookup(s); !ok {
			continue
		}
		if why := lockedWhy(eff.Get(s), c.Value); why != "" {
			o := offerOf(c.Row)
			return &RowError{Row: c.Row, Name: o.Name, Why: why, locked: true}
		}
		e := repo.Settings[s]
		e.Value = c.Value
		repo.Settings[s] = e
		if s != levels.Planner && s != levels.Improver {
			sets = append(sets, s)
		}
	}
	after.Repo = &repo
	for _, s := range sets {
		lines, err := levels.SettingLooser(s, b.f.Chain, after, b.f.Server)
		if err != nil {
			return &RowError{Why: levelsUnread, locked: true}
		}
		b.looser = append(b.looser, lines...)
	}
	return nil
}

// lockedWhy says why a level above leaves value v of setting r out: it
// locks the setting, or allows only stricter and v is looser. "" when v
// may be saved here.
func lockedWhy(r levels.Resolved, v any) string {
	if r.LockedBy != nil {
		return lockName(*r.LockedBy) + " locked this, so it can't be changed here."
	}
	floors := slices.Clone(r.Floors)
	if r.FromLock == levels.Stricter {
		floors = append(floors, levels.Held{Level: r.From, Value: r.Value})
	}
	for _, h := range floors {
		if levels.LooserThan(r.Setting, h.Value, v) {
			return lockName(h.Level) + " allows only stricter values here, so it can't be turned on."
		}
	}
	return ""
}

// lockName names the level that locks, as the rules' own messages do.
func lockName(r levels.Ref) string {
	if r.Kind == levels.Server {
		return agentrules.LockName(agentrules.From{})
	}
	return agentrules.LockName(agentrules.From{Name: r.Name})
}

// plan is the plan put together: the jobs by connection, each with the
// roles it ends with, and the "Looser:" lines once each.
func (b *builder) plan() Plan {
	p := Plan{Changes: b.changes}
	for _, id := range b.order {
		i := slices.IndexFunc(b.state, func(l launcher.Launcher) bool { return l.ID == id })
		p.Jobs = append(p.Jobs, Job{Rows: b.rows[id], Was: b.was[id], Now: b.state[i]})
	}
	for _, l := range b.looser {
		if !slices.Contains(p.Looser, l) {
			p.Looser = append(p.Looser, l)
		}
	}
	return p
}
