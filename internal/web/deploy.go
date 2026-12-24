package web

import (
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/safe"
)

// The deploy fact (#860; launch design, "A ready-made team", part 3,
// "Deploy fact"): each installed repository's default branch is read about
// every deployEvery, spread over that time so many repositories don't read
// at once, and the fact is saved (s.Deploys) so pages and the digest read
// it from the database, never the code host. It runs on one server copy at
// a time (main.go), and deploy_missing's key keeps it once per commit
// anyway.
const (
	deployEvery   = 10 * time.Minute
	deployTimeout = time.Minute

	// The backstop's steps per repository (#3570), copied from the
	// dispatcher's (internal/dispatch/run.go: BackstopLive, BusyFor,
	// StopAfter, backstopEvery) so the deploy fact follows the same pace
	// without importing it: every deployEvery while the repository is busy
	// (an event in the last deployBusyFor, or a deploy due), then every 30
	// minutes, hourly and every 3 hours as it stays quiet, and not at all
	// after deployStopAfter with no events (the next event starts it again).
	deployBusyFor   = 10 * time.Minute
	deployStopAfter = 7 * 24 * time.Hour
	deployDebounce  = 30 * time.Second // events within this make one check
	maxDeployPaced  = 10000            // repositories whose pace is remembered

	// A burst of events across many repositories must not read them all at
	// once (#3585): at most deployReadsInFlight event checks run together,
	// the rest wait their turn, and each check's start is moved by up to
	// deployJitter so a redelivery doesn't land in the same second.
	deployReadsInFlight = 4
	deployJitter        = 10 * time.Second
)

// deployState is what the pacer remembers of one repository.
type deployState struct {
	active  time.Time // the last event (or first sight)
	checked time.Time // the last read
	pending bool      // an event's check is waiting
}

// deployPacer paces the deploy fact per repository: events ask for a check
// soon (one per burst), and the round loop is only the backstop.
type deployPacer struct {
	now   func() time.Time
	after func(time.Duration, func()) // runs f after d; time.AfterFunc outside tests
	run   func(repo string) bool      // checks repo's deploy fact; true when it was read
	// wake, when set (requests mode), is how an event asks for a check: it
	// brings the repository's due-work pair forward, so no timer runs.
	wake func(repo string)
	// jitter picks a delay below its argument to add to the debounce; nil adds none.
	jitter func(time.Duration) time.Duration
	once   sync.Once
	slots  chan struct{} // one token per event check running
	mu     sync.Mutex
	m      map[string]*deployState
}

func (p *deployPacer) state(key string, now time.Time) *deployState {
	st := p.m[key]
	if st == nil {
		if len(p.m) >= maxDeployPaced {
			return nil
		}
		if p.m == nil {
			p.m = map[string]*deployState{}
		}
		st = &deployState{active: now}
		p.m[key] = st
	}
	return st
}

// event notes an event for repo; check true asks for a deploy check soon.
func (p *deployPacer) event(repo string, check bool) {
	key, now := strings.ToLower(repo), p.now()
	p.mu.Lock()
	st := p.state(key, now)
	if st == nil {
		p.mu.Unlock()
		return
	}
	st.active = now
	schedule := check && !st.pending
	if schedule {
		st.pending = true
	}
	p.mu.Unlock()
	if !schedule {
		return
	}
	if p.wake != nil {
		// The pair is due now and the scheduler runs it once per burst
		// (a wake while it runs makes one more run), so the pending mark
		// has nothing left to guard.
		p.mu.Lock()
		if st := p.m[key]; st != nil {
			st.pending = false
		}
		p.mu.Unlock()
		p.wake(repo)
		return
	}
	wait := deployDebounce
	if p.jitter != nil {
		wait += p.jitter(deployJitter)
	}
	p.after(wait, func() {
		// Wait for a free place first, with the check still marked waiting,
		// so more events for repo meanwhile still make this one read.
		p.once.Do(func() { p.slots = make(chan struct{}, deployReadsInFlight) })
		p.slots <- struct{}{}
		defer func() { <-p.slots }()
		// Look the state up again: it is the same one forget kept (it
		// keeps entries with a check waiting), never a second one.
		p.mu.Lock()
		if st := p.m[key]; st != nil {
			st.pending = false
		}
		p.mu.Unlock()
		if p.run(repo) {
			p.read(repo)
		}
	})
}

// read notes that repo's deploy fact was just read.
func (p *deployPacer) read(repo string) {
	key, now := strings.ToLower(repo), p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if st := p.state(key, now); st != nil {
		st.checked = now
	}
}

// dueNow says whether the backstop should read repo now. A deploy due
// (deploy.Fact.Due) counts as busy.
func (p *deployPacer) dueNow(repo string, deployDue bool) bool {
	key, now := strings.ToLower(repo), p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.state(key, now)
	if st == nil {
		return true // over the cap: the plain pace
	}
	every, stopped := deployBackstopEvery(now.Sub(st.active), deployDue)
	if stopped {
		return false
	}
	// Due a little early (a twentieth), as rounds come on their own clock.
	return st.checked.IsZero() || now.Sub(st.checked) >= every-every/20
}

// forget drops the repositories that are no longer listed.
func (p *deployPacer) forget(keep []string) {
	set := make(map[string]bool, len(keep))
	for _, r := range keep {
		set[strings.ToLower(r)] = true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for k := range p.m {
		if !set[k] && !p.m[k].pending {
			delete(p.m, k)
		}
	}
}

// deployBackstopEvery is how often the backstop reads a repository that
// has had no event for idle: deployEvery while busy, then 30 minutes, hourly
// and every 3 hours; stopped after deployStopAfter.
func deployBackstopEvery(idle time.Duration, deployDue bool) (every time.Duration, stopped bool) {
	if idle >= deployStopAfter {
		return 0, true
	}
	switch {
	case deployDue || idle < deployBusyFor:
		return deployEvery, false
	case idle < time.Hour:
		return 30 * time.Minute, false
	case idle < 6*time.Hour:
		return time.Hour, false
	}
	return 3 * time.Hour, false
}

// noteDeployEvent is called for a webhook about repo: any event keeps it
// busy; a push to its default branch or a finished run on it also checks its
// deploy fact soon (one check per burst).
func (s *Server) noteDeployEvent(event, action, repo, defaultBranch, ref string, run *checkEvent) {
	p := s.per.deployPacer.peek()
	if p == nil || repo == "" {
		return
	}
	check := defaultBranch != "" && (event == "push" && ref == "refs/heads/"+defaultBranch ||
		event == "workflow_run" && action == "completed" && run != nil && run.HeadBranch == defaultBranch)
	p.event(repo, check)
}

// deployList is where the backstop gets its repositories: the test list, the
// GitHub App's installed ones, or (no App) the ones with saved settings. Nil
// when there is none.
func (s *Server) deployList() func(context.Context) ([]string, error) {
	list := s.deployRepos
	switch {
	case list != nil:
	case s.App != nil:
		list = s.App.InstalledRepos
	case s.Settings != nil:
		// No GitHub App (the server reads GitHub with its own token): the
		// repositories it already knows, from their saved settings, no read.
		list = s.savedDeployRepos
	}
	return list
}

// KeepDeployFacts keeps every installed repository's deploy fact fresh and
// gives deploy_missing when it is due, until ctx ends. It needs the saved
// facts (s.Deploys), the repositories' files and a code host to read.
func (s *Server) KeepDeployFacts(ctx context.Context) {
	ctx = background(ctx, "deploy facts")
	list := s.deployList()
	if s.Deploys == nil || s.RepoFiles == nil || list == nil || s.deployReader() == nil {
		return
	}
	if s.requestsMode() && s.Due != nil {
		s.keepDeployJob(ctx, list)
		return
	}
	wait := func(d time.Duration) bool {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			return true
		}
	}
	s.keepDeployFacts(ctx, list, wait, rand.N[time.Duration])
}

// deployJobName names the deploy fact's due-work job and its saved rows.
const deployJobName = "deploy-facts"

// keepDeployJob is KeepDeployFacts in requests mode (#4895): no timer. The
// deploy fact is one job on the server's scheduler, run per repository at
// the backstop's pace (deployBackstopEvery, with a jitter), and a deploy
// event wakes that repository's pair instead of waiting for it. It returns
// when ctx ends, as the loop does.
func (s *Server) keepDeployJob(ctx context.Context, list func(context.Context) ([]string, error)) {
	pace := &deployPacer{now: s.Now}
	pace.wake = func(repo string) {
		wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := s.Due.Wake(wctx, deployJobName, strings.ToLower(repo)); err != nil && ctx.Err() == nil {
			s.Log.Warn("deploy fact: couldn't ask for a check; the backstop reads it", "repo", repo, "err", err)
		}
	}
	err := s.Due.Register(duework.Job{
		Name: deployJobName,
		Repos: func(ctx context.Context) ([]string, error) {
			repos, err := list(ctx)
			if err != nil {
				return nil, err
			}
			pace.forget(repos)
			return repos, nil
		},
		Run: func(rctx context.Context, repo string, now time.Time) (time.Time, error) {
			return s.deployJobRun(rctx, pace, repo, now)
		},
	})
	if err != nil {
		s.Log.Warn("deploy fact: couldn't register its job", "err", err)
	}
	// Stored once the job is registered: events before that only note activity.
	s.per.deployPacer.set(pace)
	defer s.per.deployPacer.clear()
	<-ctx.Done()
}

// deployJobRun is one run of the job for repo: it reads the deploy fact (the
// scheduler runs it when it is due, or an event woke it) and says when the
// repository is next due: at its pace plus up to deployJitter, or zero
// (until an event wakes it) once it has been quiet for deployStopAfter.
func (s *Server) deployJobRun(ctx context.Context, p *deployPacer, repo string, now time.Time) (time.Time, error) {
	ctx = background(ctx, "deploy facts")
	var readErr error
	safe.Step(ctx, "deploy fact", func() {
		rctx, cancel := context.WithTimeout(ctx, deployTimeout)
		defer cancel()
		readErr = s.checkDeploy(rctx, repo)
	})
	if readErr != nil {
		if ctx.Err() == nil {
			s.Log.Info("deploy fact: couldn't read the deploys; trying again later", "repo", repo, "err", readErr)
		}
		return time.Time{}, readErr
	}
	p.read(repo)
	p.mu.Lock()
	var idle time.Duration
	if st := p.state(strings.ToLower(repo), now); st != nil {
		idle = now.Sub(st.active)
	}
	p.mu.Unlock()
	every, stopped := deployBackstopEvery(idle, s.deployIsDue(ctx, repo))
	if stopped {
		return time.Time{}, nil
	}
	return now.Add(every + rand.N(deployJitter)), nil
}

// deployMaxRepos caps the list the backstop walks when it comes from saved
// settings.
const deployMaxRepos = 500

// savedDeployRepos lists the repositories with saved settings, at most
// deployMaxRepos, as the list for a server without a GitHub App.
func (s *Server) savedDeployRepos(context.Context) ([]string, error) {
	var out []string
	for _, st := range s.Settings.All() {
		if len(out) == deployMaxRepos {
			break
		}
		out = append(out, st.Repo)
	}
	return out, nil
}

// keepDeployFacts is KeepDeployFacts' loop: wait waits d (false when it
// must stop), start picks the first round's start below its argument.
func (s *Server) keepDeployFacts(ctx context.Context, list func(context.Context) ([]string, error), wait func(time.Duration) bool, start func(time.Duration) time.Duration) {
	pace := &deployPacer{now: s.Now, after: func(d time.Duration, f func()) { time.AfterFunc(d, f) }, jitter: rand.N[time.Duration]}
	pace.run = func(repo string) bool { return s.deployStep(ctx, repo) }
	s.per.deployPacer.set(pace)
	defer s.per.deployPacer.clear()
	// The first round starts at a random point, so copies restarting
	// together don't read at once.
	if !wait(start(deployEvery / 4)) {
		return
	}
	for {
		lctx, cancel := context.WithTimeout(ctx, deployTimeout)
		repos, err := list(lctx)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				s.Log.Warn("deploy fact: couldn't list the installed repositories; trying again next round", "err", err)
			}
			if !wait(deployEvery) {
				return
			}
			continue
		}
		pace.forget(repos)
		gap := deployEvery
		if len(repos) > 0 {
			gap = deployEvery / time.Duration(len(repos))
		}
		for _, repo := range repos {
			// The round only asks the pacer: a quiet repository is skipped
			// (its events already checked it), and the wait stays so reads
			// remain spread.
			if pace.dueNow(repo, s.deployIsDue(ctx, repo)) && s.deployStep(ctx, repo) {
				pace.read(repo)
			}
			if !wait(gap) {
				return
			}
		}
		if len(repos) == 0 && !wait(gap) {
			return
		}
	}
}

// deployStep checks repo's deploy fact once, logging a failed read; it says
// whether the read worked.
func (s *Server) deployStep(ctx context.Context, repo string) (ok bool) {
	safe.Step(ctx, "deploy fact", func() {
		rctx, cancel := context.WithTimeout(ctx, deployTimeout)
		defer cancel()
		err := s.checkDeploy(rctx, repo)
		if err != nil && ctx.Err() == nil {
			s.Log.Info("deploy fact: couldn't read the deploys; trying again next round", "repo", repo, "err", err)
		}
		ok = err == nil
	})
	return ok
}

// deployIsDue says whether repo's saved fact has CI or deploys still to
// read (deploy.Fact.Due). It reads the database only.
func (s *Server) deployIsDue(ctx context.Context, repo string) bool {
	f, found, err := s.Deploys.DeployFact(ctx, repo)
	if err != nil || !found {
		return false
	}
	ci, dep := f.Due(s.Now())
	return ci || dep
}

// checkDeploy reads repo's deploy fact once: the default branch's newest
// commit, and (deploy.Fact.Due) its CI and deploys; it saves the fact when
// it changed and gives deploy_missing to the repository's writers when it
// is due. A read that fails saves nothing, so the next round tries again.
func (s *Server) checkDeploy(ctx context.Context, repo string) error {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !github.ValidRepo(owner, name) {
		return errors.New("not a repository name")
	}
	host := s.deployReader()
	if s.Deploys == nil || s.RepoFiles == nil || host == nil {
		return nil
	}
	branch, head, err := s.RepoFiles.DefaultHead(ctx, owner, name)
	if err != nil {
		return err
	}
	was, _, err := s.Deploys.DeployFact(ctx, repo)
	if err != nil {
		return err
	}
	workflow := was.Workflow
	if !strings.EqualFold(was.Commit, head) || was.Branch != branch {
		if workflow, err = s.deployWorkflow(ctx, owner, name, head); err != nil {
			return err
		}
	}
	now := s.Now()
	f := deploy.Moved(was, repo, branch, head, workflow, now)
	if f, err = deploy.Check(ctx, host, f, now); err != nil {
		return err
	}
	if f.Missing(now) {
		if d, ok := notify.DeployMissing(repo, branch, head, s.notifyLinks()); ok && s.Notify != nil {
			if _, err := notify.Deliver(ctx, s.Notify, d, notify.Recipients{Access: s.notifyAccess}, now); err != nil {
				s.notifyErr("delivering", err)
				// Not marked given: the next round tries again (the key
				// keeps it once per person).
			} else {
				f.Alerted = true
			}
		}
	}
	if f == was {
		return nil
	}
	if err := s.Deploys.SaveDeployFact(ctx, f); err != nil {
		return err
	}
	if f.Deployed && (!was.Deployed || !strings.EqualFold(was.Commit, f.Commit)) {
		// Saved first, so every copy then reads it deployed and none
		// records it again (flowfacts.go, #6464).
		s.recordFlowOnce(events.Event{Repo: repo, Kind: events.Deployed, At: f.DeployedAt, Detail: events.DeployedDetail(f.Commit)},
			"deployed:"+events.DeployedDetail(f.Commit))
	}
	return nil
}

// deployWorkflow is deploy.workflow in repo's own .mergepace.yml at head:
// "" when there is no file or no such line. A file whose deploy section
// can't be read counts as nothing set (the code host's deployments); a
// file that can't be read now is an error, so the fact keeps what it had.
func (s *Server) deployWorkflow(ctx context.Context, owner, name, head string) (string, error) {
	body, found, err := s.RepoFiles.ReadFile(ctx, owner, name, head, config.FileName)
	if err != nil || !found {
		return "", err
	}
	d, err := config.RepoDeploy(body)
	if err != nil {
		s.Log.Info("deploy fact: the repository's settings file has a deploy line Mergepace can't read, so it reads the code host's deployments", "repo", owner+"/"+name, "err", err)
		return "", nil
	}
	return d.Workflow, nil
}

// deployReader is what the deploy fact reads: s.deployHost (tests), else
// the GitHub client; nil when there is neither.
func (s *Server) deployReader() deploy.Host {
	if s.deployHost != nil {
		return s.deployHost
	}
	if s.GitHub == nil {
		return nil
	}
	return github.DeployHost{Client: s.GitHub, Skip: CheckName}
}
