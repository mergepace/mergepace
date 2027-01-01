package web

// "Add agents › CI" (#259; UI design "Setup in the fewest steps", section
// 4, and "Decided › Files on GitHub"): the launcher workflow file
// (internal/launcher/actions) and the .mergepace.yml line that turns the
// start event on, each opened on the code host's new-file page already
// filled in, with a Copy fallback, and the code host permission CI agents
// need, asked in the same step. Mergepace writes nothing: the person
// commits both through a pull request (planner's answer on #259,
// 2026-11-10, option A).

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/launcher/actions"
)

// startEventLines turn the start event on in a new .mergepace.yml.
const startEventLines = "launch:\n  start_event: true\n"

// workflowPathOf is where the launcher file named file goes.
func workflowPathOf(file string) string { return ".github/workflows/" + file }

// IsAny reports whether the choice is any command, where a person names
// the key secret.
func (v ciFileView) IsAny() bool { return v.Agent == agentAnyCommand }

// ShowKey reports whether the key field shows the name in use: for any
// command, and for an agent that runs any provider's models, whose key
// name follows from the model and may be changed.
func (v ciFileView) ShowKey() bool { return v.IsAny() || v.AnyModel }

// ciFileView is what "Add agents › CI" shows to an admin.
type ciFileView struct {
	// Agent, Command, Model and KeySecret are the choices, kept in the
	// form. KeyFrom is the model KeySecret was worked out from ("" when the
	// person named it), so a new model works it out again.
	Agent, Command, Model, KeySecret, KeyFrom string
	// AnyModel: the agent runs any provider's models (agent.AnyModel), so
	// it is asked for a model. ModelAgents names the agents that are, for
	// the model field's label, and ModelExample is one such model.
	AnyModel                  bool
	ModelAgents, ModelExample string
	// NoServer: this server has no https address, which the job's
	// identity token needs (MERGEPACE_PUBLIC_URL).
	NoServer bool
	// Err says what to change in the choices.
	Err string
	// File is the workflow file once made (the Copy fallback), and
	// FileLink opens it on the code host's new-file page ("" when the
	// default branch couldn't be read: Copy only).
	File, FileLink string
	// Allow asks for the code host permission CI agents need, AllowNote
	// says what to do about it ("" when nothing is missing).
	Allow     setupLink
	AllowNote string
	// CanPR: the installation may write workflow files, so the file's
	// button opens a pull request (#3025). Otherwise PRNote says to accept
	// the Workflows permission at PRLink ("" when it can't be asked for
	// here), and the pre-filled editor link stays.
	CanPR  bool
	PRNote string
	PRLink setupLink
	// LineOn: the default branch's .mergepace.yml already turns the start
	// event on. Otherwise LineAction is the button that opens the pull
	// request that does ("" when the default branch couldn't be read);
	// LineWhy says why it opened nothing the last time, and then LineLink
	// opens the change on the code host and LineCopy, when set, is the
	// lines to add by hand (the file exists).
	LineOn              bool
	LineAction, LineWhy string
	LineLink, LineCopy  string
	// Secrets opens the page where the two secrets are added; "" when the
	// code host has none to link to.
	Secrets setupLink
	// Next is the one step that gets the filled button: "allow", "line",
	// "make" or "file".
	Next string
	// FileName is the file's name in .github/workflows, which the launcher
	// is added with: Mergepace picks it (ciFileName), never asks for it.
	// Another names the repository's other CI agents, whose files and
	// connections stay as they are ("" for the first).
	FileName, Another string
	// Offer is what Mergepace does once both changes land for this file
	// (cioffer.go): "" (nothing offered yet, or offers can't be kept here:
	// the step says how to add the launcher by hand), "waiting" (it adds it
	// by itself) or "failed" (Setup shows "Add the connection"); OfferRoles
	// are the roles the saved offer adds, which the waiting line names.
	Offer      string
	OfferRoles []string
	// Others are the offers saved for the repository's other files, each
	// waiting for its own file to merge, or failed (#1623).
	Others []ciOfferLine
	// SetupLink is the repository's Setup tab, for a failed offer.
	SetupLink string
	// Roles and Tiers are the launchers "Open the file on GitHub" asks
	// for, from Add agents' choices; CanOffer is true when this server
	// keeps and checks offers and the default branch was read, so "Open
	// the file on GitHub" (which saves one) is shown once the file is made.
	Roles, Tiers []string
	CanOffer     bool
	// LinkRole and LinkTiers are what an Add link asked for (?role=…&tier=…),
	// kept through "Make the file" so the roles and tiers don't fall back
	// to the plan's.
	LinkRole  string
	LinkTiers []string
}

// GitHubTokenSecret is the secret with the token the agent pushes with.
func (ciFileView) GitHubTokenSecret() string { return actions.GitHubTokenSecret }

// next picks the step that gets the filled button: the first not done.
func (v *ciFileView) next() {
	switch {
	case v.Allow.Href != "":
		v.Next = "allow"
	case !v.LineOn && v.LineAction != "":
		v.Next = "line"
	case v.File == "":
		v.Next = "make"
	case v.FileLink != "":
		v.Next = "file"
	}
}

// ciFile fills a's CI part for an admin from the form's choices (q).
func (s *Server) ciFile(ctx context.Context, repo string, q url.Values, a *addAgentsData) {
	v := &ciFileView{Agent: q.Get("ci_agent"), Command: strings.TrimSpace(q.Get("ci_command")),
		Model: strings.TrimSpace(q.Get("ci_model")), KeySecret: strings.TrimSpace(q.Get("ci_key"))}
	a.CI = v
	if v.Agent == "" && len(a.CIAgents) > 0 {
		v.Agent = a.CIAgents[0].Value
	}
	v.ModelAgents, v.ModelExample = ciModelAgents(a.CIAgents)
	ciKey(v, strings.TrimSpace(q.Get("ci_key_from")))
	server := strings.TrimSpace(s.PublicURL)
	if !strings.HasPrefix(strings.ToLower(server), "https://") {
		v.NoServer = true
		return
	}
	defer v.next()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if l, ok := hostWeb(s.webBase()).PageLink(codehost.PageCISecrets, repo); ok {
		v.Secrets = setupLink{Text: l.Text + " ↗", Href: l.URL}
	}
	file := s.repoAlertsFor(ctx, repo, statusIssueFresh)
	v.CanOffer = s.ciOffers() != nil && file.Branch != ""
	offered := s.ciOfferState(ctx, repo, file.Head, file.StartEvent)
	name, used, nameErr := s.ciFileName(ctx, repo, strings.TrimSpace(q.Get("ci_file")), offered)
	v.FileName = name
	v.Another = strings.Join(used, ", ")
	for _, o := range offered {
		switch {
		case o.File != v.FileName:
			v.Others = append(v.Others, o)
		case o.Failed:
			v.Offer, v.OfferRoles = "failed", o.Roles
		default:
			v.Offer, v.OfferRoles = "waiting", o.Roles
		}
	}
	v.SetupLink = setupAt(repo)
	if a.Builder {
		v.Roles = append(v.Roles, string(launcher.RoleBuilder))
	}
	if a.Reviewer {
		v.Roles = append(v.Roles, string(launcher.RoleReviewer))
	}
	v.Tiers = a.Tiers
	if q.Has("ci_tier") { // Open the file sends the tiers the page had
		v.Tiers = ciTiers(q["ci_tier"])
	}
	if role := q.Get("role"); role == string(launcher.RoleBuilder) || role == string(launcher.RoleReviewer) {
		v.LinkRole = role
		for _, t := range q["tier"] {
			if slices.Contains(agentpkg.Tiers, t) && !slices.Contains(v.LinkTiers, t) {
				v.LinkTiers = append(v.LinkTiers, t)
			}
		}
	}

	// The permission, asked here rather than on Setup later.
	if host := s.codeHost(); host != nil {
		t := codehost.Plan(ctx, host, repo, codehost.CIAgents)
		switch {
		case len(t.Ask) > 0 && t.Link != "":
			v.Allow = setupLink{Text: t.Ask[0].Button + " ↗", Href: t.Link}
			v.AllowNote = "Mergepace needs one more permission on " + hostName + " to start your CI: " + t.Ask[0].Permission + ". Accept it there."
		case slices.Contains(t.Cannot, codehost.CIAgents):
			v.AllowNote = "Whoever runs this server must first give the Mergepace " + hostName + " App the Actions permission (read and write)."
		}
		// Optional: lets the file's button open the pull request.
		if w := codehost.Plan(ctx, host, repo, codehost.Workflows); w.Ready() {
			v.CanPR = s.changeHostOf() != nil && file.Branch != ""
		} else if len(w.Ask) > 0 && w.Link != "" {
			v.PRNote = "To open it for you, accept the Workflows permission."
			v.PRLink = setupLink{Text: w.Ask[0].Button + " ↗", Href: w.Link}
		}
	}

	// The settings line.
	if file.StartEvent {
		v.LineOn = true
	} else if file.Branch != "" {
		v.LineAction = settingsChangeAction(repo, "start-event", ciBack(repo))
		if v.LineWhy = settingsWhy(q, settingsChanges["start-event"]); v.LineWhy != "" {
			// It couldn't be opened: the copy steps.
			if file.Exists {
				v.LineLink, v.LineCopy = editLink(s.webBase(), repo, file.Branch, config.FileName), startEventLines
			} else {
				v.LineLink = newFileLink(s.webBase(), repo, file.Branch, config.FileName, startEventLines)
			}
		}
	} else {
		v.LineCopy = startEventLines
	}

	// The file, once the form was sent, and only with a name for it.
	if nameErr != "" {
		v.Err = nameErr
		return
	}
	if !q.Has("ci_agent") {
		return
	}
	agentName := v.Agent
	if agentName == agentAnyCommand {
		agentName = v.Command
	} else if _, ok := agentpkg.For(agentName); !ok {
		v.Err = "Pick an agent from the list."
		return
	} else if why := agentStopped(ctx, s, agentName); why != "" {
		v.Err = "Pick another agent: " + why + "."
		return
	}
	if v.AnyModel && v.Model == "" {
		v.Err = "Say which model the agent runs, such as " + v.ModelExample + "."
		return
	}
	if v.AnyModel && v.KeySecret == "" {
		v.Err = "Name the secret with your model provider's API key, as the provider's docs name it (capital letters, digits and _)."
		return
	}
	b, err := actions.Workflow(actions.Options{Server: server, Agent: agentName, KeySecret: v.KeySecret, Model: v.Model, Tiers: v.Tiers, File: v.FileName})
	if err != nil {
		v.Err = err.Error()
		return
	}
	v.File = string(b)
	if file.Branch != "" {
		v.FileLink = newFileLink(s.webBase(), repo, file.Branch, workflowPathOf(v.FileName), v.File)
	}
}

// ciKey sets v's key secret for its agent. An agent that runs any
// provider's models takes the name typed, unless it is empty or still the
// one worked out from the model before (from): then it is worked out from
// v's model, and may be changed. Any other adapter that names its key
// gets that, whatever was typed; any command keeps the name typed.
func ciKey(v *ciFileView, from string) {
	ad, ok := agentpkg.For(v.Agent)
	if !ok {
		return
	}
	if m, isAny := agentpkg.AnyModelOf(ad); isAny {
		v.AnyModel = true
		if v.KeySecret == "" || v.KeySecret == m.ModelKeyEnv(from) {
			v.KeySecret = m.ModelKeyEnv(v.Model)
		}
		if v.KeySecret != "" && v.KeySecret == m.ModelKeyEnv(v.Model) {
			v.KeyFrom = v.Model
		}
		return
	}
	v.Model = "" // asked of no other agent
	if k := ad.Setup().KeyEnv; k != "" {
		v.KeySecret = k // the adapter says; nothing to ask
	}
}

// ciModelAgents are the titles of the agents among choices that run any
// provider's models, joined for the model field's label, and an example
// model of the first.
func ciModelAgents(choices []agentChoice) (titles, example string) {
	var names []string
	for _, c := range choices {
		ad, ok := agentpkg.For(c.Value)
		if !ok {
			continue
		}
		if m, isAny := agentpkg.AnyModelOf(ad); isAny {
			names = append(names, c.Title)
			if example == "" {
				example = m.ModelExample()
			}
		}
	}
	return strings.Join(names, " or "), example
}

// ciWorkflowChange is the pull request that adds the launcher's workflow
// file, named name (#3025). The file holds no secret; the two secrets stay
// manual. Each file has its own change, so a second file's pull request
// never replaces the first's (#1623).
func ciWorkflowChange(file, name string) repoChange {
	change := "ci-workflow"
	if n, ok := actions.FileNumber(name); ok && n > 1 {
		change += "-" + strconv.Itoa(n)
	}
	path := workflowPathOf(name)
	return repoChange{
		Name:  change,
		Title: "Add Mergepace's workflow to start agents in CI",
		Body: "This adds `" + path + "`, which starts your agents in CI when Mergepace has work for them. " +
			"It holds no secret: add the agent's key and the GitHub token as repository secrets, as the Agents page says. " +
			"\n\n**Next:** add those two secrets, then merge this. Mergepace never merges this pull request itself.\n",
		Files: []changeFile{{Path: path, Edit: fileContent(file)}},
	}
}

// ciFileName picks the name of the file "In my CI" makes for repo: asked
// (the name the form had, one of actions.FileNameN's) while no connection
// runs it, so making the file again keeps its name and replaces its own
// offer; otherwise the first name no connection runs and no saved offer
// (offered) waits for. used are the files the repository's CI connections
// run. problem says what to do when no name can be picked; a list of
// connections that can't be read picks none (fail closed: the new file
// would replace one in use).
func (s *Server) ciFileName(ctx context.Context, repo, asked string, offered []ciOfferLine) (name string, used []string, problem string) {
	running := map[string]bool{}
	if s.Launch.Store != nil {
		list, err := s.Launch.Store.RepoLaunchers(ctx, repo)
		if err != nil {
			s.Log.Warn("ci launcher: reading the connections", "repo", repo, "err", err)
			return "", nil, "Mergepace couldn't read this repository's connections, so it can't name the new file. Try again in a minute."
		}
		for _, l := range list {
			if l.Kind == launcher.KindStartEvent && !running[l.URL] {
				running[l.URL] = true
				used = append(used, l.URL)
			}
		}
	}
	slices.Sort(used)
	if _, ok := actions.FileNumber(asked); ok && !running[asked] {
		return asked, used, ""
	}
	for n := 1; n <= actions.MaxFiles; n++ {
		f := actions.FileNameN(n)
		if !running[f] && !slices.ContainsFunc(offered, func(o ciOfferLine) bool { return o.File == f }) {
			return f, used, ""
		}
	}
	return "", used, "This repository already has " + strconv.Itoa(actions.MaxFiles) + " workflow files from Mergepace: remove a connection you no longer use on Agents first."
}

// ciWorkflowNoWrite is said when GitHub refuses the workflow file.
const ciWorkflowNoWrite = "GitHub didn't let Mergepace write the workflow file. Accept the Workflows permission on GitHub, or open the file there by hand."

// ciBack is the page a failed press comes back to: Add agents › CI as the
// person has it open.
func ciBack(repo string) string {
	return repoPath(repo) + "/agents?where=" + url.QueryEscape(whereCI)
}
