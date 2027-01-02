package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// A builder started to fix a pull request (a review's requested changes,
// or failing CI) that got its claim and then ended with no push and no
// comment leaves the pull request stuck: nothing says why, and a reviewer
// looking at the same commit again finds nothing new (#6617; Northwind
// #2104 waited 4 hours). When its worker ends the start
// (/api/v1/work/end), it sends the end of the agent's final message
// (last_words: at most launcher.MaxLastWords characters, secrets hidden).
// Mergepace then reads the pull request once: a commit made after the
// start, or a comment or review written after it, is an answer, and
// nothing more happens. Otherwise the end is saved on the start, once
// (launcher.Start.SilentEnd), Mergepace posts the agent's words on the
// pull request as quoted data, and the dispatcher runs: the next start for
// that review is a strong builder, or a person (dispatch, decide_silent.go).
//
// It fails closed: a start Mergepace doesn't know, of another kind, or
// without a granted claim, or a pull request it can't read, saves nothing
// and posts nothing. The words are the agent's own, outside text: cleaned
// again here (launcher.LastWords), never acted on, and posted in a code
// block, so they can't mention anyone, link or format.

// silentEndStore is a LauncherStore that reads one start and saves a
// silent end (*store.DB is one). Without it, nothing is checked.
type silentEndStore interface {
	Start(ctx context.Context, repo, startID string) (launcher.Start, bool, error)
	NoteStartSilentEnd(ctx context.Context, repo, startID string, at time.Time, words string) (bool, error)
}

// silentEndHost is what the check reads and posts on the code host with
// (*github.Client is one).
type silentEndHost interface {
	GetPull(ctx context.Context, owner, name string, number int) (github.PullDetail, error)
	CommitTime(ctx context.Context, owner, name, sha string) (time.Time, error)
	ChangeNotes(ctx context.Context, owner, name string, number int) ([]codehost.Note, error)
	ChangeReviews(ctx context.Context, owner, name string, number int) ([]codehost.Review, error)
	CommentIssue(ctx context.Context, owner, name string, number int, body string) error
}

// workEndWords is what a worker sends on /api/v1/work/end for a builder
// start fixing a pull request: check says to look whether the run ended
// silent, words is the end of its agent's final message ("" when it said
// nothing).
type workEndWords struct {
	Check bool   `json:"check_silent"`
	Words string `json:"last_words"`
	// Skills are the skills the worker put in place before the agent
	// started, with the version of each (noteSkillsInPlace).
	Skills []inPlaceSkill `json:"skills_in_place"`
}

// inPlaceSkill is one skill a worker put in place: the reference's ID and
// the version it wrote.
type inPlaceSkill struct {
	ID      int64  `json:"id"`
	Version string `json:"version"`
}

// maxInPlaceSkills is the most skills one report may carry.
const maxInPlaceSkills = 50

// noteSkillsInPlace (a function, not a Server method) saves, for repo's start startID alone, that its worker
// put each skill in place (store.ReadInPlace): that counts as received
// (docs/design/mustread, "How an agent gets it" and "What counts as
// received"). It fails closed: a start Mergepace doesn't know, a reference
// that isn't a skill in force for repo, or a version that isn't the one
// the start's task keeps (else the pin now) saves nothing. A skill the
// worker couldn't put in place is never in the list. Nothing is saved for
// another start: the run is the start of the key that reported, before its
// agent started (workSkills) or when it ended (apiWorkEnd). A skill
// reported both times is saved once (store.SaveReferenceReceipt). A start
// made for a task saves it for that task too, which its pull request's
// merge check reads (mustReadLines); a start that claims its task later
// carries it over when it claims (mustReader.assigned).
func noteSkillsInPlace(ctx context.Context, launch any, served func(context.Context, string) ([]servedRef, error), log *slog.Logger, now time.Time, repo, startID string, skills []inPlaceSkill) {
	db, ok := launch.(ReferenceReceiptStore)
	st, okStart := launch.(interface {
		Start(ctx context.Context, repo, startID string) (launcher.Start, bool, error)
	})
	if len(skills) == 0 || len(skills) > maxInPlaceSkills || !ok || !okStart || repo == "" || startID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()
	start, found, err := st.Start(ctx, repo, startID)
	if err != nil || !found {
		return
	}
	refs, err := served(ctx, repo)
	if err != nil {
		log.Warn("skills in place: couldn't read the skills to count those put in place", "repo", repo, "start", startID, "err", err)
		return
	}
	var kept map[int64]string
	if mr, ok := launch.(MustReadStore); ok && start.Task != "" {
		kept, _ = mr.UsedReferenceVersions(ctx, repo, mustReadUsedBy(start.Task))
	}
	for _, sk := range skills {
		i := slices.IndexFunc(refs, func(r servedRef) bool { return r.out.ID == sk.ID && r.ref.IsSkill() })
		if i < 0 || sk.Version == "" || len(sk.Version) > maxRefVersion || notPlain(sk.Version) {
			continue
		}
		want := refs[i].out.Pin
		if v, ok := kept[sk.ID]; ok {
			want = v
		}
		if sk.Version != want {
			continue
		}
		runs := []string{"start:" + startID}
		if start.Task != "" {
			runs = append(runs, mustReadUsedBy(start.Task)) // the task's pull request is checked by it (mustReadLines)
		}
		for _, run := range runs {
			r := store.ReferenceReceipt{Repo: repo, Run: run, ReferenceID: sk.ID, Version: sk.Version, How: store.ReadInPlace, At: now}
			if err := db.SaveReferenceReceipt(ctx, r); err != nil {
				log.Warn("skills in place: couldn't save a skill put in place", "repo", repo, "reference", sk.ID, "err", err)
				break
			}
		}
	}
}

// skillsNote is noteSkillsInPlace with s's launcher store, skills in
// force, log and clock: what /api/v1/work/skills and /api/v1/work/end
// save with.
func skillsNote(s *Server) func(ctx context.Context, repo, startID string, skills []inPlaceSkill) {
	return func(ctx context.Context, repo, startID string, skills []inPlaceSkill) {
		served := func(ctx context.Context, repo string) ([]servedRef, error) { return s.servedRefs(ctx, repo, false) }
		noteSkillsInPlace(ctx, s.Launch.Store, served, s.Log, s.Now(), repo, startID, skills)
	}
}

// workSkills is POST /api/v1/work/skills {"skills_in_place": [...]}: a
// start's worker reports, with that start's own key, the skills it put in
// place before the agent started (#1365), so can_merge sees them while the
// agent still works. note saves them with the same checks as at the end
// (noteSkillsInPlace). The end still reports them: a worker whose report
// here failed, or one older than this route, is counted then.
func workSkills(note func(ctx context.Context, repo, startID string, skills []inPlaceSkill)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, ok := keyClaims(r)
		if !ok || c.Kind != agenttoken.KindStart || c.Repo == "" || c.Start == "" {
			writeErr(w, http.StatusForbidden, "Only a start's own key can report the skills put in place for it. The worker sends it before the agent starts; nothing to do by hand.")
			return
		}
		var req struct {
			Skills []inPlaceSkill `json:"skills_in_place"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Skills) == 0 || len(req.Skills) > maxInPlaceSkills {
			writeErr(w, http.StatusUnprocessableEntity, fmt.Sprintf(`Send "skills_in_place": 1 to %d skills, each with its "id" and "version".`, maxInPlaceSkills))
			return
		}
		note(r.Context(), c.Repo, c.Start, req.Skills)
		writeJSON(w, http.StatusOK, map[string]string{"status": "noted"})
	}
}

// silentEndRule reports whether a start of rule is checked for a silent
// end: a builder fixing a pull request.
func silentEndRule(rule string) bool { return rule == "changes" || rule == "ci_failing" }

// noteSilentEnd checks how repo's start startID ended (see above) and, when
// it ended silent, saves that, posts the words on its pull request and
// asks the dispatcher to run. It waits at most changeTimeout, whatever the
// worker does meanwhile.
func (s *Server) noteSilentEnd(ctx context.Context, repo, startID, words string) {
	st, ok := s.Launch.Store.(silentEndStore)
	host, _ := s.changeHostOf().(silentEndHost)
	owner, name, okRepo := strings.Cut(repo, "/")
	if !ok || host == nil || !okRepo || startID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()
	start, found, err := st.Start(ctx, repo, startID)
	if err != nil || !found {
		if err != nil {
			s.Log.Warn("run ended: couldn't read its start to check for a silent end", "repo", repo, "start", startID, "err", err)
		}
		return
	}
	if start.Role != launcher.RoleBuilder || !silentEndRule(start.Rule) || start.PR <= 0 || !start.ClaimGranted || !start.SilentEnd.IsZero() {
		return
	}
	answered, err := s.answeredSince(ctx, host, owner, name, start.PR, start.At)
	if err != nil {
		s.Log.Warn("run ended: couldn't read its pull request, so no silent end is counted", "repo", repo, "start", startID, "pr", start.PR, "err", err)
		return
	}
	if answered {
		return
	}
	words = launcher.LastWords(words)
	saved, err := st.NoteStartSilentEnd(ctx, repo, startID, s.Now(), words)
	if err != nil || !saved {
		if err != nil {
			s.Log.Warn("run ended: couldn't save its silent end", "repo", repo, "start", startID, "err", err)
		}
		return
	}
	// Writing to a user's repository is opt-in (AGENTS.md, "Read-only by
	// default"): the comment goes out only with handoff.open_pull_request on,
	// the setting under which Mergepace already comments for its agents. A
	// setting that can't be read counts as off. The silent end is saved
	// either way, so the next start and the held line still use it.
	if s.handoffOpenOn(repo) {
		if err := host.CommentIssue(ctx, owner, name, start.PR, silentEndComment(words, start.Rule == "changes", start.Tier == "strong")); err != nil {
			s.Log.Warn("run ended: couldn't post why a builder ended without a fix or an answer", "repo", repo, "start", startID, "pr", start.PR, "err", err)
		}
	}
	s.Launch.running.reset(repo)
	s.Launch.kickIfLaunchers(repo)
}

// answeredSince reports whether pull request number has, since at, a new
// head commit or a comment or review: the run answered. An open pull
// request is read whole; one closed or merged counts as answered (there is
// nothing left to post on). Any read that fails is an error: nothing is
// counted on a guess.
func (s *Server) answeredSince(ctx context.Context, host silentEndHost, owner, name string, number int, at time.Time) (bool, error) {
	pr, err := host.GetPull(ctx, owner, name, number)
	if err != nil {
		return false, err
	}
	if pr.State != "open" || pr.Merged {
		return true, nil
	}
	if pr.Head.SHA == "" {
		return false, errors.New("the pull request's head isn't known")
	}
	made, err := host.CommitTime(ctx, owner, name, pr.Head.SHA)
	if err != nil {
		return false, err
	}
	if made.After(at) {
		return true, nil
	}
	comments, err := host.ChangeNotes(ctx, owner, name, number)
	if err != nil {
		return false, err
	}
	for _, c := range comments {
		if c.At.After(at) {
			return true, nil
		}
	}
	reviews, err := host.ChangeReviews(ctx, owner, name, number)
	if err != nil {
		return false, err
	}
	for _, r := range reviews {
		if r.At.After(at) {
			return true, nil
		}
	}
	return false, nil
}

// silentEndComment is what Mergepace posts on the pull request: the
// agent's last words (cleaned, launcher.LastWords) in a code block, so
// they are shown as they are and can't mention, link or format anything.
// review: the builder was fixing a review's requested changes, so the
// comment says what comes next (the dispatcher's silentFix). strong: that
// builder was on the strong tier, so the next step is either another strong
// builder or, after two of them, a hold for a person.
func silentEndComment(words string, review, strong bool) string {
	m := message.Message{What: "An agent stopped without fixing this.", Why: "It gave no reason."}
	if words != "" {
		fence := "```"
		for strings.Contains(words, fence) {
			fence += "`"
		}
		m.Why = "The agent's last words:\n\n" + fence + "text\n" + words + "\n" + fence
	}
	switch {
	case review && strong:
		m.Next = "Mergepace starts another strong agent. If two stop this way, a person has to look."
	case review:
		m.Next = "Mergepace starts a stronger agent. If that one stops too, a person has to look."
	default:
		m.Next = "If no new commit follows, a person has to look at the failing test."
	}
	return message.Comment(m).Body
}

// A computer that goes to sleep gives its task back (#1861; the rules are
// route/quietcomputer.go). While a run goes on, its worker sends a sign of
// life once a minute with the run's own start key (workAlive); it doesn't
// make the claim longer. The dispatcher gives back the claims of a
// computer quiet for 15 minutes beside the stalled ones
// (releaseSilentStarts), and the task's page says it went quiet after 5,
// with Give it back now (taskpage.go).

// The answers to a sign of life.
const (
	aliveWorking   = "working"
	aliveGivenBack = "given_back"
	// msgAliveGivenBack ends the words with aliveGivenBack.
	msgAliveGivenBack = ", so Mergepace gave its task to the next agent. End the agent now, before it pushes again; what it pushed before is kept for the next agent."
)

// aliveGivenBackWords is the words with aliveGivenBack: why, by the claim's
// end reason (route.Alive), and what to do.
func aliveGivenBackWords(ended string) string {
	if ended == lease.EndComputerQuiet {
		return "This run's computer went quiet" + msgAliveGivenBack
	}
	return "This run stopped calling Mergepace" + msgAliveGivenBack
}

// workerSignerOf is the launcher store's route.WorkerSigner (*store.DB
// through launcherDB), nil when it has none: then no sign is kept and no
// run is ever called quiet.
func workerSignerOf(ls LauncherStore) route.WorkerSigner {
	ws, _ := ls.(route.WorkerSigner)
	return ws
}

// routerLeases is r's claims, nil without a router.
func routerLeases(r *route.Router) *lease.Store {
	if r == nil {
		return nil
	}
	return r.Leases
}

// workAlive is POST /api/v1/work/alive: a run's own start key (only that:
// it names its own run) says its computer is awake (route.Alive). The
// answer says whether the run's task is still its own: "working", or
// "given_back" once its claim was given back because the run stopped, with
// why (lease.EndStalled or lease.EndComputerQuiet). A sign that can't
// be saved is still answered: the claim keeps its length either way.
func workAlive(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, ok := keyClaims(r)
		if !ok || c.Kind != agenttoken.KindStart || c.Start == "" {
			writeErr(w, http.StatusForbidden, "Only a run's own start key (MERGEPACE_TOKEN, from mergepace work) can send its sign of life.")
			return
		}
		ended, err := route.Alive(r.Context(), routerLeases(s.Router), workerSignerOf(s.Launch.Store), c.Repo, c.Start, "token:"+c.Nonce, s.Now())
		if err != nil {
			s.Log.Warn("saving a run's sign of life", "repo", c.Repo, "start", c.Start, "err", err)
		}
		if ended != "" {
			writeJSON(w, http.StatusOK, map[string]string{"status": aliveGivenBack, "why": ended, "message": aliveGivenBackWords(ended)})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": aliveWorking})
	}
}
