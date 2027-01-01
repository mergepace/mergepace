package featurelist

// The workspace's pages, the page about you, and the operator's.

// ws are workspace actions, by their address after the workspace.
func ws(paths ...string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = "POST /w/{owner}/" + p
	}
	return out
}

func post(paths ...string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = "POST " + p
	}
	return out
}

var placeFeatures = []Feature{
	{ID: "w1", Name: "A repository", Line: "Who works on it, and what needs you there.", Page: Home, Section: "Repositories", Each: true,
		Words: w("repository open")},
	{ID: "group", Name: "Group repositories", Line: "For things your team follows together. Groups hold no settings.", Page: Home, Section: "Repositories",
		Words: w("project projects make group folder organise organize client category collection"), Routes: ws("projects", "p/{project}/rules", "p/{project}/people")},
	{ID: "several", Name: "Set up several", Line: "Turn on saved work or token counts in many repositories at once.", Page: Home, Section: "Repositories",
		Words: w("several many multiple all bulk every repository repositories at once turn on saved work token counts usage setup together"), Routes: ws("several")},
	{ID: "newws", Name: "New workspace", Line: "For another team. You name it, then say where its code is.", Page: Home, Section: "Repositories",
		Words: w("workspace new organization team create company client separate another"), Needs: "The code account you pick must be yours."},

	{ID: "d3", Name: "Who does what", Line: "Which agents a new repository starts with.", Page: Defaults, Section: "Agents",
		Words: w("default roles standard new repository"), Holds: []string{"planner", "security", "qa", "sorter", "improver", "helper", "z_prompt"}},
	{ID: "d4", Name: "How much", Line: "How many agents, when, and for how many tokens.", Page: Defaults, Section: "Agents",
		Words: w("default size budget shared"), Holds: []string{"atonce", "reviewers", "perfolder", "hours", "budget", "limits"}},
	{ID: "d5", Name: "House rules for everyone", Line: "Every repository gets them.", Page: WorkspaceKnowledge, Section: "For everyone",
		Words: w("default house rules shared company wide everywhere"), Holds: []string{"addrule", "docs2", "r2", "files", "code"}},
	{ID: "d6", Name: "Documents", Line: "Connect Confluence, Notion, Google Docs or SharePoint once.", Page: WorkspaceKnowledge, Section: "For everyone",
		Words: w("connect confluence notion google sharepoint documents")},
	{ID: "wsdec", Name: "Decisions for everyone", Line: "Settled once, and every repository's agents read it.", Page: WorkspaceKnowledge, Section: "For everyone",
		Words: w("decision decisions decided settled agreed answer everyone workspace"), Routes: ws("decisions", "decisions/strike")},
	{ID: "defaults", Name: "How careful", Line: "What a repository starts with, and if it may change it.", Page: Defaults, Section: "Merging",
		Words:  w("workspace defaults rules for a workspace all repositories lock same settings every repo setup one copy standard template everywhere company wide"),
		Routes: ws("rules"), Holds: []string{"level", "who", "risky", "approval", "speed"}},
	{ID: "d2", Name: "When something goes wrong", Line: "When main breaks, tests fail at random, or work is stuck.", Page: Defaults, Section: "Merging",
		Words: w("default stuck broken"), Holds: []string{"broken", "flaky", "stuck"}},
	{ID: "d7", Name: "For engineers", Line: "Branch names, agent branches, and the test statuses you trust.", Page: Defaults, Section: "Merging",
		Words: w("default branch names statuses"), Holds: []string{"z_det", "z_bn", "z_bt", "z_ts"}},

	{ID: "p2", Name: "What a person may do", Line: "Their role, where it comes from, and Remove.", Page: People, Section: "People", Each: true,
		Words: w("change role remove person member owner who permission permissions rights access allowed promote"), Cost: "Taking work, pausing agents, merging and loosening a rule always need access on {host}."},
	{ID: "people", Name: "Invite someone", Line: "By email, or with a link that works once.", Page: People, Section: "People",
		Words:  w("people invite role member admin viewer team person add give someone leaves remove coworker colleague teammate access user users employee share join joined onboard hire freelancer"),
		Routes: ws("people"), Cost: "Taking work, pausing agents, merging and loosening a rule always need access on {host}."},
	{ID: "sso", Name: "Sign in with your company", Line: "Everyone signs in with your own system.", Page: People, Section: "Company",
		Words: w("company sign-in sso saml okta single sign-on google microsoft azure login work"), About: "Not on every plan."},

	{ID: "ws1", Name: "Name and address", Line: "What it is called, and where its pages are.", Page: Workspace, Section: "This workspace",
		Words: w("rename name address slug workspace title url link change company"), Routes: ws("name")},
	{ID: "ws2", Name: "Connected accounts", Line: "Where its code is. Repositories come in by themselves.", Page: Workspace, Section: "This workspace",
		Words: w("connect {host} {trackers} account repositories add disconnect move code repository repo import organisation organization link"), Routes: ws("settings")},
	{ID: "plan", Name: "Plan", Line: "What your plan holds, and what happens above it.", Page: Workspace, Section: "This workspace",
		Words: w("plan price billing upgrade invoice subscription cancel cost card pay downgrade free trial payment receipt credit tier money")},
	{ID: "ws4", Name: "Download the change log", Line: "Changes made here in the last 400 days: who, what and when.", Page: Workspace, Section: "This workspace",
		Words: w("export audit log data download history backup csv excel report records compliance")},
	{ID: "improve", Name: "Help improve Mergepace", Line: "Counts where it gets in your way, never your code.", Page: Workspace, Section: "This workspace",
		Words: w("improve count counts statistics data collected privacy tracking")},
	{ID: "ws5", Name: "Delete this workspace", Line: "Asks first, and lists what goes.", Page: Workspace, Section: "This workspace",
		Words: w("delete workspace remove close erase"), Routes: ws("delete"), Final: true, Confirm: "workspace",
		About: "Its rules, roles, numbers and connections go. Your code stays where it is."},

	{ID: "told", Name: "What reaches you", Line: "An email when something needs you, once a day, or never.", Page: Settings, Section: "You",
		Words:  w("notifications notify phone push email {host} issue digest alert alerts slack message send told get something needs teams notification mail emails mobile text messages ping mute silence unsubscribe reminder"),
		Keys:   []string{"alerts"},
		Routes: append(post("/notifications/email", "/notifications/email/confirm", "/notifications/keep", "/notifications/read"), r("digest/settings")...)},
	{ID: "signin", Name: "How you sign in", Line: "Your sign-ins, and each browser and app that is signed in.", Page: Settings, Section: "You",
		Words: w("account sign in out everywhere devices password session link {trackers} log out laptop phone computer login logout logged username browser security two-factor stolen"), Final: true,
		Routes: post("/account/link", "/account/link/company", "/account/link/{provider}", "/account/link/host/{host}", "/account/sign-out-browser", "/account/sign-out-everywhere", "/account/unlink")},
	{ID: "delme", Name: "Delete your account", Line: "Asks first, and lists what goes.", Page: Settings, Section: "You",
		Words: w("delete my account close erase remove gdpr privacy personal"), Routes: post("/account/delete"), Final: true, Confirm: "account",
		About: "Your sign-ins, keys and connections go. If you're a workspace's only owner, give someone else the Owner role first."},
	{ID: "setup", Name: "Setup", Line: "What is done, and what is left.", Page: Repository, Section: ThisRepository,
		Words: w("setup set up checklist install {host} app steps missing files getting started start begin configure onboarding new first wizard ready"), Routes: r("setup/{action}", "setup-suggest")},
	{ID: "changes", Name: "What changed here", Line: "Settings, rules, documents and decisions: who changed them, and Undo.", Page: Repository, Section: ThisRepository,
		Words: w("recent changes history restore who changed see undo change setting audit put back yesterday previous last thing log when turned switched settings activity edited revert"), Routes: r("rules/undo")},
	{ID: "data", Name: "Download its data", Line: "The Report's numbers, as one JSON file.", Page: Repository, Section: ThisRepository,
		Words: w("export download data json keeps kept stored backup csv copy")},
	{ID: "leave", Name: "Stop using Mergepace here", Line: "Lists what stops, and what it leaves behind.", Page: Repository, Section: ThisRepository,
		Words: w("stop using uninstall remove {host} app delete leave data mergepace here quit disconnect cancel end turn off"), Routes: r("stop"), Final: true,
		About: "Agents stop. The check on {host} goes, so people can merge as before."},
	{ID: "down", Name: "When Mergepace is down", Line: "How to merge by hand meanwhile.", Page: Settings, Section: "Help",
		Words: w("down outage broken by hand merge offline what to do help unavailable crashed working status"),
		About: "An admin switches the rule off on {host}, merges, and switches it on again."},
	{ID: "help", Name: "Help and what is new", Line: "Guides, what changed, and Report a problem.", Page: Settings, Section: "Help",
		Words: w("docs guides support report problem bug contact new concepts words troubleshooting reference in detail getting started without writing code command line agent tools api question chat email human how tutorial learn manual news")},

	{ID: "o1", Name: "Cases", Line: "What waits for you, and what an agent is on.", Page: Cases, Section: "Waiting for you",
		Words: w("operator case server error job")},
	{ID: "o2", Name: "Workspaces", Line: "What each one uses, what is stuck, and its plan.", Page: Cases, Section: "Look up",
		Words: w("operator workspaces")},
	{ID: "o4", Name: "People", Line: "Find somebody, sign them out, or delete their account.", Page: Cases, Section: "Look up",
		Words: w("operator people look up")},
	{ID: "o3", Name: "Log", Line: "What operators did, and why.", Page: Cases, Section: "Look up",
		Words: w("operator log audit")},
	{ID: "o5", Name: "Weak spots", Line: "Where Mergepace itself got in the way, and whether each fix helped.", Page: Cases, Section: "Look up",
		Words: w("operator weak spots own faults bugs mergepace itself fixes helped")},
	{ID: "o6", Name: "This server", Line: "How full its database is, and when cases came.", Page: Cases, Section: "Look up",
		Words: w("operator server database connections last day")},
}
