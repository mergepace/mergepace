package setupcheck

import (
	"strconv"
	"strings"
)

// text holds every sentence a person reads, by key, in English. Placeholders
// in braces are filled by say: {host} is the code host's name, {branch} the
// default branch, and the rest are named where they're used. Keeping them in
// one table makes the French version a second table.
var text = map[string]string{
	"unknown.detail": "Mergepace couldn't check this just now.",
	"unknown.hint":   "It tries again by itself within 15 minutes. You can also try again in a few minutes.",

	"installed.title":         "Mergepace is installed on {host}",
	"installed.detail":        "It can read pull requests, issues and test results here.",
	"installed.problem.title": "Mergepace isn't installed on {host}",
	"installed.problem.detail": "Install it on {host} for this repository, so it can read pull requests, " +
		"issues and test results here.",

	"post_check.title":                "It can post its check",
	"post_check.detail":               "{host} shows \"{check}\" on every pull request.",
	"checks_permission_removed.title": "Every merge into {branch} is blocked",
	"checks_permission_removed.detail": "{host} requires Mergepace's check, but Mergepace is no longer allowed to post it " +
		"(the Checks permission was removed). Accept it again on {host}, or undo the requirement until then.",
	"checks_refused.title":  "{host} refuses Mergepace's check",
	"checks_refused.detail": "Mergepace isn't allowed to post checks here. Accept the Checks permission on {host} first.",

	"tests.title":          "Tests run on pull requests",
	"tests.detail.all":     "Test results arrived on the last {n} pull requests.",
	"tests.detail.one":     "Test results arrived on the last pull request.",
	"tests.detail.some":    "Test results arrived on {k} of the last {n} pull requests.",
	"no_tests.title":       "Run your tests on pull requests",
	"no_tests.detail.many": "Mergepace hasn't seen test results on any of the last {n} pull requests here. " + noTestsNext,
	"no_tests.detail.one":  "Mergepace hasn't seen test results on the last pull request here. " + noTestsNext,
	"no_tests.detail.none": "Mergepace hasn't seen test results on a pull request here yet. " + noTestsNext,

	"ci_not_started.title": "CI isn't starting on pull requests",
	"ci_not_started.detail": "CI on pull requests here stopped starting {ago}. Mergepace held new work for 6 hours and now lets it go on, but nothing can merge until tests run. " +
		"Check why jobs don't start (steps: /docs/ci-not-starting on your Mergepace server), then press “CI is fixed” under Stuck now on the repository's page.",

	"status_issue.off.title": "Tell me on {host} when something needs me",
	"status_issue.off.detail": "Mergepace keeps one issue here, \"Mergepace: waiting for you\", with what needs a person. " +
		"It closes it when nothing does, and reopens it when something does. It writes to the repository, so it's off until you turn it on.",
	"status_issue.title": "Mergepace tells you on {host} when something needs you",
	"status_issue.detail": "It keeps the issue \"Mergepace: waiting for you\" up to date, and closes it when nothing needs you. " +
		"To stop, remove alerts from .mergepace.yml.",
	"status_issue_permission.title": "The status issue needs a permission",
	"status_issue_permission.detail": "Your .mergepace.yml turns the status issue on, but {host} doesn't let Mergepace write issues here. " +
		"Accept the Issues permission on {host}, then check again.",
	"status_issue_issues_off.title": "Issues are off in this repository",
	"status_issue_issues_off.detail": "Your .mergepace.yml turns the status issue on, but issues are turned off here. " +
		"Turn on Issues in the repository's settings on {host}, or remove alerts from .mergepace.yml.",

	"merge_queue.title":          "Pull requests merge through {queue}",
	"merge_queue.detail":         "Your CI and Mergepace's check \"{check}\" run on the queue's {event} events, so {queue} tests the pull requests Mergepace adds together.",
	"merge_queue_unknown.title":  "merge.queue names a queue Mergepace doesn't have",
	"merge_queue_unknown.detail": "merge.queue is \"{name}\", which isn't a merge queue Mergepace knows, so it merges each pull request itself. Set merge.queue to {names}, or to off.",
	"merge_queue_missing.title":  "The merge queue would stall",
	"merge_queue_missing.detail": "{host}'s merge queue waits for these results on every change it tests, so it would never merge anything. Until they run there, Mergepace merges each pull request itself. {fix}",
	"merge_queue.fix.ci":         "Add {event} to the events of the CI workflow that runs your tests{example}.",
	"merge_queue.fix.check":      "Let Mergepace's app receive {event} events on {host}, so its check \"{check}\" reports on the queue too.",
	"merge_queue.fix.check.ask":  " (Ask whoever runs your Mergepace server: only they can change that.)",
	"merge_queue.refused":        "The merge queue can't be turned on yet: {fix} Then turn it on again.",
	"merge_queue.refused.name":   "\"{name}\" isn't a merge queue Mergepace knows. Pick {names}, or off.",
	"merge_queue.refused.unread": "Mergepace couldn't check yet whether your CI and its check run on the merge queue's {event} events. Try again in a few minutes.",

	"merge_train.title":            "Ready pull requests are tested together",
	"merge_train.detail":           "Your CI runs on pushes to {glob}, and {host} doesn't ask pull requests to be up to date before they merge, so several pull requests can be tested together in one run.",
	"merge_train_ci.title":         "Testing pull requests together is off until your CI runs on its branches",
	"merge_train_ci.detail":        "Until then each pull request merges on its own. To test several together, add {glob} to the push branches of your CI workflow{example}.",
	"merge_train_paused.title":     "Testing together is paused: a required check never ran on the last group",
	"merge_train_paused.detail":    "A check {branch} requires never ran on the last group, so pull requests merge one by one for now.",
	"merge_train_up_to_date.title": "Testing together is off while {host} wants branches up to date",
	"merge_train_up_to_date.detail": "{host} makes every pull request be up to date with {branch} before it merges, so each merge after the first would need a new run and testing together couldn't save any. " +
		"Turn off \"Require branches to be up to date before merging\" for {branch} on {host}, then check again. Until then each pull request merges on its own.",

	"rerun_not_allowed.title": "Re-running main's failed jobs isn't allowed",
	"rerun_not_allowed.detail": "Mergepace needs the Actions: Read and write permission on this repository to re-run failed jobs once. " +
		"Until then a failing run on main counts as red at once.",

	"dropped_status.title": "Mergepace ignored a green status from {account}",
	"dropped_status.detail": "The status {name} passed, but {account} also made commits in the pull request, so Mergepace left it out: an agent mustn't mark its own work as passed. " +
		"If {account} is your CI's account and {name} is the status it posts, add the pair to the trusted CI statuses. You'll see what gets looser before anything is saved.",

	"alerts.title":     "Security alerts are on",
	"alerts.detail":    "{alerts} alerts are on. {n} open.",
	"alerts.off.title": "Security alerts are off",
	"alerts.off.detail": "Turn on {alerts} alerts on {host}, so Mergepace knows when a pull request comes with an open alert. " +
		"Until then it treats every pull request as if an alert were open, so even a docs change waits for a reviewer.",
	"alerts.default_source": "Security",

	"task_label.title":           "Tasks have a label",
	"task_label.detail":          "Open issues labelled {label} are handed to agents.",
	"no_task_label.title":        "Give agents something to do",
	"no_task_label.detail":       "Agents take open issues labelled {label}, and none have it yet. Mergepace can create the label; then add it to the issues agents may work on.",
	"no_labelled_issues.title":   "Give agents something to do",
	"no_labelled_issues.detail":  "Agents take open issues labelled {label}, and none have it yet. Add it to the issues agents may work on.",
	"task_label_not_known.title": "Give agents something to do",
	"task_label_not_known.detail": "Agents take open issues labelled {label}, and none have it yet. Mergepace couldn't check whether the label exists: " +
		"add it to the issues agents may work on, creating it on {host} first if it isn't there.",

	"events.title":                  "{host} reaches Mergepace",
	"events.detail":                 "Last update from {host} {ago}. None failed today.",
	"events.detail.quiet":           "It reaches Mergepace. Nothing has happened in this repository since it was added.",
	"events.detail.first":           "No update from {host} has arrived yet. The first one comes by itself, so there is nothing to do here.",
	"github_cant_reach.title":       "{host} can't reach Mergepace",
	"github_cant_reach.detail":      "{n} updates from {host} failed today. {next}",
	"github_cant_reach.detail.one":  "1 update from {host} failed today. {next}",
	"github_cant_reach.detail.0":    "No update from {host} has arrived yet. {next}",
	"github_cant_reach.next":        cantReachNext + "Whoever runs this server should check that it's online.",
	"github_cant_reach.next.hosted": cantReachNext + "There is nothing for you to do.",

	"agent.title":         "An agent is connected",
	"agent.detail":        "{agent} asked for work {ago}.",
	"no_agent_yet.title":  "Add an agent",
	"no_agent_yet.detail": "No agent has asked for work here yet.",

	"usage_report.title":              "Agents report their usage",
	"usage_report.detail":             "{k} of {n} runs in the last 7 days reported how much they used. Last run reported: {last}.",
	"usage_report.detail.limit":       "{k} of {n} runs in the last 7 days reported how much they used, and sent it before each Mergepace call. Last run reported: {last}.",
	"usage_report.detail.since":       "Installed: {k} of {n} runs since {since} reported how much they used. Last run reported: {last}.",
	"usage_report.detail.limit.since": "Installed: {k} of {n} runs since {since} reported how much they used, and sent it before each Mergepace call. Last run reported: {last}.",
	"usage_missing.detail.since":      "Mergepace doesn't know how much {missing} of {n} runs since {since} used. Last run reported: {last}. Run an agent again, or check the usage report is set up for each agent.",
	"usage_no_snapshots.detail.since": "A usage budget is set, but {missing} of {n} runs since {since} didn't report how much they used before each Mergepace call, so Mergepace can't stop them at the budget. Last run reported: {last}. Check the usage report is set up for each agent.",
	"usage_missing.title":             "Set up the usage report",
	"usage_missing.detail":            "Mergepace doesn't know how much {missing} of {n} runs in the last 7 days used. Last run reported: {last}. Set up the usage report for each agent.",
	"usage_none.title":                "Set up the usage report",
	"usage_none.detail":               "No run has reported how much it used yet. Set up the usage report for each agent.",
	"usage_no_snapshots.title":        "Set up the usage report",
	"usage_no_snapshots.detail":       "A usage budget is set, but {missing} of {n} runs in the last 7 days didn't report how much they used before each Mergepace call, so Mergepace can't stop them at the budget. Last run reported: {last}. Set up the usage report for each agent.",

	"deploy_workflow.title":         "The deploy workflow is in the repository",
	"deploy_workflow_missing.title": "deploy.workflow names a file this repository doesn't have",
	"deploy_workflow_missing.detail": "deploy.workflow names {file}, which this repository doesn't have. " +
		"Deploy alerts are off until it names a workflow file in .github/workflows/.",
	"restart.title":        "Nothing is lost on restart",
	"restart.detail":       "Tasks taken, rules and history are saved.",
	"database_down.title":  "Changes aren't being saved",
	"database_down.detail": "Mergepace can't reach its database. It keeps working and tries again every minute, but tasks taken, rules and history are lost if it restarts. Ask whoever runs this server to check its database.",
	"no_database.title":    "Changes aren't being saved",
	"no_database.detail":   "Mergepace runs without a database, so tasks taken, rules and history are lost if it restarts. Ask whoever runs this server to give it a database.",

	// What only whoever runs the server reads, after the detail
	// (AdminDetail): server settings never show to anyone else.
	"database_down.admin": "You run this server: check its logs and its DATABASE_URL setting.",
	"no_database.admin":   "You run this server: set its DATABASE_URL setting and restart it.",

	"required.title":                "{host} requires Mergepace's check",
	"required.detail":               "Pull requests into {branch} wait for Mergepace to say yes.",
	"require.title":                 "Require Mergepace's check",
	"require.detail":                "Then pull requests into {branch} can't merge until Mergepace says yes, whoever presses merge.",
	"require.plan.title":            "Your {host} plan doesn't allow this on a private repository",
	"require.plan.detail":           "It needs {plan}. Until then, agents that follow their instructions still ask Mergepace before they merge.",
	"require.plan.default":          "a paid {host} plan",
	"require.permission.title":      "Mergepace needs to be allowed to manage rules",
	"require.permission.detail":     "{host} shows you the permission Mergepace asks for (Administration). Accept it, then come back here.",
	"require.checks_refused.title":  "{host} refuses Mergepace's check",
	"require.checks_refused.detail": "Mergepace isn't allowed to post checks here. Requiring it now would block every merge. Accept the Checks permission on {host} first.",
	"require.other_app.title":       "Another rule requires a check with the same name",
	"require.other_app.detail":      "It's not in Mergepace's own ruleset, so Mergepace won't change it. Merges may wait for a check that never comes. Remove that requirement on {host} (Settings, then Rules or Branches), then check again.",
	"require.unpinned.title":        "The check is required, but any app could post it",
	"require.unpinned.detail":       "Mergepace can tie it to itself so nothing else can stand in for it.",
	"require.ready.title":           "",
	"require.ready.detail":          "You can undo it here. If Mergepace is down, merges into {branch} wait until it's back.",

	"host.default":   "the code host",
	"branch.default": "main",

	"admin_bypass.title":        "If Mergepace is down, nobody can merge here",
	"admin_bypass.detail":       "Nobody can get around Mergepace's check on {branch}, admins included. You can let admins still merge on {host} when Mergepace is down. They would do it through a pull request, never by pushing to {branch}.",
	"admin_bypass.detail.other": "Another rule on {host} (your organization's rules or branch protection) also requires this check on {branch}, so admins may still be unable to merge while Mergepace is down, even with a bypass on Mergepace's own rule. Change it on {host} (Settings, then Rules or Branches).",
	"admin_bypass.looser":       "Looser: repository admins can merge without Mergepace's check.",

	"proxy.title":        "Requests come through a proxy, but Mergepace can't tell callers apart",
	"proxy.detail.admin": "Set MERGEPACE_CLIENT_IP_HEADER to {header}, so one sender's bad tries don't hold everyone, the code host's own webhooks included. Until then, the address of a computer waiting for approval is missing.",

	"outbound.allow.title": "Mergepace may call private addresses",
	"outbound.proxy.title": "Mergepace's calls go through a proxy",
	"outbound.detail": "Set in the server's file (outbound), for the addresses people type in, such as launcher URLs and trackers. " +
		"Whoever runs the server changes it there; take it out to go back to public addresses only.",
	"outbound.looser.allow": "Looser: Mergepace may call these private addresses: {list}.",
	"outbound.looser.proxy": "Looser: those calls go through the proxy {proxy}, which sees where they go.",

	"pending_link.title.one": "Waiting for {host} to confirm {account}",
	"pending_link.detail.one": "The server's file adds {account} to the workspace {org}. Install Mergepace on {account} on {host}: " +
		"it joins {org} as soon as {host} confirms.",
	"pending_link.title.many": "Waiting for {host} to confirm {n} accounts",
	"pending_link.detail.many": "The server's file adds {list}. Install Mergepace on each of them on {host}: " +
		"each joins its workspace as soon as {host} confirms.",
	"pending_link.pair": "{account} to {org}",
	"pending_link.more": "and others",

	"docs_watch.title": "Keep the docs up to date",
	"docs_watch.detail": "In the last 90 days, changes to {folders} most often came with docs changes. " +
		"Under Docs writer on Agents, pick them and turn on docs tasks: after a merge that changes them and no docs, an agent gets a small task to update the docs.",

	"rules.detail":          "Agents get only the basic rules from this server until someone adds rules for the workspace or this repository. Nothing waits for this.",
	"references.title.one":  "A reference can't be read",
	"references.title.many": "Some references can't be read",
	"references.detail":     "Agents keep getting the last text that was read, if there is one. Nothing waits for this.",
	"repo_files.title":      "Repository files",
	"repo_files.detail":     "Mergepace is checking which files agents and people rely on are in this repository.",

	"reviewers.title":             "Your merge rules can get their reviewer agents",
	"reviewers.detail":            "A merge rule needs {n} reviewer agents. Mergepace's own starts count as one, and another reviewer can approve here.",
	"reviewers.detail.trusted":    "A merge rule needs {n} reviewer agents. Mergepace's own starts count as one, and a trusted reviewer account can approve here.",
	"reviewers.detail.key":        "A merge rule needs {n} reviewer agents. Mergepace's own starts count as one, and a second reviewer account can approve here.",
	"reviewers_starts_one.title":  "A merge rule needs {n} reviewer agents, but Mergepace's own starts count as one",
	"reviewers_starts_one.detail": "Pull requests under that rule wait for a person. Pick another account for a reviewer on the Agents tab, or lower the rule to 1 reviewer agent on the Merging page.",

	"issue_templates.title": "Issue templates don't add agent labels",
	"issue_templates.hint":  "Mergepace checks again when you open this page in 15 minutes, and after a push that changes the templates.",

	"template_task.title.one.one":    "Your issue template {templates} adds the {labels} label",
	"template_task.title.one.many":   "Your issue template {templates} adds the {labels} labels",
	"template_task.title.many.one":   "Your issue templates {templates} add the {labels} label",
	"template_task.title.many.many":  "Your issue templates {templates} add the {labels} labels",
	"template_task.detail.one.one":   templateTaskWhy + " Remove the label from the template.",
	"template_task.detail.one.many":  templateTaskWhy + " Remove the labels from the template.",
	"template_task.detail.many.one":  templateTaskWhy + " Remove the label from the templates.",
	"template_task.detail.many.many": templateTaskWhy + " Remove the labels from the templates.",

	"template_question.title.one.one":   "Your issue template {templates} adds the {labels} label",
	"template_question.title.many.one":  "Your issue templates {templates} add the {labels} label",
	"template_question.detail.one.one":  "It holds every new issue back until someone answers. Remove the label from the template.",
	"template_question.detail.many.one": "They hold every new issue back until someone answers. Remove the label from the templates.",

	"names.and":  "and",
	"names.more": "and {n} more",

	"ago.now":     "just now",
	"ago.minute":  "1 minute ago",
	"ago.minutes": "{n} minutes ago",
	"ago.hour":    "1 hour ago",
	"ago.hours":   "{n} hours ago",
	"ago.day":     "1 day ago",
	"ago.days":    "{n} days ago",
}

const (
	noTestsNext = "The merge rules wait for tests to pass, so nothing can be merged until tests run. " +
		"Add a step to your test system that runs your tests on every pull request, then push a commit " +
		"to an open pull request. This turns green by itself once results arrive."
	templateTaskWhy = "Issues from people without write access don't become tasks this way."
	cantReachNext   = "Mergepace still re-checks pull requests every 15 minutes, so things are slower but nothing is lost. "
)

// What counted as another reviewer on the done reviewers row (#2122), so
// a person can tell whether an old key made it done: set one as
// Reviewers.By.
const (
	ReviewersByTrusted = "trusted" // a trusted reviewer account in the merge rules
	ReviewersByKey     = "key"     // a second reviewer account
)

// reviewersDetail is the done reviewers row's detail (ReviewersRow) for a merge rule
// needing n reviewer agents, naming what counted (ReviewersByTrusted or
// ReviewersByKey); anything else gets the row's own detail, which names
// neither.
func reviewersDetail(n int, by string) string {
	key := "reviewers.detail"
	if by == ReviewersByTrusted || by == ReviewersByKey {
		key += "." + by
	}
	return say(key, "{n}", strconv.Itoa(n))
}

// AdminDetail is what r's card adds for the person who runs the server
// (server settings by name), or "" when there is nothing more to say. Only
// pages that know the person runs the server show it.
func AdminDetail(r Row) string {
	if r.State != Problem || r.Key != KeyRestart {
		return ""
	}
	if s, ok := text[r.Problem+".admin"]; ok {
		return s
	}
	return ""
}

// AskServerAdmin is the merge queue row r for someone who doesn't run the
// server: when the row's missing step is Mergepace's own check getting the
// queue's events (fix names it), it adds that only whoever runs the server
// can do that. Any other row comes back as it was.
func AskServerAdmin(r Row, f MergeQueue) Row {
	if r.Problem != ProblemMergeQueueMissing || f.OwnCheck != No {
		return r
	}
	r.Detail = strings.TrimSpace(r.Detail) + say("merge_queue.fix.check.ask")
	return r
}

// say returns the sentence for key with its placeholders filled from vars
// (pairs: "{name}", value).
func say(key string, vars ...string) string {
	s, ok := text[key]
	if !ok {
		panic("setupcheck: no text for " + key)
	}
	if len(vars) == 0 {
		return s
	}
	return strings.NewReplacer(vars...).Replace(s)
}

// NoTestsReason is the one wait reason for a pull request no tests ran on
// 15 minutes after its last push, and that "Needs no tests" doesn't cover
// (trust design, section 8). The pull request list, the merge rules
// check's held reason and the Setup tests row all use it, so the screen
// and the check agree. It is words only: nothing gets looser.
//
// offered is whether the server lets a folder go without tests at all; where
// it doesn't, nobody is sent to that list.
func NoTestsReason(offered bool) string {
	if !offered {
		return "No tests ran on this change. This server lets nothing merge without them: have your test system run on every pull request."
	}
	return "No tests ran on this change. If none should, add its folder to \"Folders that need no tests\" on Merging."
}

// NoTestsLinkText is the text of the link that goes with NoTestsReason.
const NoTestsLinkText = "Open Needs no tests"
