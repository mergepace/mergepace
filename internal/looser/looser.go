// Package looser puts the question before a change that lets more through in
// plain words (#1578): one sentence on what happens, a button that names the
// act, and one that says what stays. The exact "Looser:" lines stay under
// it, and in the API and the saved record; this package adds none and takes
// none away.
package looser

import "slices"

// MaxWords is the most words a question's sentence has.
const MaxWords = 15

// Question is one question in plain words.
type Question struct {
	Says string // what happens
	Do   string // the button that does it
	Keep string // the button that leaves it: what stays
}

// keepIt is what the second button says when it has no better words.
const keepIt = "Keep it as it is"

// Unnamed is the question of a change without words of its own.
var Unnamed = Question{Says: "Agents may do more, or with fewer checks, than now.", Do: "Change it", Keep: keepIt}

// several is the question of more than one change at once.
var several = Question{Says: "These changes let agents do more, or with fewer checks, than now.", Do: "Save the changes", Keep: "Keep them as they are"}

// Undo is q asked by an Undo: the change is on until it is answered.
func (q Question) Undo() Question {
	q.Do, q.Keep = "Undo it", "Leave it"
	return q
}

// Closed is what the page says when the question is closed unanswered.
func (q Question) Closed() string {
	if q.Do == (Question{}).Undo().Do {
		return "Nothing was undone: the change is still on."
	}
	return "Nothing was changed."
}

// Of is the question of changing names: settings at levels
// (levels.Setting), choices of a panel (featurelist.Ask.Key) or the names
// below. More than one that say different things are asked as one.
func Of(names ...string) Question {
	var qs []Question
	for _, n := range names {
		q, ok := words[n]
		if !ok {
			q = Unnamed
		}
		if q.Keep == "" {
			q.Keep = keepIt
		}
		qs = append(qs, q)
	}
	return Join(qs...)
}

// Join is qs asked as one question.
func Join(qs ...Question) Question {
	var out []Question
	for _, q := range qs {
		if !slices.Contains(out, q) {
			out = append(out, q)
		}
	}
	switch len(out) {
	case 0:
		return Unnamed
	case 1:
		return out[0]
	}
	return several
}

// Mode is the question of moving "Who merges" to mode (the setting's own
// values: "hand_out_work" is People, "full" is Mergepace): it says who merges
// after the change, not only that Mergepace does more.
func Mode(mode string) Question {
	switch mode {
	case "hand_out_work":
		return Question{Says: "Agents will start taking tasks. People still merge.", Do: "Give agents tasks", Keep: keepIt}
	case "full":
		return Question{Says: "Mergepace will merge what your rules allow, without asking you.", Do: "Let Mergepace merge", Keep: keepIt}
	}
	return Of("mode")
}

// Has reports whether name has words of its own.
func Has(name string) bool { _, ok := words[name]; return ok }

// Names of changes that are no setting and no choice of a panel.
const (
	RemoveDocument = "remove document"
	ChangeDocument = "change document"
	RemoveSkill    = "remove skill"
	RemoveRule     = "remove rule"
	ChangeRule     = "change rule"
	CheckedRule    = "checked rule"
)

// The others: who works, and one press that lets something through.
const (
	OnlyKnown    = "only known agents off"
	Connection   = "connection"
	Job          = "job"
	OneMerge     = "one merge"
	Back         = "back from away"
	Unlock       = "unlock"
	Lock         = "lock"
	OnlyStricter = "only stricter"
	NoBudget     = "no budget"
	Alone        = "nobody else approves"
)

const more, longer, letMore = "Allow more", "Allow longer", "Let it do more"

// words are the questions with words of their own. Every setting at levels
// has some (TestEverySettingHasWords).
var words = map[string]Question{
	"label":                            {Says: "Agents will take tasks with a different label.", Do: "Change the label"},
	"agents":                           {Says: "More agents may work at the same time.", Do: more},
	"review_parallel":                  {Says: "More reviewers may run at the same time.", Do: more},
	"max_open_tasks":                   {Says: "More tasks may be open at once.", Do: more},
	"max_waiting":                      {Says: "More agents may wait for a task at once.", Do: more},
	"max_open_per_folder":              {Says: "More open pull requests may change the same folder at once.", Do: more},
	"aim_hours":                        {Says: "Mergepace may start more agents to merge work in time.", Do: "Change the time"},
	"claim_minutes":                    {Says: "An agent may keep a task for longer.", Do: longer},
	"instructions":                     {Says: "Agents will be told something else with each task.", Do: "Change the text"},
	"merge":                            {Says: "Some changes will merge with less checking than now.", Do: "Ask for less"},
	"risky_files":                      {Says: "Some risky files will merge like any other file.", Do: "Change the list"},
	"risky_found_off":                  {Says: "Some files Mergepace found risky will merge like any other.", Do: "Change the list"},
	"reviewers":                        {Says: "More accounts' approvals will count.", Do: "Trust them"},
	"agent_detection":                  {Says: "Other pull requests will count as an agent's.", Do: "Change what counts"},
	"mode":                             {Says: "Mergepace will do more by itself.", Do: letMore},
	"merge.max_per_hour":               {Says: "More changes may merge each hour.", Do: more},
	"merge.stop_after_break":           {Says: "Merging may go on after a change breaks main.", Do: "Let merging go on"},
	"merge.fresh_base":                 {Says: "Changes may merge without being tested with the newest main.", Do: "Merge without it"},
	"merge.approval_carries_over":      {Says: "An approval will still count after main is merged in.", Do: "Let it count"},
	"merge.auto_revert":                {Says: "Mergepace may undo a merge that breaks main by itself.", Do: "Let it undo merges"},
	"merge.train":                      {Says: "Approved changes may be tested and merged together.", Do: "Merge them together"},
	"merge.train_size":                 {Says: "More changes may be tested and merged together.", Do: more},
	"merge.trains_at_once":             {Says: "More groups of changes may be tested at once.", Do: more},
	"ci.trusted_statuses":              {Says: "One more status will count as passing tests.", Do: "Trust it", Keep: "Keep the list as it is"},
	"pr_checklist":                     {Says: "Pull requests may merge with less of the checklist done.", Do: "Ask for less"},
	"planner":                          {Says: "The planner may do more by itself.", Do: letMore},
	"planner_skip_limit":               {Says: "A task may be passed over more often before it comes off the list.", Do: more},
	"improver":                         {Says: "The improver will start more often.", Do: "Start it more often"},
	"qa":                               {Says: "The QA tester will start more often.", Do: "Start it more often"},
	"qa_url":                           {Says: "The QA tester will open a different address.", Do: "Change the address"},
	"security":                         {Says: "The security check will start more often.", Do: "Start it more often"},
	"triage":                           {Says: "An agent will sort new issues by itself.", Do: "Let it sort them"},
	"ideas":                            {Says: "Mergepace will choose which ideas become tasks.", Do: "Let it choose"},
	"start_budget":                     {Says: "More agents may start each day.", Do: more},
	"starts_paused":                    {Says: "Mergepace will start agents again.", Do: "Start agents again"},
	"repo_files":                       {Says: "Some files will no longer be required here.", Do: "Stop requiring them"},
	"routing.one_at_a_time":            {Says: "Several open pull requests may change the same file at once.", Do: "Allow several"},
	"routing.folders_first":            {Says: "Agents may get tasks in folders that are busy already.", Do: "Allow busy folders"},
	"skills_only":                      {Says: "Agents may use skills that aren't on your list.", Do: "Allow other skills"},
	"ci.rerun_failed_on_main":          {Says: "Mergepace will run main's failed tests again, once.", Do: "Let it run them"},
	"prompts.about_code":               {Says: "Agents will be told what Mergepace knows about your code.", Do: "Tell them"},
	"suggestions.apply":                {Says: "Mergepace will make some suggested changes without asking you.", Do: "Let it make them"},
	"suggestions.ranges":               {Says: "Mergepace may move these numbers further by itself.", Do: more},
	"branch_name":                      {Says: "Agents' branches will get other names.", Do: "Change the names"},
	"branch_types":                     {Says: "Agents' branches will get other names.", Do: "Change the names"},
	"usage_budgets":                    {Says: "Agents may use more tokens than now.", Do: more},
	"run_minutes":                      {Says: "An agent may run for longer.", Do: longer},
	"run_usage":                        {Says: "An agent may use more tokens in one run.", Do: more},
	"run_reviews":                      {Says: "A reviewer may review more in one run.", Do: more},
	"run_tasks":                        {Says: "An agent may take more tasks in one run.", Do: more},
	"review_rounds":                    {Says: "An agent may try again more often after a review.", Do: more},
	"quiet_hours":                      {Says: "Agents may start at more hours than now.", Do: "Allow more hours"},
	"biggest_task":                     {Says: "Agents may take bigger tasks.", Do: "Allow bigger tasks"},
	"plan_limit":                       {Says: "Agents may use more of your plan.", Do: more},
	"use_leftover":                     {Says: "Agents may use what is left of your plan before it resets.", Do: "Let them"},
	"agent_rules":                      {Says: "Agents will be told other rules than now.", Do: "Change the rules"},
	"references":                       {Says: "Agents will get other documents than now.", Do: "Change the documents"},
	"recovery.mode":                    {Says: "Mergepace will do more by itself when work gets stuck.", Do: letMore},
	"recovery.helper":                  {Says: "A helper will work out what to do when work gets stuck.", Do: "Let it help"},
	"recovery.after_minutes":           {Says: "Mergepace will step in sooner when work gets stuck.", Do: "Step in sooner"},
	"recovery.actions_a_day":           {Says: "Mergepace may act on stuck work more often each day.", Do: more},
	"recovery.checks_a_month":          {Says: "The helper may be asked more often each month.", Do: more},
	"app_errors.act":                   {Says: "Mergepace will do more by itself about your app's errors.", Do: letMore},
	"app_errors.helper_sees":           {Says: "The helper will see more of each error.", Do: "Show it more"},
	"app_errors.tasks_in":              {Says: "Tasks about errors will be made somewhere else.", Do: "Change the place"},
	"tasks.planner_tasks":              {Says: "Mergepace will write the planner's tasks itself.", Do: "Let Mergepace write them"},
	"must_read.not_received":           {Says: "Work may go on when an agent didn't get a must-read.", Do: "Let work go on"},
	"save_work":                        {Says: "Mergepace will save unfinished work in your repository.", Do: "Save it there"},
	"kinds":                            {Says: "Some kinds of work will get less review.", Do: "Ask for less review"},
	"mergepace_merges":                 {Says: "Mergepace will merge what your rules allow, without asking you.", Do: "Let Mergepace merge"},
	"merging.land":                     {Says: "Changes with no task will merge when they have a label.", Do: "Let them merge"},
	"merging.standalone_folders":       {Says: "New files in these folders may merge without the newest main.", Do: "Change the folders"},
	"merging.linked_folders":           {Says: "Changes in other folders may merge without the newest main.", Do: "Change the folders"},
	"planner_daily":                    {Says: "The planner may start more often each day.", Do: more},
	"improver_daily":                   {Says: "The improver may start more often each day.", Do: more},
	"planner_follow_up_tasks":          {Says: "The planner will make tasks from what reviewers noticed.", Do: "Let it make them"},
	"docs_tasks":                       {Says: "An agent will write docs after a merge.", Do: "Let it write docs"},
	"release_notes":                    {Says: "An agent will write release notes by itself.", Do: "Let it write them"},
	"sources.builtin":                  {Says: "Agents will take tasks from this list too.", Do: "Add these tasks"},
	"sources.webhook":                  {Says: "Agents will take tasks from your own tool too.", Do: "Add these tasks"},
	"ci.rerun_stopped_on_pulls":        {Says: "Mergepace will run tests that stopped by themselves again.", Do: "Let it run them"},
	"ci.rerun_reported_flaky_on_pulls": {Says: "Mergepace will run tests an agent calls random again.", Do: "Let it run them"},
	"flaky.issues":                     {Says: "Mergepace will make a task for each test that fails at random.", Do: "Let it make them"},
	"conflicts":                        {Says: "Mergepace will start a builder for each conflict.", Do: "Let it start them"},
	"branch_updates":                   {Says: "Mergepace will bring branches up to date by itself.", Do: "Let it update them"},
	"handoff.open_pull_request":        {Says: "Mergepace will open pull requests that agents can't open.", Do: "Let it open them"},
	"leftover_branches":                {Says: "Mergepace will delete agents' branches after their task ends, also work that never merged.", Do: "Let it delete them"},
	RemoveDocument:                     {Says: "Agents stop getting this document.", Do: "Remove it", Keep: "Keep the document"},
	ChangeDocument:                     {Says: "Agents will get this document differently than now.", Do: "Change it"},
	RemoveSkill:                        {Says: "Agents stop getting this skill.", Do: "Remove it", Keep: "Keep the skill"},
	RemoveRule:                         {Says: "Agents stop getting this rule, and Mergepace stops warning about it.", Do: "Remove it", Keep: "Keep it"},
	ChangeRule:                         {Says: "Agents will be told this rule differently than now.", Do: "Change the rule"},
	CheckedRule:                        {Says: "Changes this rule holds now may merge.", Do: "Change the rule", Keep: "Keep the rule"},
	OnlyKnown:                          {Says: "Agents you haven't accepted will get work too.", Do: "Let them work", Keep: "Keep it on"},
	Connection:                         {Says: "This connection may do more than now.", Do: letMore},
	Job:                                {Says: "This agent will do this job too.", Do: "Give it the job"},
	OneMerge:                           {Says: "This one change merges, though a rule holds it.", Do: "Let it merge"},
	Back:                               {Says: "Agents will do as much as before you went away.", Do: "Go back to before", Keep: "Keep it stricter"},
	Unlock:                             {Says: "Repositories may choose this for themselves again.", Do: "Unlock it", Keep: "Keep it locked"},
	Lock:                               {Says: "Every repository here will follow this choice.", Do: "Lock it", Keep: "Leave it open"},
	OnlyStricter:                       {Says: "Repositories here may only choose something stricter.", Do: "Allow only stricter"},
	NoBudget:                           {Says: "Agents may use tokens with no limit from this budget.", Do: "Remove the budget", Keep: "Keep the budget"},
	Alone:                              {Says: "Nobody else here can approve, so every change will wait.", Do: "Save anyway"},
}
