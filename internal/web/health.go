package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/jobwatch"
)

// readyz is the readiness answer for a host's startup and readiness
// probes (Cloud Run, Kubernetes): 503 until the database is reached and
// saved state has been read, so no traffic arrives before then, and on a
// hosted server until the features it needs are on (featuresOff). Without a
// database it is ready at once (unless hosted). /healthz stays the liveness answer.
func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	if (s.DatabaseReady != nil && !s.DatabaseReady()) || !s.settingsReady() {
		what := "waiting for the database"
		if step := s.startWaiting(); step != "" {
			what = step
		}
		http.Error(w, "not ready: "+what+"; check DATABASE_URL if this lasts", http.StatusServiceUnavailable)
		return
	}
	if problem := s.hostedFeaturesProblem(); problem != "" {
		http.Error(w, problem, http.StatusServiceUnavailable)
		return
	}
	fmt.Fprintln(w, "ready", s.commit())
}

const (
	// webhookQuiet is how long without a webhook /healthz/deep allows
	// while the GitHub App is installed somewhere.
	webhookQuiet = 30 * time.Minute
	// deliveryAsk is the shortest time between two questions to GitHub about
	// the app's newest webhook delivery, for one server copy. It is only a
	// backstop for a quiet night: an event can't tell "no webhook came"
	// from "none was sent", and only GitHub knows which.
	deliveryAsk = 10 * time.Minute
	// deliverySlack allows for clocks that differ a little between GitHub
	// and this server.
	deliverySlack = time.Minute
	// deepReuse is how long one /healthz/deep or /healthz/app answer is
	// reused, so a public address can't make the server ping its database
	// or list installations on every request.
	deepReuse = 15 * time.Second
	// deepTimeout bounds the database ping and the installations listing.
	deepTimeout = 10 * time.Second
)

// databaseLost is what a health address says when the database doesn't
// answer.
const databaseLost = "database not reached: check DATABASE_URL and that the database is running"

// healthAnswer is one health address's last answer, kept in this server
// copy's memory.
type healthAnswer struct {
	checking sync.Mutex // held while one check runs, so only one runs at a time
	mu       sync.Mutex
	checked  time.Time // when problem was worked out
	problem  string    // "" when healthy
}

// health is what /healthz/deep and /healthz/app keep in this server copy's
// memory: when the last signed webhook arrived, and the last answers.
type health struct {
	deep, app healthAnswer
	mu        sync.Mutex
	lastHook  time.Time // the last signed webhook, or when the clock started
	// startWaiting names the start step /readyz waits on (SetStartWaiting).
	startWaiting func() string
	// lateJobs lists the background jobs that stopped finishing
	// (SetLateJobs); nil when none are watched.
	lateJobs func(ctx context.Context, now time.Time) []jobwatch.Late
	// lateLogged holds the jobs whose lateness is already in the log, so a
	// late job is one Error line, not one on every answer.
	lateLogged map[string]bool
	// deliveries reads the app's newest webhook deliveries; nil asks the
	// GitHub App (tests set it).
	deliveries func(ctx context.Context) ([]ghapp.Delivery, error)
	// askedAt and askedProblem are the last answer about the newest
	// delivery ("" when GitHub sent nothing that was lost); askedFor is the
	// last webhook time it was asked for, so a webhook starts a new question.
	askedAt      time.Time
	askedFor     time.Time
	askedProblem string
	// failing is whether /healthz/deep was failing at its last answer, so
	// the log has one line when it starts and one when it is well.
	failing bool
}

// SetLateJobs sets what /healthz/deep asks for the background jobs that
// have not finished for too long (internal/jobwatch), so it can say which
// one and log it once. It never makes /healthz or /readyz fail.
func SetLateJobs(s *Server, f func(ctx context.Context, now time.Time) []jobwatch.Late) {
	s.health.mu.Lock()
	s.health.lateJobs = f
	s.health.mu.Unlock()
}

// lateJobsProblem says which background jobs are late for /healthz/deep ("":
// none), and logs each job once while it is late (one Error line, so the
// server's problems issue opens), again only after it finished and went late
// again. It names jobs, never a repository.
func (h *health) lateJobsProblem(ctx context.Context, now time.Time, log *slog.Logger) string {
	h.mu.Lock()
	f := h.lateJobs
	h.mu.Unlock()
	if f == nil {
		return ""
	}
	late := f(ctx, now)
	h.mu.Lock()
	logged := make(map[string]bool, len(late))
	var fresh []jobwatch.Late
	for _, l := range late {
		logged[l.Name] = true
		if !h.lateLogged[l.Name] {
			fresh = append(fresh, l)
		}
	}
	h.lateLogged = logged
	h.mu.Unlock()
	if log == nil {
		log = slog.Default()
	}
	for _, l := range fresh {
		log.Error("background job has stopped running: it hasn't finished for too long, so its work is not being done; see the job's own log lines for why", "job", l.Name, "quiet", l.Quiet.Round(time.Minute).String(), "last_finish", l.Since)
	}
	if len(late) == 0 {
		return ""
	}
	var parts []string
	for i, l := range late {
		if i == 3 {
			parts = append(parts, fmt.Sprintf("%d more", len(late)-3))
			break
		}
		parts = append(parts, fmt.Sprintf("%q (%s)", l.Name, lateQuietText(l.Quiet)))
	}
	return "background job not finished: " + strings.Join(parts, ", ") + ". Check the server log for its errors, then that the server has been running and the database is reachable"
}

// lateQuietText is a duration in the unit a person reads: days, hours or minutes.
func lateQuietText(d time.Duration) string {
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%d days", int(d/(24*time.Hour)))
	case d >= 2*time.Hour:
		return fmt.Sprintf("%d hours", int(d/time.Hour))
	}
	return fmt.Sprintf("%d minutes", int(d/time.Minute))
}

// SetStartWaiting sets what /readyz asks, while not ready, for the start
// step it waits on and how long so far ("" when none is known).
func (s *Server) SetStartWaiting(f func() string) {
	s.health.mu.Lock()
	s.health.startWaiting = f
	s.health.mu.Unlock()
}

func (s *Server) startWaiting() string {
	s.health.mu.Lock()
	f := s.health.startWaiting
	s.health.mu.Unlock()
	if f == nil {
		return ""
	}
	return f()
}

// noteWebhook records a signed webhook delivery (webhook.go).
func (s *Server) noteWebhook() {
	now := s.Now()
	s.health.mu.Lock()
	s.health.lastHook = now
	s.health.askedAt = time.Time{}
	s.health.mu.Unlock()
}

// sinceWebhook is how long ago the last webhook arrived. Until the first
// one, the clock runs from the server's start (New), or from the first
// call for a server built without New.
func (s *Server) sinceWebhook(now time.Time) time.Duration {
	s.health.mu.Lock()
	defer s.health.mu.Unlock()
	if s.health.lastHook.IsZero() {
		s.health.lastHook = now
	}
	return now.Sub(s.health.lastHook)
}

// healthzDeep is the address for a private alert from outside: 200 only when
// the database answers, fewer than errSpike server errors came in the last
// errWindow (errcount.go), no background job has gone without finishing for
// 3 times its pace (jobwatch; it names the job, never a repository) and, while the GitHub App is installed somewhere
// and webhooks are on, a webhook arrived in the last 30 minutes; otherwise
// 503 with one line saying what is wrong and what to check. It never
// names a repository, a path or a secret; the only count it gives is the
// server errors'. Each server copy answers for itself (the last webhook
// time and the errors are in memory; the late jobs are read from the saved
// due-work rows too). /healthz and /readyz look at
// neither, so a host's probes never fail when webhooks are quiet or
// errors spike.
func (s *Server) healthzDeep(w http.ResponseWriter, r *http.Request) {
	s.sayHealth(w, s.health.deep.get(r.Context(), s.Now, func(ctx context.Context, now time.Time) string {
		problem := s.deepProblem(ctx, now)
		s.health.logChange(s.Log, problem)
		return problem
	}))
}

// logChange writes one warning when /healthz/deep starts to fail, saying
// why, and one line when it is well again: never one per request.
func (h *health) logChange(log *slog.Logger, problem string) {
	h.mu.Lock()
	was := h.failing
	h.failing = problem != ""
	h.mu.Unlock()
	if log == nil {
		log = slog.Default()
	}
	switch {
	case problem != "" && !was:
		log.Warn("/healthz/deep started to fail, so an uptime check will say down", "why", problem)
	case problem == "" && was:
		log.Info("/healthz/deep is well again")
	}
}

// healthzApp is the address a public status page watches (#1567): 200 when
// this server copy runs and its database answers now (or it has none), else
// 503 with one line. A quiet webhook, a late job or a burst of errors is for
// the private alert on /healthz/deep: none of them means the app is down.
func (s *Server) healthzApp(w http.ResponseWriter, r *http.Request) {
	s.sayHealth(w, s.health.app.get(r.Context(), s.Now, func(ctx context.Context, _ time.Time) string {
		return s.databaseProblem(ctx)
	}))
}

// sayHealth answers a health address: ok and the commit, or 503 with problem.
func (s *Server) sayHealth(w http.ResponseWriter, problem string) {
	w.Header().Set("Cache-Control", "no-store")
	if problem != "" {
		http.Error(w, problem, http.StatusServiceUnavailable)
		return
	}
	fmt.Fprintln(w, "ok", s.commit())
}

// get gives the address's answer, reusing the last one for deepReuse. Only
// one check runs at a time: requests that arrive while it runs wait for it
// and get its answer. The check doesn't stop when the asking request goes
// away, so a visitor who hangs up at once can't get a failed check kept and
// served to everyone else.
func (a *healthAnswer) get(ctx context.Context, clock func() time.Time, check func(ctx context.Context, now time.Time) string) string {
	if problem, ok := a.cached(clock()); ok {
		return problem
	}
	a.checking.Lock()
	defer a.checking.Unlock()
	now := clock()
	if problem, ok := a.cached(now); ok {
		return problem // worked out while this request waited
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deepTimeout)
	defer cancel()
	problem := check(ctx, now)
	a.mu.Lock()
	a.checked, a.problem = now, problem
	a.mu.Unlock()
	return problem
}

// cached gives the last answer while it may be reused.
func (a *healthAnswer) cached(now time.Time) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	fresh := !a.checked.IsZero() && now.Sub(a.checked) < deepReuse && !now.Before(a.checked)
	return a.problem, fresh
}

// databaseProblem asks the database now, and says when it doesn't answer
// ("": it does, or there is none).
func (s *Server) databaseProblem(ctx context.Context) string {
	if s.DatabasePing != nil {
		if s.DatabasePing(ctx) != nil {
			return databaseLost
		}
	} else if s.DatabaseReady != nil && !s.DatabaseReady() {
		return databaseLost
	}
	return ""
}

// deepProblem says what is wrong for /healthz/deep, or "" when nothing is.
func (s *Server) deepProblem(ctx context.Context, now time.Time) string {
	if problem := s.databaseProblem(ctx); problem != "" {
		return problem
	}
	if problem := s.errSpikeProblem(now); problem != "" {
		return problem
	}
	if problem := s.health.lateJobsProblem(ctx, now, s.Log); problem != "" {
		return problem
	}
	if s.WebhookSecret == "" {
		return "" // webhooks are off: none are expected
	}
	quiet := s.sinceWebhook(now)
	if quiet < webhookQuiet || !s.hasInstallations(ctx) {
		return ""
	}
	if !s.health.deliveryLost(ctx, now, s.App) {
		return "" // GitHub sent nothing that is missing: the team is quiet
	}
	return fmt.Sprintf("no webhook for %d minutes: check the GitHub App's webhook deliveries", int(quiet/time.Minute))
}

// deliveryLost asks GitHub for the app's newest webhook delivery (at most
// once per deliveryAsk, and only while no webhook comes) and says whether
// it failed or never arrived here. When GitHub can't be asked it says true,
// so a webhook outage is never hidden.
func (h *health) deliveryLost(ctx context.Context, now time.Time, app *ghapp.App) bool {
	h.mu.Lock()
	last := h.lastHook
	if !h.askedAt.IsZero() && h.askedFor.Equal(last) && now.Sub(h.askedAt) < deliveryAsk && !now.Before(h.askedAt) {
		lost := h.askedProblem != ""
		h.mu.Unlock()
		return lost
	}
	read := h.deliveries
	h.mu.Unlock()
	if read == nil {
		if app == nil {
			read = func(context.Context) ([]ghapp.Delivery, error) { return nil, errNoApp }
		} else {
			read = app.HookDeliveries
		}
	}
	lost := "GitHub could not be asked"
	if list, err := read(ctx); err == nil {
		lost = ""
		if d, ok := ghapp.Newest(list); ok && (d.Failed() || d.DeliveredAt.After(last.Add(deliverySlack))) {
			lost = "a delivery failed or never arrived"
		}
	}
	h.mu.Lock()
	h.askedAt, h.askedFor, h.askedProblem = now, last, lost
	h.mu.Unlock()
	return lost != ""
}

var errNoApp = errors.New("no GitHub App")

// hasInstallations says whether the GitHub App is installed on any
// repository (the list is reused for five minutes). When GitHub can't be
// asked, it counts as installed, so a webhook outage isn't hidden.
func (s *Server) hasInstallations(ctx context.Context) bool {
	if s.installedAnywhere != nil {
		return s.installedAnywhere(ctx)
	}
	if s.App == nil {
		return false
	}
	repos, err := s.App.InstalledRepos(ctx)
	return err != nil || len(repos) > 0
}
