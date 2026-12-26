package web

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/githubhost"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// setupRows gathers the rows by section. The mockup's links and buttons are
// added by row, the buttons only for what can allows; a row in putOff
// leaves the list while it is a problem. Optional rows don't count in the
// progress: nothing waits for them.
func setupRows(web, repo, ciDocs string, rows []setupcheck.Row, can setupCan, putOff []string) (d setupData) {
	pages := hostWeb(web)
	var unknown []setupRow
	// last is the agents-take-tasks card while it is to do: Setup's last
	// card, after the steps still being read.
	var last *setupRow
	for _, r := range rows {
		sr := setupRow{Row: r}
		if planBlocked(r) {
			// A paid plan isn't a step anyone can do here: an info line
			// under Done, with a plain link to the plan page (#2930).
			// An earlier "Not now" no longer matters: it shows the same.
			// Say why, in the plan note's words: the row's own text says the
			// check is required and merges are blocked, which isn't so.
			r.State = setupcheck.Done
			if r.NoteTitle != "" {
				r.Title = r.NoteTitle
				r.Detail = r.NoteDetail
			}
			r.NoteTitle, r.NoteDetail = "", ""
			sr.Row = r
			sr.Plan = true
			if len(can.Billing) > 0 {
				sr.Link, sr.Href = can.Billing[0].Text+" ↗", can.Billing[0].URL
			}
			d.Done = append(d.Done, sr)
			continue
		}
		switch r.Key {
		case setupcheck.KeyInstalled:
			if l, ok := installOr(pages, repo, can.Install); ok {
				sr.Link, sr.Href = "App settings ↗", l.URL
			}
			if r.State == setupcheck.Done {
				// Trust design §5: after uninstalling, Mergepace can't
				// clean up after itself, so Setup warns first.
				sr.Detail = strings.TrimSpace(sr.Detail + " " + uninstallWarning)
			}
		case setupcheck.KeyAlerts:
			if l, ok := pages.PageLink(codehost.PageAlerts, repo); ok {
				sr.Link, sr.Href = l.Text+" ↗", l.URL
			}
			if !can.Alerts {
				sr.Detail, sr.Count = alertsDetailWithoutCount(r), 0
			}
		case setupcheck.KeyReferences:
			sr.Detail = referencesWords(r)
		case setupcheck.KeyRepoFiles:
			sr.Detail, sr.Clean = can.RepoFiles.text(r)
			sr.Detail = repoFilesWords(sr.Detail, can.RepoTask)
		case setupcheck.KeyOutbound:
			// No button, and the page shows a note only beside one: the
			// row's text starts with what gets looser instead.
			sr.Detail, sr.NoteDetail = strings.TrimSpace(r.NoteDetail+" "+r.Detail), ""
		case setupcheck.KeyDeployWorkflow:
			// One next action: the settings file's page, where deploy.workflow
			// is explained (no link when the docs link isn't set).
			if ciDocs != "" {
				sr.Link, sr.Href = "Settings file guide ↗", strings.TrimSuffix(ciDocs, "ci.md")+"guide/reference/settings-file.md#deploy"
			}
		case setupcheck.KeyProxy:
			// One next action: the hosting guide, beside the setting's name.
			if ciDocs != "" {
				sr.Link, sr.Href = "Hosting guide ↗", strings.TrimSuffix(ciDocs, "ci.md")+"hosting.md"
			}
		case setupcheck.KeyTests:
			if r.State != setupcheck.Done && ciDocs != "" {
				sr.Link, sr.Href = "Show me how ↗", ciDocs
			}
		case keyAgentsTakeTasks:
			takeTasksCard(repo, &sr, can)
			switch r.State {
			case setupcheck.Problem:
				last = &sr
				d.Problems++
			case setupcheck.Done:
				d.Done = append(d.Done, sr)
			}
			continue
		}
		if r.State == setupcheck.Optional {
			sr.Links = cardActions(web, repo, ciDocs, r, can)
		}
		if r.State == setupcheck.Problem {
			if more := setupcheck.AdminDetail(r); more != "" && can.Admin {
				sr.Detail += " " + more
			}
			sr.Links = cardActions(web, repo, ciDocs, r, can)
			if r.Key == setupcheck.KeyTaskLabel && labelMissing(r) {
				labelWords(&sr, can.Labels)
			}
			if r.Key == setupcheck.KeyTests && r.Problem == "no_tests" && can.Starter.Note != "" {
				sr.NoteDetail = can.Starter.Note
			}
		}
		if r.Key == setupcheck.KeyStatusIssue && can.StatusIssue != nil {
			if r.State == setupcheck.Done {
				sr.Link, sr.Href = can.StatusIssue.doneLink()
			} else {
				sr.Links, sr.Copy, sr.NoteDetail = can.StatusIssue.links(r)
			}
		}
		if r.Key == setupcheck.KeyRequired {
			sr.Undo = r.State == setupcheck.Done && can.Require
			sr.Manual = r.State == setupcheck.Problem && (r.Problem == string(setupcheck.RequireReady) || r.Problem == string(setupcheck.RequirePermission))
		}
		switch r.State {
		case setupcheck.Problem:
			d.Todo = append(d.Todo, sr)
			d.Problems++
		case setupcheck.Unknown:
			unknown = append(unknown, sr)
		case setupcheck.Done:
			d.Done = append(d.Done, sr)
		case setupcheck.Optional:
			d.Optional = append(d.Optional, sr)
		}
	}
	// Optional rows (alerts, docs_watch, admin_bypass) aren't counted in
	// "x of N done": they're choices, not steps, so leaving them as they
	// are never shows setup as unfinished.
	d.Total = len(rows) - len(d.Optional)
	d.Todo = append(d.Todo, unknown...)
	if last != nil {
		d.Todo = append(d.Todo, *last)
	}
	// One filled button, on the first row to do.
	for i := range d.Todo {
		if len(d.Todo[i].Links) > 0 {
			d.Todo[i].Links[0].Primary = true
			break
		}
	}
	// Nothing to do: the one filled button moves to Optional, on the status
	// issue's first button ("Turn it on ↗") when it has one, else on the
	// first optional row. A button that makes merging looser (it carries a
	// "Looser:" line) is never the filled one.
	if len(d.Todo) == 0 {
		fill := -1
		for i := range d.Optional {
			if len(d.Optional[i].Links) == 0 || d.Optional[i].Links[0].Confirm != "" {
				continue
			}
			if d.Optional[i].Key == setupcheck.KeyStatusIssue {
				fill = i
				break
			}
			if fill < 0 {
				fill = i
			}
		}
		if fill >= 0 {
			d.Optional[fill].Links[0].Primary = true
		}
	}
	// The headline counts what the Setup tab, Overview and Your
	// repositories count (setupLeft): steps still being read aren't steps
	// yet, so they never make the number (#2921).
	d.Left = setupLeft(rows, putOff)
	switch n := d.Left; {
	case n == 0 && len(d.Todo) > 0:
		d.Headline = "Still checking this repository"
	case n == 0 && d.PutOff:
		d.Headline = "All set, with one step put off"
	case n == 0:
		d.Headline = "All set"
	case n == 1:
		d.Headline = "One thing left"
	default:
		d.Headline = plainCount(n) + " things left"
	}
	d.Progress = fmt.Sprintf("%d of %d done", len(d.Done), d.Total)
	return d
}

// defaultDocsBase is where links to docs outside the guide lead when
// MERGEPACE_DOCS_URL isn't set: nowhere (#1881). The project's docs on
// GitHub are private for the beta, so such links are left out rather than
// sent to a page people can't open.
const defaultDocsBase = ""

// ciDocsURL is the link of the CI page of the docs: under DocsBase (a
// fork's or a self-hosted copy of the docs; MERGEPACE_DOCS_URL), or ""
// when it isn't set (no link).
func (s *Server) ciDocsURL() string {
	base := s.docsOutside()
	if base == "" {
		return ""
	}
	return base + "/ci.md"
}

// cardLinks are the links of a problem row's card, without its buttons.
func cardLinks(web, repo, ciDocs string, r setupcheck.Row) []setupLink {
	return cardActions(web, repo, ciDocs, r, setupCan{})
}

// cardActions are the links and buttons of a problem row's card, in the
// mockup's order. Buttons are left out when can doesn't allow them.
func cardActions(web, repo, ciDocs string, r setupcheck.Row, can setupCan) []setupLink {
	pages := hostWeb(web)
	link := func(text, href string) setupLink { return setupLink{Text: text, Href: href} }
	var out []setupLink
	add := func(l ...setupLink) { out = append(out, l...) }
	// page adds the link to the code host's page p, in the host's words
	// (or text, when given); a host without that page adds none.
	page := func(p codehost.Page, text string) {
		if l, ok := pages.PageLink(p, repo); ok {
			if text == "" {
				text = l.Text
			}
			add(link(text+" ↗", l.URL))
		}
	}
	// install adds the link to where the install's permissions are
	// accepted (installOr), in the host's words or text.
	install := func(text string) {
		if l, ok := installOr(pages, repo, can.Install); ok {
			add(link(cmp.Or(text, l.Text)+" ↗", l.URL))
		}
	}
	button := func(ok bool, text, action string) {
		if ok {
			add(setupLink{Text: text, Action: "/r/" + repo + "/setup/" + action})
		}
	}
	switch r.Key {
	case setupcheck.KeyPendingLinks:
		// One next action: install the app on the account (#5630).
		if can.AppInstall != "" {
			add(link("Install on "+hostName+" ↗", can.AppInstall))
		}
	case setupcheck.KeyTemplateTask, setupcheck.KeyTemplateQuestion:
		// One next action: the first template it names, in the code
		// host's editor (#1753).
		if r.File != "" && r.Branch != "" {
			add(link("Edit the template ↗", editLink(web, repo, r.Branch, r.File)))
		}
	case setupcheck.KeyRequired:
		switch r.Problem {
		case string(setupcheck.RequirePlan):
			// No card: setupRows shows it as an info line under Done.
		case string(setupcheck.RequirePermission):
			install("")
			button(can.Edit, "I accepted it, check again", setupCheck)
		case string(setupcheck.RequireChecksRefused):
			install("")
		case string(setupcheck.RequireOtherApp):
			page(codehost.PageRules, "")
		case string(setupcheck.RequireUnpinned), string(setupcheck.RequireReady):
			// Both press the same button, so both offer the same bypass
			// choice (off, with its "Looser:" line).
			text := "Require it"
			if r.Problem == string(setupcheck.RequireUnpinned) {
				text = "Fix it"
			}
			button(can.Require, text, setupRequire)
			if len(out) > 0 {
				out[len(out)-1].Bypass = setupcheck.AdminBypassLooser()
			}
		}
	case setupcheck.KeyAdminBypass:
		button(can.Require, "Add an admin bypass", setupBypass)
		if len(out) > 0 {
			out[len(out)-1].Confirm = setupcheck.AdminBypassLooser()
		}
	case setupcheck.KeyPostCheck:
		install("")
		button(can.Edit, "I accepted it, check again", setupCheckPost)
		if r.Problem == "checks_permission_removed" {
			button(can.Require, "Undo the requirement", setupUnrequire)
		}
	case setupcheck.KeyTests:
		if r.Problem == "no_tests" && can.Starter.Button {
			// The one next action: Mergepace opens it (#3921).
			button(true, starterButton, setupStarterTests)
		} else if r.Problem == "no_tests" && can.Starter.Hand.Href != "" {
			// Without the Workflows permission: the file, filled in, in
			// the host's editor, and how to have Mergepace do it.
			add(can.Starter.Hand)
			if can.Starter.Accept.Href != "" {
				add(can.Starter.Accept)
			}
		} else if ciDocs != "" {
			add(link("Show me how ↗", ciDocs))
		}
		if r.NoTestsWaiting > 0 {
			// The same next action as the waiting pull requests (#3920).
			add(setupLink{Text: setupcheck.NoTestsLinkText, Href: noTestsRulesLink(repo)})
		}
	case setupcheck.KeyMergeQueue:
		// The one next action for Mergepace's check: the install's
		// settings page (set only for whoever runs the server).
		if r.Problem == setupcheck.ProblemMergeQueueMissing && can.OwnCheck.URL != "" {
			add(link(can.OwnCheck.Text+" ↗", can.OwnCheck.URL))
		}
	case setupcheck.KeyEvents:
		// The App owner's pages: of no use to anyone else.
		if can.Admin {
			page(codehost.PageEvents, "")
		}
	case setupcheck.KeyTaskLabel:
		switch {
		case !labelMissing(r):
		case can.Labels.asking():
			// One trip: the host's page to accept the permission, then
			// "Create the label" (not filled) for when the person comes
			// back. Pressing it reads the permissions fresh, so a cached
			// read never leaves them without it.
			if can.Edit {
				add(link(can.Labels.Trip.Ask[0].Button+" ↗", can.Labels.Trip.Link))
			}
			button(can.Edit, "Create the label", setupLabel)
		case can.Labels.cannot():
			// Mergepace can't be allowed to here: the words say how by hand.
		default:
			button(can.Edit, "Create the label", setupLabel)
		}
		page(codehost.PageIssues, "")
	case setupcheck.KeyRepoFiles:
		add(repoFilesLinks(repo, can.RepoTask, can.Edit)...)
	case setupcheck.KeyRules:
		if can.Rules != nil {
			add(can.Rules.Links...)
		}
	case setupcheck.KeyReferences:
		add(referencesLinks(r, can.Edit)...)
	case setupcheck.KeyAgent:
		add(link("Add an agent", "/r/"+repo+"/agents?add#add"))
	case keyAgentPlan:
		add(link("Add agents", "/r/"+repo+"/agents?add#add"))
	case keyReviewerAccount:
		add(setupLink{Text: "Pick an account", Href: setupPickAccountHref(repo), Primary: true})
	case keyReviewerNoKey:
		if can.RunsAs {
			// Its handler answers the whole page, so it reloads as before.
			add(setupLink{Text: "Use my account for the reviewer launchers", Action: "/r/" + repo + "/setup/" + setupRunsAsMe, Reload: true})
		}
		add(link("Open Team", "/r/"+repo+"/agents?open=keys"))
	case keyPlannerAgent:
		add(link("Add a routine or webhook", "/r/"+repo+"/agents#planner-agent"))
	case keyPlannerSuggest:
		add(link("Open the planner setting", "/r/"+repo+"/agents?open=planner"))
	case setupcheck.KeyReviewers:
		add(link("Open Team", reviewersFixHref(repo)))
		add(link("Open the reviewer count on Rules", "/r/"+repo+"/rules/merge#merge-choices"))
	case keyCILauncher:
		if r.Problem == ciProblemExpired {
			add(link("Open the file again", "/r/"+repo+"/agents?where="+whereCI+"#ci-steps"))
		} else {
			button(can.Edit, "Add the launcher", setupAddLauncher)
		}
		if can.Edit {
			add(setupLink{Text: "Don't add it", Action: "/r/" + repo + "/setup/" + setupDropLauncher,
				Ask: "Don't add the CI launcher? Mergepace forgets it; you can make the file again on Agents, In my CI."})
		}
	case setupcheck.KeyDroppedStatus:
		// One next action, for an admin: the Rules fold with the pair
		// filled in; its Add asks "Looser:" before saving anything.
		if can.Edit {
			add(setupLink{Text: "Review it", Href: droppedStatusHref(repo, r), Primary: true})
		}
	case setupcheck.KeyRerun:
		// One next action: where the install's permissions are accepted.
		install("")
	case setupcheck.KeyInstalled:
		install("App settings")
	}
	return out
}

// labelMissing says whether the task label row's card is the one where the
// label doesn't exist yet (its detail offers to create it), rather than the
// one where only the issues lack it or whether it exists isn't known.
func labelMissing(r setupcheck.Row) bool {
	if r.State != setupcheck.Problem || r.Problem != setupcheck.ProblemNoTaskLabel {
		return false
	}
	return !savedBeforeNames(r) || strings.Contains(r.Detail, "Mergepace can create the label")
}

// labelThere says whether the task label row shows the label there: its
// row is done (issues have it), or only the issues lack it. A row that
// couldn't be read, or whose label isn't known, never shows it there.
func labelThere(r setupcheck.Row) bool {
	if r.State == setupcheck.Done {
		return true
	}
	if r.State != setupcheck.Problem {
		return false
	}
	return r.Problem == setupcheck.ProblemNoLabelledIssues ||
		(r.Problem == setupcheck.ProblemNoTaskLabel && savedBeforeNames(r) && !labelMissing(r))
}

// savedBeforeNames says whether the task label row r was saved before each
// of its cases had its own Problem name (#2367): those rows name no label,
// and "no_task_label" was also the card where only the issues lack the
// label, told apart by its detail. They are read so until the next check
// saves the row again (within 15 minutes); the Rules page's Labels row,
// which compares the label checked, counts them as not known.
func savedBeforeNames(r setupcheck.Row) bool {
	return r.Label == ""
}

// labelWords fits the task label card's words to what creating the label
// still needs (l): the permission to accept first, or how to do it by hand
// when Mergepace can't be allowed to.
func labelWords(sr *setupRow, l *labelAsk) {
	byHand := "On GitHub, open Issues, then Labels, then New label, and name it " + l.labelName() + "."
	switch {
	case l.asking():
		sr.NoteDetail = "Creating it needs one more permission on GitHub: " + l.Trip.Ask[0].Permission +
			". Accept it there, then come back and press Create the label. Without it: " + strings.ToLower(byHand[:1]) + byHand[1:]
	case l.cannot():
		sr.Detail = "Agents take open issues labelled " + l.labelName() + ", and none have it yet. " +
			"Create the label, then add it to the issues agents may work on."
		sr.NoteDetail = byHand
	}
}

func (l *labelAsk) labelName() string {
	if l == nil || strings.TrimSpace(l.Label) == "" {
		return "agent-ready"
	}
	return l.Label
}

// codeHost is the code host's adapter for optional permissions; nil
// without the GitHub App.
func (s *Server) codeHost() codehost.Permissions {
	if s.App == nil {
		return nil
	}
	return githubhost.Host{App: s.App}
}

// hostWeb is the code host's own pages at web (its web address,
// s.webBase()), for links. GitHub is the only code host adapter today:
// here and codeHost are where another one plugs in.
func hostWeb(web string) githubhost.Web { return githubhost.Web(web) }

// installPage is where a person accepts the install's permissions for
// repo, in the host's words: the install's own page when the code host
// gave it (codehost.Access.URL; on GitHub, for an organization's
// repository, it is on the organization's installations, where only that
// organization's owners can accept), else the host's list of installations
// (codehost.PageInstall). The install is read as every permission check
// reads it (cached a few minutes), never on a timer; empty when there is
// no code host to link to.
func (s *Server) installPage(ctx context.Context, repo string) codehost.Link {
	l, ok := hostWeb(s.webBase()).PageLink(codehost.PageInstall, repo)
	if !ok {
		return codehost.Link{}
	}
	if h := s.codeHost(); h != nil {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if acc, err := h.Access(ctx, repo); err == nil && acc.URL != "" {
			l.URL = acc.URL
		}
	}
	return l
}

// installOr is install (installPage) when it is known, else pages' list of
// installations: every link to where the install's permissions are
// accepted goes through it.
func installOr(pages githubhost.Web, repo string, install codehost.Link) (codehost.Link, bool) {
	if install.URL != "" {
		return install, true
	}
	return pages.PageLink(codehost.PageInstall, repo)
}

// billing is where the plan of repo's owner is changed on the code host.
// Without the GitHub App there is no adapter to ask, and links go to
// defaultWebBase, as every other link then does. An adapter that doesn't
// know its address links there too, never to a relative address.
func (s *Server) billing(repo string) []codehost.Link {
	owner, _, _ := strings.Cut(repo, "/")
	if h := s.codeHost(); h != nil {
		return codehost.Billing(h, owner)
	}
	return hostWeb(defaultWebBase).Billing(owner)
}

// labelAskFor reads what creating repo's task label still needs from the
// code host, only when rows show the label missing and the person may
// create it (a link nobody can use isn't shown). nil: not read.
func (s *Server) labelAskFor(ctx context.Context, repo string, rows []setupcheck.Row, canEdit bool) *labelAsk {
	host := s.codeHost()
	if !canEdit || host == nil || !slices.ContainsFunc(rows, func(r setupcheck.Row) bool { return r.Key == setupcheck.KeyTaskLabel && labelMissing(r) }) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	label, err := s.taskLabel(ctx, repo)
	if err != nil {
		return nil // which label is the repository's isn't known yet
	}
	return &labelAsk{Trip: codehost.Plan(ctx, host, repo, codehost.Labels), Label: label}
}

func plainCount(n int) string {
	words := []string{"Zero", "One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight", "Nine"}
	if n < len(words) {
		return words[n]
	}
	return strconv.Itoa(n)
}
