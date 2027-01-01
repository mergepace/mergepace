package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/par"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// SetupApp lists the repositories the GitHub App is installed on
// (*ghapp.App).
type SetupApp interface {
	InstalledRepos(ctx context.Context) ([]string, error)
}

// HookHealth sums up the app hook's newest deliveries for one repository
// (*ghapp.Hook): the last one Mergepace accepted and today's failures.
type HookHealth interface {
	Health(ctx context.Context, repoID int64, now time.Time) (last time.Time, failedToday int, err error)
}

// KnownPull is what Mergepace already knows of one open pull request from
// its Router and merge checks.
type KnownPull struct {
	Number   int
	Head     string // the head commit the merge check read
	Conflict bool   // the merge check saw a conflict with the base branch
	Tests    bool   // CI ran on its head: a check besides Mergepace's own
}

// KnownPulls gives what Mergepace already read about repo's open pull
// requests, when it is fresh: the Router's open pull requests and each
// one's recent merge-check answer. complete is true only when every open
// pull request has such an answer (and there are no more than
// setupcheck.ConflictsMax); otherwise pulls holds those that have one,
// and the reader reads the rest (readConflicts). It never calls GitHub.
type KnownPulls interface {
	KnownPulls(repo string) (pulls []KnownPull, complete bool)
}

// setupPulls is how many recent pull requests are looked at for tests.
const setupPulls = 10

// setupReadsAtOnce is how many pull requests' reads one Setup check makes
// at once.
const setupReadsAtOnce = 4

// SetupReader reads the Setup checklist's facts from GitHub. It is the
// GitHub side of setupcheck.Host. One check of a repository makes at most
// about 55 requests: the repository, the open pull requests and each of the
// newest 30's merge state (setupcheck.ConflictsMax), the last 10 pull requests and each
// one's check runs, Dependabot alerts, the task label and its open
// issues, the question label (unless it is the task label), and the branch rules (up to 2, and 2 more for who may bypass
// Mergepace's own rule once its check is required); with a merge queue
// set, the workflow files too, once per head (at most 30, QueueCI); the installed repositories and
// the hook's deliveries are shared by every repository (cached for 5
// minutes and 1 minute).
type SetupReader struct {
	Client *Client
	App    SetupApp
	Hook   HookHealth // optional: without it the "reaches Mergepace" row is unknown
	AppID  int64      // Mergepace's GitHub App; its own check is left out of "tests"
	// Known, optional, gives the open pull requests Mergepace already read
	// (the Router's, the merge checks'): the pull request and conflict rows
	// are filled from them without a GitHub read when they are fresh.
	Known KnownPulls
	// QueueCI, optional, answers whether the repository's CI runs on its
	// merge queue's event (#4790), and QueueEvent names that event while
	// the repository's merge.queue names a queue (on false otherwise). The
	// workflow files are read only then, and only at a head not checked
	// yet: the answer is saved for the page to read (WorkflowEvents.Known).
	QueueCI    *WorkflowEvents
	QueueEvent func(repo string) (event string, on bool)
}

var (
	_ setupcheck.Host  = (*SetupReader)(nil)
	_ codehost.Planner = (*SetupReader)(nil)
)

// PlanNeeded names the GitHub plans that allow required checks on a
// private repository, to finish "It needs …" on the Setup page.
const PlanNeeded = "GitHub Team for an organization, or GitHub Pro for a personal account"

// Plan names the plans that allow required checks on a private
// repository (PlanNeeded).
func (r *SetupReader) Plan() string { return PlanNeeded }

// Name returns "GitHub".
func (r *SetupReader) Name() string { return "GitHub" }

// Repos lists the repositories the app is installed on.
func (r *SetupReader) Repos(ctx context.Context) ([]string, error) {
	return r.App.InstalledRepos(ctx)
}

// Read fills f with what GitHub says about repo. Each fact is read on its
// own: one that fails stays unknown and the others are still read. The
// error lists what couldn't be read.
//
// Its calls count as "setup checks" and run at Background priority, unless
// the caller already named itself (a person's "Check again" keeps its own
// name and priority).
func (r *SetupReader) Read(ctx context.Context, repo string, f *setupcheck.Facts) error {
	if integration.CallerOf(ctx) == "other" {
		ctx = integration.WithPriority(integration.WithCaller(ctx, "setup checks"), integration.Background)
	}
	f.PlanNeeded = codehost.PlanNeeded(r)
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !ValidRepo(owner, name) {
		return fmt.Errorf("setup facts: %q isn't owner/name", repo)
	}
	repos, err := r.App.InstalledRepos(ctx)
	if err != nil {
		return fmt.Errorf("setup facts: installed repositories: %w", err)
	}
	listed := false
	for _, x := range repos {
		if strings.EqualFold(x, repo) {
			listed = true
			owner, name, _ = strings.Cut(x, "/") // as the app lists it
			break
		}
	}
	if !listed {
		f.Installed = setupcheck.No
		return nil // nothing else can be read
	}
	var info struct {
		ID            int64  `json:"id"`
		DefaultBranch string `json:"default_branch"`
	}
	if err := r.Client.get(ctx, repoPath(owner, name), &info); err != nil {
		var ge *Error
		if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
			f.Installed = setupcheck.No
			return nil
		}
		return fmt.Errorf("setup facts: repository: %w", err)
	}
	f.Installed = setupcheck.Yes
	f.Branch = info.DefaultBranch

	var problems []string
	note := func(what string, err error) {
		if err != nil {
			problems = append(problems, what+": "+err.Error())
		}
	}
	known, complete := r.known(owner + "/" + name)
	// The facts below don't wait on each other: they are read at once,
	// each filling its own fields of f, and what couldn't be read is
	// listed in this order. The question label may reuse the task label's
	// answer, and who may bypass the rule is read only once it is
	// required, so each follows the read it needs.
	type fact struct {
		what string
		read func(context.Context) error
	}
	var facts []fact
	if !r.pullsFromKnown(known, complete, f) {
		facts = append(facts, fact{"pull requests", func(ctx context.Context) error { return r.readPulls(ctx, owner, name, f) }})
	}
	if complete {
		n := 0
		for _, p := range known {
			if p.Conflict {
				n++
			}
		}
		f.Conflicts, f.ConflictsMore = setupcheck.Count(n), false
	} else {
		facts = append(facts, fact{"merge conflicts", func(ctx context.Context) error { return r.readConflicts(ctx, owner, name, known, f) }})
	}
	facts = append(facts,
		fact{"alerts", func(ctx context.Context) error { return r.readAlerts(ctx, owner, name, f) }},
		fact{"task label", func(ctx context.Context) error { return r.readLabel(ctx, owner, name, f) }},
		fact{"question label", func(ctx context.Context) error { return r.readQuestionLabel(ctx, owner, name, f) }},
		fact{"webhook deliveries", func(ctx context.Context) error { return r.readHook(ctx, info.ID, f) }},
		fact{"branch rules", func(ctx context.Context) error { return r.readRequire(ctx, owner, name, f) }},
	)
	if r.QueueCI != nil && r.QueueEvent != nil {
		if event, on := r.QueueEvent(owner + "/" + name); on {
			facts = append(facts, fact{"whether CI runs on the merge queue", func(ctx context.Context) error {
				_, err := r.QueueCI.Check(ctx, owner+"/"+name, event)
				return err
			}})
		}
	}
	errs := make([]error, len(facts))
	var after []error // who may bypass the rule
	var wg sync.WaitGroup
	for i, fc := range facts {
		if fc.what == "question label" {
			continue // after the task label's
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = fc.read(ctx)
			switch fc.what {
			case "task label":
				errs[i+1] = facts[i+1].read(ctx)
			case "branch rules":
				if f.Require == setupcheck.Required {
					after = append(after, r.readBypass(ctx, owner, name, f))
				}
			}
		}()
	}
	wg.Wait()
	for i, fc := range facts {
		note(fc.what, errs[i])
	}
	for _, err := range after {
		note("who may bypass the rule", err)
	}
	if len(problems) > 0 {
		return errors.New("setup facts: " + strings.Join(problems, "; "))
	}
	return nil
}

// known is what Known says about repo; nothing complete without it.
func (r *SetupReader) known(repo string) ([]KnownPull, bool) {
	if r.Known == nil {
		return nil, false
	}
	pulls, complete := r.Known.KnownPulls(repo)
	if len(pulls) > setupcheck.ConflictsMax {
		return pulls, false
	}
	return pulls, complete
}

// pullsFromKnown fills f's pull requests from the open ones Mergepace
// already read, when that shows tests: it says false (read them as
// before) when it can't show that, since "no tests" is only said after
// reading the code host.
func (r *SetupReader) pullsFromKnown(known []KnownPull, complete bool, f *setupcheck.Facts) bool {
	if !complete {
		return false
	}
	var out []setupcheck.Pull
	tests := false
	for _, p := range known {
		if p.Tests {
			tests = true
			// Only the fact that a check besides Mergepace's ran counts.
			out = append(out, setupcheck.Pull{Checks: []string{"CI"}})
		} else {
			out = append(out, setupcheck.Pull{})
		}
	}
	if !tests {
		return false
	}
	f.Pulls, f.PullsRead = out, true
	return true
}

// readPulls reads the checks (check runs and commit statuses) on the last pull requests' head commits,
// leaving out Mergepace's own check. Seeing that check also shows that
// GitHub accepts it, when Mergepace hasn't posted since starting.
func (r *SetupReader) readPulls(ctx context.Context, owner, name string, f *setupcheck.Facts) error {
	var pulls []PullRequest
	path := fmt.Sprintf("%s/pulls?state=all&sort=created&direction=desc&per_page=%d", repoPath(owner, name), setupPulls)
	if err := r.Client.get(ctx, path, &pulls); err != nil {
		return err
	}
	if len(pulls) > setupPulls {
		pulls = pulls[:setupPulls]
	}
	pulls = slices.DeleteFunc(pulls, func(p PullRequest) bool { return p.Head.SHA == "" })
	// Each pull request's checks are read at once with a few others'
	// (setupReadsAtOnce), and taken in the list's order: the first that
	// fails fails the row, as when they were read one after another.
	out := make([]setupcheck.Pull, len(pulls))
	ourAt := make([]bool, len(pulls))
	errs := par.Each(ctx, len(pulls), setupReadsAtOnce, func(ctx context.Context, i int) error {
		p := pulls[i]
		var runs struct {
			CheckRuns []struct {
				Name string `json:"name"`
				App  struct {
					ID int64 `json:"id"`
				} `json:"app"`
			} `json:"check_runs"`
		}
		if err := r.Client.get(ctx, fmt.Sprintf("%s/commits/%s/check-runs?per_page=100&filter=latest", repoPath(owner, name), url.PathEscape(p.Head.SHA)), &runs); err != nil {
			return err
		}
		var pull setupcheck.Pull
		for _, c := range runs.CheckRuns {
			// AppID 0 means no App is set: any check of that name counts as ours
			// (pinned by TestAppIDZeroMeansNoApp).
			if c.Name == f.CheckName && (r.AppID == 0 || c.App.ID == r.AppID) {
				ourAt[i] = true
				continue
			}
			pull.Checks = append(pull.Checks, c.Name)
		}
		// CI such as Jenkins or Buildkite posts commit statuses, not check
		// runs: their contexts count as checks too.
		var st struct {
			Statuses []struct {
				Context string `json:"context"`
			} `json:"statuses"`
		}
		if err := r.Client.get(ctx, fmt.Sprintf("%s/commits/%s/status?per_page=100", repoPath(owner, name), url.PathEscape(p.Head.SHA)), &st); err != nil && !NoAccess(err) {
			return err // refused (Commit statuses not given): no statuses, the check runs still count
		}
		for _, s := range st.Statuses {
			if s.Context != "" && !slices.Contains(pull.Checks, s.Context) {
				pull.Checks = append(pull.Checks, s.Context)
			}
		}
		out[i] = pull
		return nil
	})
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	ours := slices.Contains(ourAt, true)
	f.Pulls, f.PullsRead = out, true
	if ours && f.CanPostCheck == setupcheck.NotRead {
		f.CanPostCheck = setupcheck.Yes
	}
	return nil
}

// readConflicts counts the open pull requests GitHub says can't merge
// because of conflicts, among the newest setupcheck.ConflictsMax (one list
// and one read each). A pull request whose answer isn't worked out yet
// (mergeable null) counts as no conflict and makes the count "may be more";
// so does having more open pull requests than that. A read that fails
// leaves the count unknown. One that Mergepace's merge check read lately
// at the head listed (known) isn't read again; the rest are read a few at
// once (setupReadsAtOnce).
func (r *SetupReader) readConflicts(ctx context.Context, owner, name string, known []KnownPull, f *setupcheck.Facts) error {
	var pulls []PullRequest
	path := fmt.Sprintf("%s/pulls?state=open&sort=created&direction=desc&per_page=%d", repoPath(owner, name), setupcheck.ConflictsMax+1)
	if err := r.Client.get(ctx, path, &pulls); err != nil {
		return err
	}
	more := len(pulls) > setupcheck.ConflictsMax
	if more {
		pulls = pulls[:setupcheck.ConflictsMax]
	}
	byNumber := map[int]KnownPull{}
	for _, k := range known {
		byNumber[k.Number] = k
	}
	mergeable := make([]*bool, len(pulls))
	errs := par.Each(ctx, len(pulls), setupReadsAtOnce, func(ctx context.Context, i int) error {
		p := pulls[i]
		if k, ok := byNumber[p.Number]; ok && k.Head != "" && k.Head == p.Head.SHA {
			mergeable[i] = new(!k.Conflict)
			return nil
		}
		d, err := r.Client.GetPull(ctx, owner, name, p.Number)
		mergeable[i] = d.Mergeable
		return err
	})
	n := 0
	for i := range pulls {
		if errs[i] != nil {
			return errs[i]
		}
		switch m := mergeable[i]; {
		case m == nil:
			more = true
		case !*m:
			n++
		}
	}
	f.Conflicts, f.ConflictsMore = setupcheck.Count(n), more
	return nil
}

// readAlerts reads whether Dependabot alerts can be read, and how many are
// open (one page: at most AlertsCountMax counted), kept per repository
// with the merge decision's answer (alertcount.go).
func (r *SetupReader) readAlerts(ctx context.Context, owner, name string, f *setupcheck.Facts) error {
	f.AlertSource = "Dependabot"
	n, noAccess, err := r.Client.openAlerts(ctx, owner, name, "dependabot", setupcheck.AlertsCountMax)
	switch {
	case err != nil:
		return err
	case noAccess:
		f.Alerts = setupcheck.No // turned off, or not given to the app
		return nil
	}
	f.Alerts, f.OpenAlerts = setupcheck.Yes, n
	return nil
}

// readLabel reads whether the task label exists and how many open issues
// (not pull requests) carry it (one page: at most 100 counted).
func (r *SetupReader) readLabel(ctx context.Context, owner, name string, f *setupcheck.Facts) error {
	label := strings.TrimSpace(f.TaskLabel)
	if label == "" {
		return errors.New("no task label set")
	}
	var l struct {
		Name string `json:"name"`
	}
	err := r.Client.get(ctx, repoPath(owner, name)+"/labels/"+url.PathEscape(label), &l)
	var ge *Error
	switch {
	case errors.As(err, &ge) && ge.Status == http.StatusNotFound:
		f.LabelExists, f.Labelled = setupcheck.No, setupcheck.Count(0)
		return nil
	case err != nil:
		return err
	}
	f.LabelExists = setupcheck.Yes
	var issues []Issue
	if err := r.Client.get(ctx, fmt.Sprintf("%s/issues?state=open&labels=%s&per_page=100", repoPath(owner, name), url.QueryEscape(label)), &issues); err != nil {
		return err
	}
	n := 0
	for _, i := range issues {
		if i.PullRequest == nil {
			n++
		}
	}
	f.Labelled = setupcheck.Count(n)
	return nil
}

// readQuestionLabel reads whether the question label exists, when one is
// set. When it is the task label, readLabel's answer is used: no second
// read.
func (r *SetupReader) readQuestionLabel(ctx context.Context, owner, name string, f *setupcheck.Facts) error {
	label := strings.TrimSpace(f.QuestionLabel)
	switch {
	case label == "":
		return nil
	case strings.EqualFold(label, strings.TrimSpace(f.TaskLabel)):
		f.QuestionExists = f.LabelExists
		return nil
	}
	var l struct {
		Name string `json:"name"`
	}
	err := r.Client.get(ctx, repoPath(owner, name)+"/labels/"+url.PathEscape(label), &l)
	var ge *Error
	switch {
	case errors.As(err, &ge) && ge.Status == http.StatusNotFound:
		f.QuestionExists = setupcheck.No
		return nil
	case err != nil:
		return err
	}
	f.QuestionExists = setupcheck.Yes
	return nil
}

// readHook sums up the hook's newest deliveries for this repository: the
// last one accepted, and today's failures.
func (r *SetupReader) readHook(ctx context.Context, repoID int64, f *setupcheck.Facts) error {
	if r.Hook == nil {
		return nil
	}
	last, failed, err := r.Hook.Health(ctx, repoID, f.Now)
	if err != nil {
		return err
	}
	if last.After(f.LastEvent) {
		f.LastEvent = last
	}
	f.FailedToday = setupcheck.Count(failed)
	if f.LastEvent.IsZero() {
		// Nothing about this repository: whether anything arrives at all,
		// from the same list. It is kept, so this is no other read.
		if f.Reached, _, err = r.Hook.Health(ctx, 0, f.Now); err != nil {
			return err
		}
	}
	return nil
}

// readRequire reads whether Mergepace's check is required on the default
// branch.
func (r *SetupReader) readRequire(ctx context.Context, owner, name string, f *setupcheck.Facts) error {
	if f.Branch == "" {
		return errors.New("no default branch")
	}
	st, err := r.Client.CheckRequired(ctx, owner, name, f.Branch, f.CheckName, r.AppID)
	switch {
	case errors.Is(err, ErrPlan):
		f.Require = setupcheck.RequirePlan
		return nil
	case err != nil:
		return err
	}
	switch st {
	case Required:
		f.Require = setupcheck.Required
	case Unpinned:
		f.Require = setupcheck.RequireUnpinned
	case OtherApp:
		f.Require = setupcheck.RequireOtherApp
	case NotRequired:
		f.Require = setupcheck.RequireReady
	}
	return nil
}

// readBypass reads whether Mergepace's own rule requiring its check lets
// anyone get around it. No rule of its own, or a list GitHub doesn't show,
// leaves it unread: Setup then offers nothing.
func (r *SetupReader) readBypass(ctx context.Context, owner, name string, f *setupcheck.Facts) error {
	b, err := r.Client.Bypass(ctx, owner, name, f.Branch, f.CheckName)
	if err != nil {
		return err
	}
	switch b.State {
	case BypassOff:
		f.AdminBypass = setupcheck.No
		if b.OtherRule {
			f.OtherRuleRequires = setupcheck.Yes
		}
	case BypassOn:
		f.AdminBypass = setupcheck.Yes
	}
	return nil
}
