package featurelist

import (
	"strings"

	"github.com/mergepace/mergepace/internal/levels"
)

// The repository's pages: Today, Work, Agents and Knowledge. Merging and the
// Report are in merging.go, the pages about you and the workspace in
// places.go.

func w(words string) []string { return strings.Fields(words) }

func one(s ...levels.Setting) []levels.Setting { return s }

// r are repository actions, by their address after the repository.
func r(paths ...string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = "POST /r/{owner}/{name}/" + p
	}
	return out
}

// onOff asks a yes or no question.
func onOff(key, text string) Ask {
	return Ask{Key: key, Text: text, Choices: []Choice{{Value: "on", Name: "Yes"}, {Value: "off", Name: "No"}}}
}

// typed asks for one typed value.
func typed(key, kind, label, hint string) Ask {
	return Ask{Key: key, Text: label, Field: &Field{Kind: kind, Label: label, Hint: hint}}
}

// number asks for a number: the ones offered (options), or another.
func number(key, text, unit, offered string) Ask {
	return Ask{Key: key, Text: text, Choices: options(offered), Field: &Field{Kind: Number, Label: "Another number", Unit: unit}}
}

// pick asks for one of the choices offered (options).
func pick(key, text, offered string) Ask {
	return Ask{Key: key, Text: text, Choices: options(offered)}
}

// options are choices written on one line: "value=name=line | value=name", or
// the value alone when it is its own name.
func options(list string) []Choice {
	var out []Choice
	for _, o := range strings.Split(list, " | ") {
		value, rest, _ := strings.Cut(o, "=")
		name, line, _ := strings.Cut(rest, "=")
		if name == "" {
			name = value
		}
		out = append(out, Choice{Value: value, Name: name, Line: line})
	}
	return out
}

// rare is a value few people change, under feature of. What it asks about is
// what it saves.
func rare(of, id, name, line, words string, asks ...Ask) Feature {
	f := Feature{ID: id, Of: of, Name: name, Line: line, Words: w(words), Asks: asks}
	for _, a := range asks {
		if s := levels.Setting(a.Key); isSetting(s) {
			f.Settings = append(f.Settings, s)
		} else {
			f.Keys = append(f.Keys, a.Key)
		}
	}
	return f
}

// role is an agent's job that one question turns on.
// about is f with its longer explanation, for a line that has to stay short.
func about(f Feature, text string) Feature { f.About = text; return f }

func role(id, name, line, words, about, needs string, a Ask) Feature {
	return Feature{ID: id, Name: name, Line: line, Page: Agents, Section: "Who does what", Words: w(words), About: about, Needs: needs, Cost: "Each run uses your own agent plan.",
		Settings: one(levels.Setting(a.Key)), Switch: a.Key, Asks: []Ask{a}}
}

func isSetting(s levels.Setting) bool { _, ok := levels.Lookup(s); return ok }

var todayFeatures = []Feature{
	{ID: "pause", Name: "Pause", Line: "Nothing new starts or merges until you resume.", Page: Today, Section: "Do",
		Words:  w("pause all stop agents holiday vacation resume emergency halt freeze break off shut quit switch everything tonight night weekend"),
		About:  "Everything stops here: merging, starting agents and handing out work.",
		Routes: r("pause", "resume")},
	{ID: "away", Name: "Go away", Line: "Only urgent alerts reach you.", Page: Today, Section: "Do",
		Words:  w("away holiday vacation leave without worrying trip travel absent leaving back sick busy unavailable days"),
		About:  "For this repository, only urgent alerts reach you. Nothing gets looser: rules and budgets stay as they are.",
		Routes: r("away", "away/end", "away/use")},
	{ID: "answer", Name: "Answer a question", Line: "A builder waits for you.", Page: Today, Section: "Needs you", Each: true,
		Words:  w("question agent asks needs you answer waiting reply asking keep asking respond response asked stuck unsure decide choose"),
		Routes: r("questions/answer", "remove-question-label")},
	{ID: "needs", Name: "What needs you", Line: "Each item says why, and has its buttons beside it.", Page: Today, Section: "Needs you", Each: true,
		Words:  w("needs you waiting for me held allow accept todo do approve review attention pending urgent"),
		Routes: r("already-done/close", "ci-fixed", "new-defaults", "team-fix", "today/runs-as-seen")},
	{ID: "report", Name: "This week", Line: "What merged, and how often main worked.", Page: Today, Section: "Do",
		Words: w("report numbers statistics how are we doing week read full summary weekly overview progress results stats went performance dashboard")},
}

var workFeatures = []Feature{
	{ID: "task", Name: "Add a task", Line: "Say what you want. Mergepace finds the files.", Page: Work, Section: "On the way",
		Words: w("task new add good write create issue title todo ask request job idea feature want build ticket assign give work"), Routes: r("tasks/add")},
	{ID: "t0", Name: "A task an agent works on", Line: "Which agent, since when, and Stop this run.", Page: Work, Section: "On the way", Each: true,
		Words:  w("working building agent task now stop doing progress busy current"),
		About:  "An agent is writing it. A pull request opens when it is done.",
		Routes: append(r("agents/stop-run", "follow", "unfollow", "task/{id}", "tasks/allow", "tasks/hand-out-again", "tasks/use-files"), r("tasks/edit")...)},
	{ID: "t1", Name: "A pull request on its way", Line: "Its tests, its review, and what it waits for.", Page: Work, Section: "On the way", Each: true,
		Words:  w("tests running pull request follow pr change status pending checks"),
		About:  "It merges by itself when tests pass and its reviews are in.",
		Routes: r("pulls/run-again", "pulls/start-builder", "principles/let-merge", "rules/agent-checks/not-run")},
	{ID: "t2", Name: "The change that merges next", Line: "Approved, and first in line.", Page: Work, Section: "On the way", Each: true,
		Words: w("merge next line")},
	{ID: "t3", Name: "A task that waits", Line: "What it waits for, and Take it off the list.", Page: Work, Section: "On the way", Each: true,
		Words: w("waiting blocked up next move to the top first priority pending later backlog waits"), Routes: r("tasks/remove")},
	{ID: "undo", Name: "Undo a merge", Line: "Opens a pull request that takes a change back out.", Page: Work, Section: "On the way", Each: true, Final: true,
		Words:  w("undo revert merge back out merged rollback roll reverse cancel mistake restore wrong"),
		About:  "It is on main. Undo opens a pull request that takes it back out, under the same rules.",
		Routes: r("undo/{n}")},

	{ID: "issues", Name: "{host} issues", Line: "Issues with your label become tasks.", Page: Work, Section: "Where tasks come from",
		Words: w("label tasks issue agent-ready tickets bug reports tagged import"), Settings: one(levels.Label), Keys: []string{"sources.{hostkey}", "tasks.create_label"},
		Routes: r("settings-change"),
		Asks:   []Ask{typed("label", Text, "Which label?", "agent-ready"), onOff("sources.{hostkey}", "Take tasks from {host} issues?")}},
	rare("issues", "z_labels", "Labels that say more", "Urgent, strong agent, light agent, and a question for you.", "urgent strong light question plan label",
		typed("urgent_label", Text, "Goes first", ""), typed("strong_label", Text, "Needs a strong agent", ""), typed("light_label", Text, "A light agent may take it", ""),
		typed("question_label", Text, "Waits for your answer", ""), typed("plan_label", Text, "Is a plan, not a task", "")),
	{ID: "trackers", Name: "Other task tools", Line: "Tasks you already write in {trackers}.", Page: Work, Section: "Where tasks come from",
		Words: w("{trackers} tracker another task tool tasks source connect board tickets project management software sync import trello asana monday"), Routes: r("settings/merge")},
	{ID: "mylist", Of: "trackers", Name: "Mergepace's own list", Line: "Tasks you add here, without an issue.",
		Words: w("own list tasks without {host} builtin"), Keys: []string{"sources.builtin"}, Asks: []Ask{onOff("sources.builtin", "Take tasks from this list?")}},
	{ID: "webhook", Of: "trackers", Name: "Your own tool", Line: "Any tool that can send a web request can add tasks.",
		Words: w("webhook zapier api send tasks secret integrate integration custom connect another program automation form"), Keys: []string{"sources.webhook"}, Asks: []Ask{onOff("sources.webhook", "Take tasks from your own tool?")}},
	{ID: "errors", Name: "Errors from your app", Line: "Each error becomes a task.", Page: Work, Section: "Where tasks come from",
		Words:    w("sentry production crash exception monitoring bugs errors app fix broken failures customers users page alert logs bugsnag rollbar outage report"),
		Settings: one(levels.AppErrorsAct), Routes: r("error-tool", "rules/errors"), Switch: "app_errors.act",
		Asks: []Ask{pick("app_errors.act", "Then", "ask=Make tasks, I start them | fix=Let agents fix them")}},
	rare("errors", "z_sees", "What the AI helper sees", "Names only, or the cleaned error text too.", "privacy app errors helper sees",
		pick("app_errors.helper_sees", "What may it see?", "names=Names only | text=The text too")),
	rare("errors", "z_into", "Where error tasks go", "Mergepace's list, or issues on {host}.", "app errors tasks in",
		pick("app_errors.tasks_in", "Where do they go?", "list=Mergepace's list | issues={host} issues")),
	{ID: "order", Name: "Order", Line: "After urgent work and security.", Page: Work, Section: "Where tasks come from",
		Words: w("priority focus first queue urgent labels handed out move task top important next sort rank before"), Keys: []string{"focus"},
		About: "Urgent tasks go first, then security. Then the labels you pick, in this order, then the oldest.",
		Asks:  []Ask{typed("focus", List, "Labels to do first, one a line", "Empty: the oldest first")}},
	rare("order", "z_first", "Tasks moved to the top", "Up to 10 tasks, for 7 days each.", "first move up top",
		typed("first", List, "First, in this order", "")),
	rare("order", "z_one", "One change at a time", "Files only one open change may touch.", "one pull request at a time shared files routing",
		typed("routing.one_at_a_time", List, "Files, one a line", "go.mod")),
	rare("order", "z_ff", "Quiet folders first", "Tasks where nothing is open go out first.", "folders with nothing open first routing",
		onOff("routing.folders_first", "Quiet folders first?")),
}

var agentsFeatures = []Feature{
	{ID: "builders", Name: "Builders", Line: "Take tasks and open pull requests.", Page: Agents, Section: "Who does what",
		Words:  w("idle agent run pause one stop kill quiet went working test connection upgrade worker team who works here developers coders programmers workers bots coding robots ai"),
		About:  "Agents that take a task, write the code and open a pull request.",
		Routes: r("agents/pause", "agents/resume", "agents/forget")},
	{ID: "z_prompt", Of: "builders", Name: "What builders are told", Line: "Sent with each task. Empty: Mergepace's own text.",
		Words: w("prompt instructions custom message text tell wording"), Settings: one(levels.Instructions), Routes: r("proposals/undo-instructions"),
		Asks: []Ask{typed("instructions", Long, "What to tell them", "Empty: Mergepace's own text")}},
	{ID: "z_known", Of: "builders", Name: "Only agents you know", Line: "A new agent waits until you accept its name.",
		Words: w("known agents only accept new name unknown stranger allow block trust"), Keys: []string{"only_known_agents"}, Routes: r("agents/only-known", "agents/accept"),
		Asks: []Ask{onOff("only_known_agents", "Only agents you know?")}},
	{ID: "reviewers", Name: "Reviewers", Line: "Read each change before it merges.", Page: Agents, Section: "Who does what",
		Words: w("approve approval review second reviewer pause one check read opinion critic look quality inspect"), Settings: one(levels.ReviewParallel),
		About:  "Agents that read a change and approve it or send it back.",
		Routes: r("setup/reviewers-run-as-me", "preview-webhook"),
		Asks:   []Ask{number("review_parallel", "How many at once?", "reviewers", "1 | 2 | 3")}},
	{ID: "z_kinds", Of: "builders", Name: "Kinds of work", Line: "Some files get their own reviewer, and builders are told more about them.",
		Words: w("kinds database security design files reviewer builder told bug fix clean-up"), Settings: one(levels.Kinds),
		About: "A kind names its files, what its reviewer looks for and what builders are told.",
		Asks:  []Ask{typed("kinds", List, "The kinds, one a line", "")}},
	{ID: "kind", Each: true, Name: "A kind of work", Line: "Its files, what builders are told, and what its reviewer looks for.", Page: Agents, Section: "Who does what",
		Words: w("kind database security design tests reviewer files needed advice")},
	role("planner", "Planner", "Answers builders and writes the next tasks.", "plan questions ideas follow-ups tasks write roles organise organize break down product manager roadmap next",
		"Answers questions from builders, and writes tasks when few are left.", "First connect an agent for this job: press Add an agent and pick Planner.", pick("planner", "What may it do?", "questions=Answer questions | questions_and_plans=Questions and plans | all=Everything: questions, plans and tasks")),
	rare("planner", "z_ideas", "Who accepts ideas", "Ideas from agents, before they become tasks.", "accept idea ideas",
		pick("ideas", "Who accepts them?", "ask=You | decide=The planner")),
	rare("planner", "z_ptasks", "Who writes the planner's tasks", "The planner opens them, or Mergepace does.", "planner tasks {host} issues",
		pick("tasks.planner_tasks", "Who writes them?", "planner=The planner | {hostkey}=Mergepace, as {host} issues")),
	about(rare("planner", "z_skip", "Tasks that can't start", "Passed over this often in a day, a task comes off the list.", "planner skip limit why skipped task ignored passed",
		number("planner_skip_limit", "How often?", "times", "5=5 times | 10=10 times | 0=Never")), "Passed over this often in a day because its files are busy, a task comes off the list."),
	rare("planner", "z_pday", "Planner runs a day", "The most in any 24 hours.", "planner daily runs",
		number("planner_daily", "How many?", "runs", "10 | 20 | 50")),
	rare("planner", "z_follow", "Tasks from what reviewers noticed", "The planner turns what a review leaves over into tasks.", "follow-ups follow up tasks",
		onOff("planner_follow_up_tasks", "Make tasks from them?")),
	{ID: "security", Name: "Security check after merging", Line: "Looks for security problems in what merged. Only admins see them.", Page: Agents, Section: "Who does what",
		Words: w("hackers holes attack safe vulnerability findings secure roles hacked hacker leak breach unsafe vulnerabilities scan"), Settings: one(levels.Security), Switch: "security", Routes: r("security/dismiss"),
		About: "Reads what merged and looks for security problems. It never posts on {host}.", Cost: "One run each time, from your own agent plan. Never two at once.", Needs: "First connect an agent for this job: press Add an agent and pick Security.",
		Asks: []Ask{pick("security", "When?", "weekly=Once a week | risky_merges=After a risky merge")}},
	{ID: "qa", Name: "QA tester", Line: "Uses your app like a person would, and reports what breaks.", Page: Agents, Section: "Who does what",
		Words: w("website site click check pages test app bug browser quality roles robot tries my app try tester testing live demo screenshots user clicks broken buttons look"), Settings: one(levels.QA, levels.QAURL), Switch: "qa",
		About: "Opens your running app and files what breaks as an issue. It never changes code.", Cost: "Each run uses your own agent plan.", Needs: "First connect an agent for this job: press Add an agent and pick QA tester.",
		Asks: []Ask{pick("qa", "When?", "after_deploy=After a deploy | daily=Once a day"),
			typed("qa_url", Address, "Your app's address", "Empty: the address of your deploys")}},
	{ID: "docs", Name: "Docs writer", Line: "Updates the docs.", Page: Agents, Section: "Who does what",
		Words: w("keep readme updated documentation changelog release notes roles document documents manual instructions explain pages written update"), Keys: []string{"docs_tasks", "docs.watch", "docs.paths"}, Switch: "docs_tasks",
		About: "After a merge that changes the folders you pick, it updates the docs.", Cost: "At most 10 tasks a day, for a light agent.",
		Asks: []Ask{pick("docs_tasks", "After a merge", "on=Update the docs"),
			typed("docs.watch", List, "When these folders change, one a line", "src/"), typed("docs.paths", List, "Where the docs are, one a line", "docs/**")}},
	rare("docs", "z_notes", "Release notes", "Written from what merged, on their own or with the docs.", "changelog release notes path file news announcement summary changes customers",
		number("release_notes", "How often?", "merges", "off=Never | weekly=Every week | 10=Every 10 merges | 20=Every 20 merges"),
		typed("release_notes_path", Text, "Which file?", "CHANGELOG.md")),
	{ID: "sorter", Name: "Issue sorter", Line: "Reads issues from outsiders and sums them up for you.", Page: Agents, Section: "Who does what",
		Words: w("strangers public open source community triage outside contributors roles spam outsiders visitors sort inbox feedback external"), Settings: one(levels.Triage), Switch: "triage",
		Routes: r("triage/dismiss", "triage/label"),
		About:  "Reads an issue from someone without write access, and tells you what it is about.",
		Needs:  "An agent of its own that can only read. It reads text from strangers.",
		Asks:   []Ask{pick("triage", "When an outsider opens an issue", "on=Sum it up for me")}},
	role("improver", "Improver", "Looks at how your agents work together and suggests fixes.", "improve ideas suggestions roles better advice optimise optimize coach smarter",
		"Looks at how the team works and files ideas. It never changes code.", "First connect an agent for this job: press Add an agent and pick Improver.", pick("improver", "How often?", "daily=Once a day | every_6h=Every 6 hours")),
	rare("improver", "z_iday", "Improver runs a day", "The most in any 24 hours.", "improver daily runs",
		number("improver_daily", "How many?", "runs", "1 | 4 | 10")),
	{ID: "helper", Name: "AI helper", Line: "Explains what is stuck, and suggests files, rules and settings.", Page: Agents, Section: "Who does what",
		Words:    w("own openai api bring model key anthropic haiku who works it out token report summary suggestions recovery helper assistant chatgpt gpt llm brain intelligence smart explain provider"),
		Settings: one(levels.RecoveryHelper, levels.SuggestionsApply), Routes: []string{"POST /w/{owner}/model-key"},
		About: "A small model that explains and suggests. It can also make safe changes itself, which you can undo. You choose below.",
		Asks: []Ask{pick("recovery.helper", "Which one?", "rules=None, only the rules | hosted=Mergepace's own helper"),
			pick("suggestions.apply", "May it make safe changes itself?", "ask=Ask me first | auto=Yes, with Undo | try=Yes, and try others=Keeps one only if it clearly helps.")}},
	rare("helper", "z_checks", "Times the AI helper may be asked", "After this, you get Mergepace's own explanation, without AI.", "recovery checks a month",
		number("recovery.checks_a_month", "How many a month?", "times", "300=300 a month | 1000=1,000 a month")),
	{ID: "z_ranges", Of: "helper", Name: "How far each number may move", Line: "Only while it tries a change.",
		Words: w("suggestions ranges try trial"), Settings: one(levels.SuggestionsRanges),
		Keys: []string{"suggestions.ranges.review_parallel", "suggestions.ranges.agents", "suggestions.ranges.max_open_per_folder"},
		Asks: []Ask{typed("suggestions.ranges.review_parallel", Text, "Reviewers at once", "1 to 4"), typed("suggestions.ranges.agents", Text, "Agents at once", "4 to 16"),
			typed("suggestions.ranges.max_open_per_folder", Text, "Open changes per folder", "1 to 4")}},
	rare("helper", "z_uses", "What it may be used for", "Token report, task files, review summary, prompts, error notes.", "helper uses",
		onOff("helper_uses.token_report", "The token report?"), onOff("helper_uses.task_files", "The files a task touches?"), onOff("helper_uses.approver_summary", "The summary for whoever approves?"),
		onOff("helper_uses.prompt_suggestions", "Better texts for agents?"), onOff("helper_uses.errors", "Notes on errors from your app?")),

	{ID: "atonce", Name: "Agents at once", Line: "More agents finish more work, until they wait on each other.", Page: Agents, Section: "How much",
		Words:    w("faster more speed up most fewest size low normal high parallel limit starts a day how many busy fewer number one two five ten simultaneous scale workers bots capacity bigger team"),
		Settings: one(levels.Agents), Routes: r("agents/usage"),
		Asks: []Ask{number("agents", "How busy?", "agents", "2=Low, 2 | 8=Normal, 8 | 20=High, 20")}},
	rare("atonce", "z_fewest", "Fewest agents at once", "It keeps at least this many working while there are tasks.", "fewest least agents",
		number("agents.fewest", "At least", "agents", "1 | 2 | 4")),
	rare("atonce", "z_starts", "Agent starts a day", "The most in any 24 hours.", "budget starts start daily launch per many",
		number("start_budget", "How many?", "starts", "10 | 24 | 200")),
	{ID: "z_nostart", Of: "atonce", Name: "Pause new starts only", Line: "Agents already working carry on.",
		Words: w("starting paused starts no new hold"), Settings: one(levels.StartsPaused), Routes: r("resume-starts"),
		Asks: []Ask{pick("starts_paused", "Pause them?", "off=No | on=Yes")}},
	rare("atonce", "z_aim", "Aim to merge within", "Fewer agents start when changes take longer.", "aim hours target goal deadline quickly",
		number("aim_hours", "Within", "hours", "1=1 hour | 2=2 hours | 8=8 hours | 24=24 hours")),
	rare("atonce", "z_mot", "Most open tasks", "Mergepace's own list takes no more than this.", "max open tasks backlog",
		number("max_open_tasks", "At most", "tasks", "100 | 1000=1,000 | 10000=10,000")),
	rare("atonce", "z_mw", "Most agents waiting", "When this many agents already wait, the next one is told to try later.", "max waiting workers",
		number("max_waiting", "At most", "agents", "20 | 100 | 500")),
	{ID: "perfolder", Name: "Open changes per folder", Line: "When a folder has this many open changes, new tasks there wait.", Page: Agents, Section: "How much",
		Words: w("open pull requests per folder most held new work overlap crowd directory"), Settings: one(levels.MaxOpenPerFolder),
		Asks: []Ask{number("max_open_per_folder", "At most", "changes", "2 | 4 | 8")}},
	{ID: "hours", Name: "Hours", Line: "When agents may start new tasks.", Page: Agents, Section: "How much",
		Words: w("night weekends stop at working quiet schedule weekend when do they work office daytime evening morning sleep holidays clock time zone overnight days"), Settings: one(levels.QuietHours),
		Keys: []string{"quiet_hours.start", "quiet_hours.end", "quiet_hours.days", "quiet_hours.zone"},
		Asks: []Ask{pick("quiet_hours", "Agents may start", "any=Any time | workdays=Only on work days=Monday to Friday. | night=Only at night=From 18:00 to 08:00. | own=Only in these hours=Set them below."),
			typed("quiet_hours.start", Hour, "From", ""), typed("quiet_hours.end", Hour, "Until", ""), typed("quiet_hours.days", Days, "On these days", ""),
			typed("quiet_hours.zone", Zone, "Time zone", "")}},
	{ID: "budget", Name: "Budget", Line: "The most tokens your agents may use in a day or a week.", Page: Agents, Section: "How much",
		Words:    w("expensive cheaper bill tokens cost costs too much usage spend money limit plan price pay spending save cap euros dollars invoice economical"),
		Settings: one(levels.UsageBudgets), Keys: []string{"usage_budgets.each", "usage_budgets.reached"}, Routes: r("agents/budget"),
		Asks: []Ask{typed("usage_budgets", Tokens, "Most tokens", "like 500M. Empty: no budget"),
			pick("usage_budgets.each", "Each", "week=Week | day=Day"),
			pick("usage_budgets.reached", "When it runs out", "hold=Hold new work | notify=Only tell me")}},
	rare("budget", "z_plim", "Your AI plan limit", "New work waits when a plan reports this much used.", "claude plan weekly limit percent subscription quota",
		number("plan_limit", "Wait at", "percent", "80=80% | 90=90% | 95=95% | 100=100%")),
	rare("budget", "z_left", "Use what is left before the reset", "More agents near the end of the week.", "leftover use",
		onOff("use_leftover", "Use what is left?")),
	{ID: "limits", Name: "Limits for one task", Line: "How long it is held, longest run, review rounds, size.", Page: Agents, Section: "How much",
		Words:    w("forever endless too long held minutes timeout long run stops calling in rounds more limits time maximum duration stuck cancel kill hours"),
		Settings: one(levels.ClaimMinutes, levels.RunMinutes, levels.ReviewRounds), Routes: r("agents/limits"),
		Asks: []Ask{number("claim_minutes", "Take a task back after no news for", "minutes", "60=1 hour | 120=2 hours | 240=4 hours"),
			number("run_minutes", "Longest run", "minutes", "60=1 hour | 180=3 hours | 360=6 hours"),
			number("review_rounds", "Review rounds", "rounds", "2 | 3 | 5")}},
	{ID: "z_usage", Of: "limits", Name: "Most tokens in one run", Line: "The run ends when it passes this.",
		Words: w("run usage"), Settings: one(levels.RunUsage), Keys: []string{"run_usage.builder", "run_usage.reviewer", "run_usage.planner", "run_usage.improver"},
		About: "Empty: twice what such a run usually uses, or five times with no budget set. Type off for no limit.",
		Asks: []Ask{typed("run_usage.builder", Tokens, "A builder", "like 2M"), typed("run_usage.reviewer", Tokens, "A reviewer", "like 1M"),
			typed("run_usage.planner", Tokens, "The planner", "like 1M"), typed("run_usage.improver", Tokens, "The improver", "like 1M")}},
	rare("limits", "z_rruns", "Reviews in one run", "How many a reviewer may do before it ends.", "run reviews",
		number("run_reviews", "At most", "reviews", "1 | 5 | 10")),
	rare("limits", "z_truns", "Tasks in one run", "How many a builder may do before it ends.", "run tasks",
		number("run_tasks", "At most", "tasks", "1 | 3 | 5")),
	rare("limits", "z_big", "Biggest task", "A bigger one is marked as too big, and can wait for you.", "size split large biggest huge too",
		typed("biggest_task", Tokens, "Most tokens for one task", "like 5M. Empty: no limit"), onOff("biggest_task.hold", "Hold a bigger one?")),

	{ID: "connections", Name: "Connections", Line: "How agents start: Claude Code, Codex, your CI, a webhook.", Page: Agents, Section: "Set up",
		Words:  w("routine scheduled task claude code codex grok build cursor copilot google antigravity agy webhook worker launcher connect add agent second how agents start computer container upgrade link plug install hook laptop mac windows terminal desktop remove disconnect new bot robot set"),
		About:  "Each line is one way an agent starts. Test checks that it answers.",
		Keys:   []string{"launch.start_event"},
		Routes: r("agents/launcher-change", "agents/launcher-pause", "agents/launcher-pause-here", "agents/launcher-rebind", "agents/launcher-remove", "agents/launcher-resume", "agents/launcher-resume-here", "agents/test")},
	{ID: "addagent", Of: "connections", Name: "Add an agent", Line: "Claude Code, Codex, Grok Build, Copilot, OpenCode, Antigravity or another.",
		Words: w("add new agent connect first second set up install claude codex grok build cursor copilot opencode google antigravity agy"), About: "Pick your agent. Its steps show what to copy, and the last one says whether it connected.",
		Routes: r("agents/ci-file", "agents/launcher-new", "agents/routine")},
	about(rare("connections", "z_save", "Save work as it goes", "Unfinished work is copied every few minutes.", "saved save unfinished lost work branch credits crash stops backup",
		onOff("save_work", "Save it?")), "Unfinished work is copied to {host} every few minutes. On a public repository, anyone can read it."),
	about(rare("connections", "z_leftover", "Delete leftover branches", "Mergepace deletes an agent's branch after its task ends.", "delete leftover old stale branches clean up cleanup tidy pile",
		pick("leftover_branches", "Delete them?", "off=No | 7 days=After 7 days | 14 days=After 14 days | 30 days=After 30 days")), "Mergepace will delete agents' branches after their task ends, also work that never merged."),
	{ID: "z_team", Of: "connections", Name: "A ready-made team", Line: "Just you, a small team or a full one, in one press.",
		Words: w("team just me small full roles"), Routes: r("agents/team")},
	{ID: "keys", Name: "Access keys", Line: "For agents that run commands instead of signing in.", Page: Agents, Section: "Set up",
		Words: w("token secret rotate cancel leaked credential known agents only credentials api expired stolen lost renew replace revoke"), Routes: r("agents/keys/cancel-all"),
		About: "A key works on this repository, for 90 days, and is shown once."},
}

var knowledgeFeatures = []Feature{
	{ID: "rule", Each: true, Name: "A rule agents are told", Line: "Its words, and who reads it.", Page: Knowledge, Section: "House rules",
		Words: w("rule for agents edit remove")},
	{ID: "r1", Each: true, Name: "A rule that is checked", Line: "A change that breaks it is stopped, sent back, or only told.", Page: Knowledge, Section: "House rules",
		Words: w("secret password token key principle rule for agents no secrets block merge send back warn passwords leaked forbidden never"), Routes: r("rules/principles")},
	{ID: "check", Each: true, Name: "How a rule is checked", Line: "What breaks it, and in which folders.", Page: Knowledge, Section: "House rules",
		Words: w("pattern regular expression paths engineers")},
	{ID: "r2", Name: "What comes with a change", Line: "Tells you when code changes without a test, or docs fall behind.", Page: Knowledge, Section: "House rules",
		Words: w("tests checklist principle rule for agents tests come with code write missing unit coverage docs note"), Settings: one(levels.PRChecklist),
		Keys:   []string{"pr_checklist.tests", "pr_checklist.docs", "pr_checklist.change_note"},
		Routes: r("test-files/accept", "test-files/ignore"),
		About:  "Each pull request says which of these it has. It's only a note and never stops a merge.",
		Asks: []Ask{onOff("pr_checklist.tests", "Say if tests are missing?"), onOff("pr_checklist.docs", "Say if docs are missing?"),
			onOff("pr_checklist.change_note", "Say if a change note is missing?")}},
	rare("r2", "z_listfiles", "Which files count as what", "The files that are code, tests, docs and change notes.", "patterns code files test files docs files",
		typed("pr_checklist.code_files", List, "Code, one a line", ""), typed("pr_checklist.test_files", List, "Tests, one a line", ""),
		typed("pr_checklist.docs_files", List, "Docs, one a line", ""), typed("pr_checklist.change_note_files", List, "Change notes, one a line", "")),
	{ID: "r3", Name: "The basics", Line: "Never push to main, ask when unclear, and a few more.", Page: Knowledge, Section: "House rules",
		Words: w("default server rules"), About: "Every agent gets these. Whoever runs Mergepace can change them."},
	{ID: "addrule", Name: "Add a house rule", Line: "In your own words. Mergepace can check it for you.", Page: Knowledge, Section: "House rules",
		Words:    w("coding style standards conventions guidelines tell new rule teach agents principle instructions what agents should know house rules for agents agents.md write move many repositories always never must policy preference guideline ban forbid remember"),
		Settings: one(levels.AgentRules), Routes: r("rules/agent-rules", "findings/not-now", "knowledge/move")},
	{ID: "z_packs", Of: "addrule", Name: "Ready-made sets", Line: "Security, small changes, tests, docs or clean code, in one press.",
		Words: w("pack packs starter security basics small tests docs clean code principles set")},
	{ID: "z_suggested", Of: "addrule", Name: "Suggested edits", Line: "What the AI helper would change. An admin applies or skips each.",
		Words: w("suggestion suggestions helper edit improve rules")},
	{ID: "docs2", Name: "Documents and skills", Line: "A file, a web page, a skill, or a page from another app.", Page: Knowledge, Section: "Documents and skills",
		Words:    w("wiki docs link give reference handbook guide confluence notion google docs sharepoint {trackers} skill must read file files upload pdf page website article specs design knowledge share attach"),
		Settings: one(levels.References), Routes: r("knowledge/not-now", "skills/review")},
	{ID: "z_address", Of: "docs2", Name: "Paste an address", Line: "A web page, a file, a skill, or a page from another app.",
		Words: w("link url address web page website paste document")},
	{ID: "doc", Each: true, Name: "A document or skill", Line: "Must agents read it, and which version they get.", Page: Knowledge, Section: "Documents and skills",
		Words: w("document skill must read accept new version")},
	rare("docs2", "z_must", "When a must-read wasn't received", "What happens to the change.", "must read not received",
		pick("must_read.not_received", "Then", "block_merge=Stop the merge | send_back=Send it back | warn=Only say so")),
	rare("docs2", "z_skills", "Only these skills", "Agents start with no others.", "skill limit skills only",
		onOff("skills_only", "Only these?")),
	{ID: "dec", Name: "Decisions", Line: "What was settled, so agents never ask twice.", Page: Knowledge, Section: "Decisions",
		Words: w("decided question answer record strike agreed settled chosen remember choice why past"), Routes: r("decisions", "decisions/confirm", "decisions/dismiss", "decisions/strike", "decisions/move")},
	{ID: "code", Name: "What Mergepace worked out", Line: "What your code is made of, and how it is tested.", Page: Knowledge, Section: "Your code",
		Words: w("about code prompts know language framework technology stack understand"), Settings: one(levels.AboutCode),
		Asks: []Ask{onOff("prompts.about_code", "Send it to agents?")}},
	{ID: "files", Name: "Files every repository should have", Line: "A readme, a security policy, a pull request template and more.", Page: Knowledge, Section: "Your code",
		Words: w("readme contributing security.md codeowners license template repo files licence missing standard"), Settings: one(levels.RepoFiles),
		Asks: []Ask{pick("repo_files", "How much do they matter?", "required=Require them | recommended=Recommend them | off=Don't look")}},
	{ID: "z_addfiles", Of: "files", Name: "Have an agent add them", Line: "One task, and one pull request you merge.",
		Words: w("add missing files make task license security owners codeowners")},
	rare("files", "z_filekind", "One file at a time", "Say for each file if it is required, recommended or off.", "each file kind",
		typed("repo_files.each", List, "One a line, like license: required", "")),
}
