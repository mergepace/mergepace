package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/prompts"
	"github.com/mergepace/mergepace/internal/route"
	mpusage "github.com/mergepace/mergepace/internal/usage"
)

func newStartID() string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return "s-" + hex.EncodeToString(b)
}

// start runs one start on repo; tasks are the tasks of its one pull
// request (nil: not known). rule and task are what the peek said the
// start is for (a planner's or improver's; "" when it didn't say).
func (w *workCmd) start(ctx context.Context, repo string, prs []int, tasks *[]string, strong bool, labels *repoLabels, rule, task string) error {
	why := startWhy{rule: string(ownStartRule(w.key.Role, rule)), prs: prs, prTasks: tasks, labels: labels}
	body := map[string]string{"repo": repo, "start_id": newStartID(), "tier": w.top()}
	if why.rule == rule {
		// Mergepace records the start with this rule and task only if it
		// decides the same (#2535).
		why.task = task
		body["rule"], body["task"] = rule, task
	}
	var sk struct {
		Token   string `json:"token"`
		StartID string `json:"start_id"`
	}
	if _, err := w.call(ctx, "/api/v1/work/start-key", w.key.Token, body, &sk); err != nil {
		return err
	}
	tier := "standard"
	if strong {
		tier = "strong"
	}
	return w.runStartWhy(ctx, repo, sk.Token, sk.StartID, tier, why)
}

// ownStartRule is the rule of a start a worker with this role asks for
// itself (start_info doesn't know it): for a planner or improver, the
// rule the peek said (peek) when it is one of that role's, else the
// role's plain one.
func ownStartRule(role, peek string) dispatch.Rule {
	switch role {
	case "reviewer":
		return dispatch.RuleReview
	case "planner":
		switch r := dispatch.Rule(peek); r {
		case dispatch.RulePlanner, dispatch.RulePlan, dispatch.RuleIdea, dispatch.RuleFollowUps, dispatch.RuleRunway, dispatch.RulePaths:
			return r
		}
		return dispatch.RulePlanner
	case "improver":
		return dispatch.RuleImprover
	}
	return dispatch.RuleNewWork
}

// repoLabels are a repository's question, task and plan labels, as the
// peek answer reports them to a planner key (#2500).
type repoLabels struct {
	Question string `json:"question"`
	Task     string `json:"task"`
	Plan     string `json:"plan"`
	// Strong and Light: the tier labels; "" from an older server (the
	// text's defaults).
	Strong string `json:"strong"`
	Light  string `json:"light"`
	// SkipLimit is the planner skip limit; nil from an older server (the
	// text's default), 0 when the rule is off.
	SkipLimit *int `json:"skip_limit,omitempty"`
}

// noLabelsLine is the line for a planner start not run because Mergepace
// didn't say repo's labels; repo is cleaned (serverText).
func noLabelsLine(repo string) string {
	return fmt.Sprintf("Couldn't read the labels of %s; the planner waits for the next start.\n", serverText(repo))
}

// noQALine is the line for a QA start not run because Mergepace didn't
// say what to test; repo is cleaned (serverText).
func noQALine(repo string) string {
	return fmt.Sprintf("Couldn't read what to test for %s; the QA tester waits for the next start.\n", serverText(repo))
}

// noTriageLine is what a triage start whose start_info gave no text says:
// a triage agent's instructions come only from the server's start, never
// from the worker, so it runs nothing (fail closed).
func noTriageLine(repo string) string {
	return fmt.Sprintf("Couldn't read the triage instructions for %s: they come only from Mergepace's start, so the triage agent runs nothing and waits for the next start.\n", serverText(repo))
}

// noSecurityLine is what a security start whose start_info gave no text
// says: a security agent's instructions come only from the server's start,
// so it runs nothing (fail closed).
func noSecurityLine(repo string) string {
	return fmt.Sprintf("Couldn't read the security instructions for %s: they come only from Mergepace's start, so the security agent runs nothing and waits for the next start.\n", serverText(repo))
}

// startWhy is what the worker knows of why a start was made, before
// asking start_info.
type startWhy struct {
	rule   string // start_info's why.rule, when known without asking
	prs    []int
	reason string // Mergepace's own sentence, from the ack
	task   string
	// prTasks: for a review of one pull request, the tasks it closes, as
	// the offer or the peek said; nil when Mergepace didn't say.
	prTasks *[]string
	// lookup: the start was offered by Mergepace, so start_info knows it
	// and is asked.
	lookup bool
	// labels: for a planner start the worker made itself, the
	// repository's labels from the peek; nil when not known.
	labels *repoLabels
	// endSelf: no worker key ends the start key (CI sign-in), so it ends
	// itself when the start does.
	endSelf bool
}

// runStart runs one start whose start key is token, with a key Mergepace
// didn't make a start for (MERGEPACE_TOKEN in CI): start_info doesn't know
// it, so it takes new work.
func (w *workCmd) runStart(ctx context.Context, repo, token, startID string, prs []int, tier string) error {
	return w.runStartWhy(ctx, repo, token, startID, tier, startWhy{prs: prs})
}

// recoveryRole is the role and rule of a recovery start (launcher's
// RoleRecovery): a run that works out why work is stuck and answers once.
const recoveryRole = "recovery"

// startInfoAnswer is the part of GET /api/v1/starts/{start_id} (start_info)
// the worker reads.
type startInfoAnswer struct {
	Why struct {
		Rule string `json:"rule"`
		PR   int    `json:"pr"`
		Task string `json:"task"`
		// PRTasks: the tasks the pull request says it closes; nil when
		// start_info didn't say.
		PRTasks *[]string `json:"pr_tasks"`
	} `json:"why"`
	RoleText string `json:"role_text"`
	// Skills are the skills for the start's role (#175).
	Skills []startSkill `json:"skills"`
	// SkillsOnly is skills_only in force: start the agent with only these
	// skills where it can (#180).
	SkillsOnly bool `json:"skills_only"`
}

// startInfo asks start_info for the start, with its start key (which binds
// the start to that key, so the agent can still ask with it).
func (w *workCmd) startInfo(ctx context.Context, repo, token, startID string) (startInfoAnswer, error) {
	var a startInfoAnswer
	u := strings.TrimRight(w.key.Server, "/") + "/api/v1/starts/" + url.PathEscape(startID) + "?" + url.Values{"repo": {repo}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return a, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := w.client.Do(req)
	if err != nil {
		return a, fmt.Errorf("couldn't reach Mergepace at %s", w.key.Server)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return a, fmt.Errorf("start_info answered %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&a); err != nil {
		return a, err
	}
	return a, nil
}

// nextAnswer is next_task's answer, as the worker reads it.
type nextAnswer struct {
	Status       string `json:"status"`
	Instructions string `json:"instructions"`
	Task         *struct {
		Ref      string   `json:"ref"`
		Title    string   `json:"title"`
		URL      string   `json:"url"`
		Paths    []string `json:"paths"`
		Tier     string   `json:"tier"`
		Body     string   `json:"body"`
		DoneWhen string   `json:"done_when"`
		Source   string   `json:"source_name"`
	} `json:"task"`
	Lease *struct {
		ID      string    `json:"id"`
		Expires time.Time `json:"expires"`
	} `json:"lease"`
	// TaskFields are the task's other fields (what, how to check, not in
	// this task, design): outside text, passed to the agent as the claim's
	// own task text block has them.
	TaskFields *prompts.TaskFields `json:"task_fields"`
	// SavedBranch and SavePaths: where the run's edits are saved as it
	// goes, and which files may be (savework.go); none when saving is off.
	SavedBranch string   `json:"saved_branch"`
	SavePaths   []string `json:"save_paths"`
	// ResumeNote is what an earlier run left of the task, "" for none.
	ResumeNote string `json:"resume_note"`
	// ResumeStart is the start of that run, "" when Mergepace doesn't know
	// it: this computer may still have its folder (work_resume.go).
	ResumeStart string `json:"resume_start"`
}

// takesNewWork says whether a builder start with this why takes new work:
// then the worker takes the task first, so no agent runs for nothing.
func takesNewWork(rule string, pr int) bool {
	switch dispatch.Rule(rule) {
	case dispatch.RuleNewWork, dispatch.RuleFixMain:
		return true
	case "":
		return pr == 0
	}
	return false
}

// runStartWhy runs one start whose start key is token. The agent gets the
// role text start_info serves (internal/prompts) and why the start was
// made; a builder start for new work takes the task first and hands it
// over, body and done-when included.
func (w *workCmd) runStartWhy(ctx context.Context, repo, token, startID, tier string, why startWhy) (err error) {
	sk := struct{ Token, StartID string }{token, startID}
	// The start key always ends when this start does.
	w.mu.Lock()
	w.snaps = 0
	w.mu.Unlock()
	// A start key from a worker key is ended by it; one from CI sign-in
	// (no worker key here) ends itself. Giving a claim back doesn't end it,
	// so the agent can take its next task.
	// Ending the start gives its claims back too, after Mergepace saved a
	// branch the run pushed without handing back (handoff_ended.go), so
	// the run's task isn't given back first here (below).
	endsStart := w.key.Token != "" || why.endSelf
	// A builder fixing a pull request ends with its agent's last words, so
	// Mergepace can say why it ended without a fix or an answer (#6617).
	words := &endWords{}
	ctx = context.WithValue(ctx, endWordsKey{}, words)
	// The run's sign of life while it goes on (work_alive.go, #1861): its
	// agent ends when Mergepace answers that the task went to the next
	// agent. Stopped last, after the start's end below.
	ctx, aliveDone := w.keepAlive(ctx, sk.Token, w.name+"-"+sk.StartID, repo)
	defer func() {
		if aliveDone() {
			err = nil // ended on purpose: not an error of the agent
		}
	}()
	switch {
	case w.key.Token != "":
		defer func() { w.call(context.Background(), "/api/v1/work/end", w.key.Token, words.body(sk.Token), nil) }()
	case why.endSelf:
		defer func() { w.call(context.Background(), "/api/v1/work/end", sk.Token, words.body(sk.Token), nil) }()
	}
	agent := w.name + "-" + sk.StartID
	msg := prompts.Start{Repo: repo, Agent: agent, StartID: sk.StartID, Reason: why.reason, Rule: why.rule, Task: why.task}
	if len(why.prs) == 1 {
		msg.PR = why.prs[0]
	} else {
		msg.PRs = why.prs
	}
	var roleText string
	prTasks := why.prTasks
	if why.lookup {
		// start_info knows starts Mergepace made; one it doesn't know (a
		// key from MERGEPACE_TOKEN, an older server) goes by what the
		// worker was told.
		if a, ierr := w.startInfo(ctx, repo, sk.Token, sk.StartID); ierr == nil {
			roleText = a.RoleText
			ctx = withSkills(ctx, a.Skills)
			ctx = withSkillsOnly(ctx, a.SkillsOnly)
			msg.Rule = a.Why.Rule
			if a.Why.PR > 0 {
				if a.Why.PR != msg.PR {
					prTasks = nil // what the offer said was of another pull request
				}
				msg.PR, msg.PRs = a.Why.PR, nil
			}
			if a.Why.PRTasks != nil {
				prTasks = a.Why.PRTasks
			}
			if a.Why.Task != "" {
				msg.Task = a.Why.Task
			}
		}
	}
	words.check = w.key.Role == "builder" && checksSilentEnd(msg.Rule)
	if msg.Rule == "test" {
		// A launcher test: asking start_info was all it needed.
		fmt.Fprint(w.out, testStartLine(sk.StartID, repo))
		return nil
	}
	if msg.Rule == recoveryRole || w.key.Role == recoveryRole {
		// A recovery start (#171): its key only reads the case and
		// answers, and its text comes only from the server's start_info.
		if roleText == "" {
			fmt.Fprintf(w.out, "Start %s on %s is a recovery run, and start_info didn't answer: it ends without running the agent.\n", sk.StartID, repo)
			return nil
		}
		// It runs as role recovery whatever the worker's role: never a
		// builder's git access from Mergepace, never --open-pr.
		return w.runRole(ctx, recoveryRole, repo, agent, sk.Token, sk.StartID, tier, roleText+"\n\n"+prompts.StartMessage(msg), "", "")
	}
	if roleText == "" {
		switch w.key.Role {
		case "reviewer":
			roleText = prompts.Reviewer(repo)
		case "planner":
			if why.labels == nil {
				// The default labels may be the wrong ones: no planner
				// runs on a guess (fail closed).
				fmt.Fprint(w.out, noLabelsLine(repo))
				return nil
			}
			pl := prompts.PlannerLabels{Question: why.labels.Question, Task: why.labels.Task, Plan: why.labels.Plan,
				Strong: why.labels.Strong, Light: why.labels.Light}
			if why.labels.SkipLimit != nil {
				pl = pl.SkipLimitFor(*why.labels.SkipLimit)
			}
			roleText = prompts.PlannerFor(repo, pl, time.Time{}, nil)
		case "improver":
			roleText = prompts.Improving(repo, msg.Rule)
		case "qa":
			// The address comes from the server's start_info text; a
			// worker doesn't know it, so it asks the server.
			fmt.Fprint(w.out, noQALine(repo))
			return nil
		case "triage":
			// Never the builder text: a triage agent sorts outside issues
			// and its text comes only from the server's start.
			fmt.Fprint(w.out, noTriageLine(repo))
			return nil
		case "security":
			// Never the builder text: a security agent takes no tasks
			// and never approves; its text comes only from the server.
			fmt.Fprint(w.out, noSecurityLine(repo))
			return nil
		default:
			// A builder key, or a role an older server doesn't know: the
			// default question label.
			roleText = prompts.Builder(repo, "")
		}
	}
	if w.key.Role == "builder" {
		// This process's reviewer slots won't review what its builders
		// worked on (ownPRs).
		for _, pr := range append([]int{msg.PR}, msg.PRs...) {
			w.own.add(repo, pr, time.Now())
		}
		w.own.addTask(repo, msg.Task, time.Now())
	}
	if w.key.Role == "reviewer" && w.own.skipReview(repo, msg.PR, prTasks, time.Now()) {
		// A pull request one of this process's builder slots worked on, or
		// for a task one took (a new one: the offer named only its
		// number), or one whose tasks Mergepace didn't say while a builder
		// here took a task in the repository recently (fail closed). The
		// start is this key's now, so it ends without running the agent,
		// and the next offer of this pull request is left for another
		// worker.
		if prTasks != nil {
			w.own.add(repo, msg.PR, time.Now()) // known to be its builders': its next offers are left unconfirmed
		}
		fmt.Fprint(w.out, endedOwnLine(sk.StartID, repo, msg.PR, prTasks))
		return nil
	}
	if w.key.Role != "builder" || !takesNewWork(msg.Rule, msg.PR) {
		// A review, a planner start (it never takes tasks), or a builder
		// start for a pull request (merge it, fix what a review found or
		// what makes CI fail, a conflict): the agent does what the role
		// text says for it. A review that needs a strong agent runs on the
		// strong tier (Mergepace offers those only to a worker that serves
		// it).
		return w.runOne(ctx, repo, agent, sk.Token, sk.StartID, tier, roleText+"\n\n"+prompts.StartMessage(msg), msg.Task, "")
	}
	var res nextAnswer
	if _, err := w.call(ctx, "/api/v1/next", sk.Token, map[string]string{"repo": repo, "agent": agent}, &res); err != nil {
		return err
	}
	if res.Status != "assigned" || res.Task == nil || res.Lease == nil {
		return nil // taken meanwhile: the start ends at once
	}
	w.own.addTask(repo, res.Task.Ref, time.Now())
	tier = res.Task.Tier
	if tier == "" {
		tier = "standard"
	}
	msg.Given = givenTask(res)
	prompt := roleText + "\n\n" + prompts.StartMessage(msg)
	// Renew the claim while the agent runs; give it back after, unless the
	// agent did (the deferred end runs after this). Claims the agent took
	// itself and kept (a next task) are given back by that end: ending a
	// start key gives back its claims.
	rctx, stop := context.WithCancel(ctx)
	renewed := make(chan struct{})
	var released bool // a renewal found the claim given back: the agent did
	// A person stopped the run (#1020, #2723): the agent ends, once.
	actx, endAgent := context.WithCancel(ctx)
	defer endAgent()
	var stopped, limited atomic.Bool
	defer func() {
		stop()
		<-renewed // a renewal still on its way must not land after the release
		if !stopped.Load() {
			// An agent that ended at once gives its claim back as such, so
			// the task isn't counted against (#6509).
			w.releaseFast(sk.Token, words.giveBackWhy())
		}
		if released || stopped.Load() || endsStart {
			// Stopping a run gave its claims back already, and ending the
			// start (deferred above, so it runs after this) gives them back.
			return
		}
		// A run past its limit gives its task back here (below), so the
		// task goes back to the queue now rather than when its claim ends.
		rel := map[string]string{"lease_id": res.Lease.ID}
		if why := words.giveBackWhy(); why != "" {
			rel["why"] = why
		}
		code, rerr := w.call(context.Background(), "/api/v1/release", sk.Token, rel, nil)
		// 404: the agent gave it back already. Any other refusal, 401
		// included (the start key was stopped), leaves the claim held
		// until it expires, so it is reported.
		if rerr != nil && code != http.StatusNotFound && err == nil {
			err = fmt.Errorf("giving the task back: %w", rerr)
		}
	}()
	go func() {
		defer close(renewed)
		released = w.renewUntilStopped(rctx, sk.Token, res.Lease.ID, max(time.Until(res.Lease.Expires)/3, renewMin), func(why renewStop) {
			switch why {
			case renewStopped:
				if stopped.CompareAndSwap(false, true) {
					fmt.Fprintf(w.out, "A person stopped %s on %s, so Mergepace ended the agent. Its claims were given back; the worker goes on with the next task.\n", serverText(agent), serverText(repo))
					endAgent()
				}
			case renewRunLimit:
				// Its claim isn't renewed and ends at its time: the agent
				// ends now, so it can't go on changing the task's files once
				// another builder may take them (#2873).
				if limited.CompareAndSwap(false, true) {
					fmt.Fprintf(w.out, "This run of %s on %s reached its limit, so Mergepace ended the agent: the task goes back to the queue. The worker goes on with the next task.\n", serverText(agent), serverText(repo))
					endAgent()
				}
			case renewNoLongerNeeded:
				if limited.CompareAndSwap(false, true) {
					fmt.Fprintf(w.out, "The work of %s on %s is no longer needed, so Mergepace ended the agent. The worker goes on with the next task.\n", serverText(agent), serverText(repo))
					endAgent()
				}
			}
		})
	}()
	actx = withSaveClaim(actx, res.SavedBranch, res.SavePaths)
	actx = withResume(actx, resumeRun{last: res.ResumeStart, over: func() bool { return stopped.Load() || limited.Load() }})
	err = w.runOne(withClaim(actx, res.Lease.ID), repo, agent, sk.Token, sk.StartID, tier, prompt, res.Task.Ref, res.Task.Title)
	if stopped.Load() || limited.Load() {
		return nil // ended on purpose: not an error of the agent
	}
	return err
}

// endWords is what a start's end sends besides its key (#6617): for a
// builder fixing a pull request (check), the end of its agent's final
// message (last), cleaned on this machine with the run's keys and anything
// like a secret hidden (launcher.LastWords). Mergepace checks whether the
// run pushed or answered and, if not, posts the words on the pull request.
type endWords struct {
	check bool
	last  string
	// inPlace are the skills this start's worker put in place, with the
	// version served (docs/design/mustread, "How an agent gets it").
	inPlace []inPlaceSkill
}

// inPlaceSkill is one skill put in place for a start, as /api/v1/work/end
// takes it.
type inPlaceSkill struct {
	ID      int64  `json:"id"`
	Version string `json:"version"`
}

// addInPlace notes a skill put in place (nil e: nothing to note).
func (e *endWords) addInPlace(id int64, version string) {
	if e != nil && id > 0 && version != "" {
		e.inPlace = append(e.inPlace, inPlaceSkill{ID: id, Version: version})
	}
}

// endWordsKey carries a start's *endWords to runOne.
type endWordsKey struct{}

// body is /api/v1/work/end's body for start key token.
func (e *endWords) body(token string) map[string]any {
	b := map[string]any{"token": token}
	if e.check {
		b["check_silent"], b["last_words"] = true, e.last
	}
	if len(e.inPlace) > 0 {
		b["skills_in_place"] = e.inPlace
	}
	return b
}

// giveBackWhy is the agent's last words (one line already, cleaned by
// launcher.LastWords) as release's why (#82), cut to the server's limit in
// bytes (route.MaxGiveBackWhy) on a character boundary. "" for none.
func (e *endWords) giveBackWhy() string {
	why := strings.TrimSpace(e.last)
	for len(why) > route.MaxGiveBackWhy {
		_, n := utf8.DecodeLastRuneInString(why)
		why = strings.TrimSpace(why[:len(why)-n])
	}
	return why
}

// checksSilentEnd reports whether a builder start of rule ends with its
// last words: one fixing a review's requested changes or failing CI.
func checksSilentEnd(rule string) bool {
	switch dispatch.Rule(rule) {
	case dispatch.RuleChanges, dispatch.RuleCIFailing:
		return true
	}
	return false
}

// startLine is the line a run begins with. The repository, tier and start
// ID come from the server, so they are cleaned (serverText): they can't
// move the cursor or change colours in the terminal.
func startLine(agent, repo, tier, startID string) string {
	return fmt.Sprintf("Starting %s on %s (%s, start %s).\n", agent, serverText(repo), serverText(tier), serverText(startID))
}

// testStartLine is the line for a launcher test's start, which runs
// nothing. The start ID and repository come from the server, so they are
// cleaned (serverText).
func testStartLine(startID, repo string) string {
	return fmt.Sprintf("Start %s on %s was a test: nothing to run.\n", serverText(startID), serverText(repo))
}

// endedOwnLine is the line for a reviewer start ended without running the
// agent, because a builder here worked on repo#pr (ownWhy). The start ID
// and repository come from the server, so they are cleaned (serverText).
func endedOwnLine(startID, repo string, pr int, tasks *[]string) string {
	return fmt.Sprintf("Ended start %s without running the agent: %s, so another worker reviews it.\n", serverText(startID), ownWhy(repo, pr, tasks))
}

// leftReviewLine is the line for a review offer of repo#pr left to another
// worker, because a builder here worked on it (ownWhy); repo is cleaned
// there.
func leftReviewLine(repo string, pr int, tasks *[]string) string {
	return fmt.Sprintf("Left the review of %s to another worker.\n", ownWhy(repo, pr, tasks))
}

// renew renews the claim every (a third of its length) until ctx ends. It
// reports whether the claim was found given back (renewing it answered
// 404: the agent gave it back), and then stops renewing. When Mergepace
// answers that a person stopped the run, it calls stopped and stops too.

// runOne runs the agent once with only the start key in its environment.
// The task text comes on stdin (for "any command") and in the file
// MERGEPACE_PROMPT_FILE names. With --open-pr, a builder run that exits 0
// has its branch pushed and its pull request opened after (work_openpr.go);
// title is the task's, when known.
func (w *workCmd) runOne(ctx context.Context, repo, agent, token, startID, tier, prompt, task, title string) error {
	return w.runRole(ctx, w.key.Role, repo, agent, token, startID, tier, prompt, task, title)
}

// runRole is runOne for a run of role, which may differ from the worker
// key's: a recovery start (#171) runs as role recovery on any worker, so it
// gets no git access from Mergepace, opens no pull request and reports its
// usage as recovery.
func (w *workCmd) runRole(ctx context.Context, role, repo, agent, token, startID, tier, prompt, task, title string) error {
	// The folder and session of the run that stopped on this task, when
	// this computer has them (work_resume.go).
	fresh, asked := withoutLast(ctx), prompt
	dir, was := w.takeKept(ctx, repo, time.Now())
	resumed := dir != ""
	if resumed {
		prompt += resumedLine
	}
	vars := map[string]string{
		"MERGEPACE_URL": w.key.Server, "MERGEPACE_TOKEN": token, "MERGEPACE_START_ID": startID,
		"MERGEPACE_TIER": tier, "MERGEPACE_REPO": repo, "MERGEPACE_AGENT": agent,
	}
	// Every run's Mergepace tools are the mergepace command, with the
	// start key above (#6587): the agent's own settings may bring a
	// Mergepace connector that acts as the person, which the adapter's
	// variables turn off where the agent allows it.
	prompt += commandsLine + w.folderLine(repo)
	for k, v := range agentpkg.RunEnv(w.adapter()) {
		vars[k] = v
	}
	if w.runAs == "" {
		// The mergepace the run calls is this one (an agent user's runner
		// puts its own folder on PATH itself, runAgentRun).
		vars["PATH"] = agentPath(os.Executable, os.Getenv("PATH"))
	}
	if w.runAs == "" && role == "builder" && w.key.Token != "" {
		// Git access from Mergepace for this run (#6510); a CI job (no
		// worker key) has its own. It can push but not open the pull
		// request, so the run hands its branch back (handOffLine).
		if env := runGitAccess(ctx, w.client, w.key.Server, token, repo, vars, w.out); env != nil {
			ctx, prompt = withGitEnv(ctx, env), prompt+handOffLine
		}
	}
	argv, stdin, limitLine := w.argvSkills(ctx, role, tier, prompt)
	if resumed {
		argv, limitLine = w.resumer().Resume(argv), limitLine+resumeLineFor(was.Start)
	}
	var pr *prRequest
	if w.openPR != "" && role == "builder" {
		pr = &prRequest{repo: repo, startID: startID, task: task, title: title, command: w.openPR}
	}
	var ended error // how the run ended, for its folder
	fmt.Fprint(w.out, startLine(w.agent, repo, tier, startID), limitLine)
	rctx := ctx
	if w.runAs != "" {
		// As the role's agent user (#654): the runner makes the start's
		// folder in that user's own cache folder, and sudo passes on only
		// the start's variables.
		// The runner writes the task file and, with --open-pr, opens
		// the pull request as that user, with its own git sign-in.
		argv = w.agentRunArgv(ctx, role, repo, startID, argv, pr)
		rctx = withSudo(ctx)
		if w.keyEnv != "" {
			// The key, read now so a changed one is used, goes first on
			// the runner's input (runAgentRun); never in a log line.
			key := os.Getenv(w.keyEnv)
			if !okAgentKey(key) {
				return fmt.Errorf("%s isn't set any more, so the agent has no API key: set it again and restart mergepace work", w.keyEnv)
			}
			stdin = key + "\n" + stdin
		}
	} else {
		// A fresh folder for this start alone, removed after, so starts
		// running at once never edit the same files.
		// A run that is interrupted leaves it for the one that goes on.
		if !resumed {
			var err error
			if dir, err = w.startDir(ctx, repo, startID); err != nil {
				return err
			}
		}
		defer func() { w.endDir(ctx, dir, repo, startID, was, ended, time.Now()) }()
		// Commits that carry no computer's own address (#1904).
		ctx = withAuthor(ctx, os.Environ(), vars, dir, authorName(w.adapter()))
		writeRunName(dir, agent, startID)
		if sk, _ := ctx.Value(skillsKey{}).([]startSkill); role != recoveryRole {
			// The role's skills, until the run ends (#175).
			defer w.putSkills(ctx, dir, repo, token, sk, w.out)()
		}
		pf, err := writePromptFile(dir, prompt)
		if err != nil {
			return err
		}
		defer os.Remove(pf)
		vars["MERGEPACE_PROMPT_FILE"] = pf
		rctx = withDir(ctx, dir)
	}
	env := agentEnv(os.Environ(), vars)
	rctx, cancel := context.WithTimeout(rctx, workRun)
	defer cancel()
	var out io.Writer = os.Stdout
	tail := &tailBuf{max: failTailMax}
	errs := &tailBuf{max: failTailMax}
	rctx = withErrors(rctx, errs)
	out = io.MultiWriter(os.Stdout, tail) // to say why an agent that ends at once did, and what it was refused
	if col := w.collector(); col != nil {
		w.mu.Lock()
		defer func() { w.mu.Lock(); w.cur = nil; w.mu.Unlock() }()
		w.cur = &runUsage{col: col, token: token, base: mpusage.Report{Repo: repo, StartID: startID, Agent: agent, Role: role, Task: task}}
		w.mu.Unlock()
		out = io.MultiWriter(out, col)
	}
	endSave := startSaving(rctx, dir, startID, env)
	began := time.Now()
	err := w.run(rctx, argv, env, stdin, out)
	if resumed && err != nil && time.Since(began) < resumeFailFast && ctx.Err() == nil && w.claimHeld(ctx, token, claimOf(ctx)) {
		// Its session is gone, or can't go on. Nothing was done here, so
		// nothing is saved: the fresh folder's saves go to the same branch.
		cancel()
		fmt.Fprint(w.out, resumeFailedLine)
		if err = w.runRole(fresh, role, repo, agent, token, startID, tier, asked, task, title); w.fastEnd {
			ended = err // the agent can't run at all now: the folder waits
		}
		return err
	}
	ended = err
	endSave(rctx, err)
	end := "done"
	if err != nil {
		end = "error"
	}
	said := w.said(tail.String(), errs.String(), err)
	if ew, _ := ctx.Value(endWordsKey{}).(*endWords); ew != nil {
		// Kept for every run: the end sends it for a fix run (check), and a
		// give-back without a pull request says it as its why (#82).
		ew.last = launcher.LastWords(said, token, w.key.Token)
	}
	if w.refusedTools(ctx, token, tail.String()) || w.fastEnded(ctx, token, time.Since(began), err, tail.String(), launcher.LastWords(said, token, w.key.Token)) {
		end = endFast // refused Mergepace's tools: no try for the task
	}
	// The final report goes out even when --max-minutes stopped the agent.
	if r, ok := w.sendUsage(context.WithoutCancel(ctx), "final", end); ok {
		fmt.Fprint(w.out, creditLine(r))
	}
	if err != nil {
		return fmt.Errorf("the agent ended with an error: %w", err)
	}
	if pr != nil && dir != "" {
		return openPR(ctx, dir, *pr, w.out)
	}
	return nil
}

// agentEnv is base without any MERGEPACE_ variable (so the worker key or
// another token never reaches the agent) and without what a CI job asks
// for identity tokens with (so the agent can't get one), plus set.
func agentEnv(base []string, set map[string]string) []string {
	drop := ciTokenEnv()
	var out []string
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(strings.ToUpper(kv), "MERGEPACE_") || containsFold(drop, name) {
			continue
		}
		out = append(out, kv)
	}
	for k, v := range set {
		out = append(out, k+"="+v)
	}
	return out
}

// agentPath is path with the folder of the mergepace binary running
// (self) first, so `mergepace` in an agent's run is this one, with the
// commands the start text names (#6587). path as it is when self can't
// say.
func agentPath(self func() (string, error), path string) string {
	exe, err := self()
	if err != nil || exe == "" {
		return path
	}
	if path == "" {
		return filepath.Dir(exe)
	}
	return filepath.Dir(exe) + string(os.PathListSeparator) + path
}

func runAgent(ctx context.Context, argv []string, env []string, stdin string, out io.Writer) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = env
	if d, _ := ctx.Value(dirKey{}).(string); d != "" {
		cmd.Dir = d
	}
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stdout, cmd.Stderr = out, errorOutput(ctx)
	// The agent runs in its own process group (tree on Windows), and the
	// whole of it is stopped when ctx ends (work_unix.go, work_windows.go).
	stopTree(cmd)
	if throughSudo(ctx) {
		// The agent runs as another user, whom the worker may not signal:
		// sudo passes SIGTERM on to the runner, which stops the agent's
		// tree (runAgentRun).
		cmd.Cancel = func() error {
			if saving(ctx) {
				// The runner saves the run's last edits before it ends.
				// Set here, so a run that ends by itself isn't waited
				// for longer (WaitDelay is read after Cancel).
				cmd.WaitDelay = lastSaveWait
			}
			return cmd.Process.Signal(syscall.SIGTERM)
		}
	}
	// Without a bound, a subprocess that inherited the output pipe keeps Wait blocked after the agent is killed.
	cmd.WaitDelay = 10 * time.Second
	return cmd.Run()
}

// writeRunName saves the run's agent name and start ID in the start's clone
// (.git/mergepace-agent, never committed), where the usage hook reads them
// (#83). The worker writes it, not the agent: Claude Code refuses to write
// under .git. No clone, no file: the hook then sends no name, as before.
func writeRunName(dir, agent, startID string) {
	gd := filepath.Join(dir, ".git")
	if st, err := os.Stat(gd); err != nil || !st.IsDir() || agent == "" {
		return
	}
	text := "agent=" + cleanName(agent) + "\n"
	if startID != "" {
		text += "start_id=" + cleanName(startID) + "\n"
	}
	_ = os.WriteFile(filepath.Join(gd, "mergepace-agent"), []byte(text), 0o600)
}

// givenTask is what the agent's start message says of the task res gave.
func givenTask(res nextAnswer) *prompts.Given {
	t := res.Task
	g := &prompts.Given{Ref: t.Ref, Source: t.Source, Title: t.Title, URL: t.URL, Body: t.Body, DoneWhen: t.DoneWhen, Paths: t.Paths,
		Instructions: res.Instructions, Resume: res.ResumeNote, ClaimID: res.Lease.ID}
	if res.TaskFields != nil {
		// The fields already hold the body and done-when, read from the
		// task's text: not twice.
		g.Fields, g.Body, g.DoneWhen = *res.TaskFields, "", ""
	}
	return g
}
