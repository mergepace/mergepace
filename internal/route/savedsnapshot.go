package route

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/store"
)

// Saved snapshots (#3698): each repository's snapshot parts are saved in
// the database when they are read from the git host (write-behind, in
// batches), with when each was read. A new server copy, or the same one
// after a restart, starts from them: a part saved less than CacheFor ago
// counts as read then, so it isn't read again until it is as old as a part
// read in memory would be. A webhook that changes a part (Changed,
// Invalidate) drops it from memory and its saved row too. Decisions keep
// their rules: a saved part is used exactly like one this copy read at
// the same time, and a part this version can't read is read again.

// SnapshotStore keeps the router's snapshot parts (*store.DB).
type SnapshotStore interface {
	// SnapshotParts returns repo's saved parts read after since and not
	// dropped since.
	SnapshotParts(ctx context.Context, repo string, since time.Time) ([]store.SnapshotPart, error)
	// WriteSnapshotParts saves parts (Data set) and drops them (Data nil),
	// deleting rows older than keep and past most.
	WriteSnapshotParts(ctx context.Context, parts []store.SnapshotPart, keep time.Duration, most int) error
}

const (
	// savedVersion is the encoding of saved parts this version writes and
	// reads. A part with another version, or with fields this version
	// doesn't know, is read again from the git host.
	savedVersion = 1
	// savedDelay is how long saves wait to be written together; dropDelay
	// the same for drops, short: until it is written, a copy started now
	// could still use the dropped part.
	savedDelay = 5 * time.Second
	dropDelay  = time.Second
	// savedKeep is how long saved rows are kept: far longer than any cache
	// time that uses them, short enough that a repository the app no
	// longer reads leaves nothing behind for long.
	savedKeep = time.Hour
	// maxSavedRows caps the saved rows: one per part of as many
	// repositories as the router keeps last snapshots for (maxLast).
	maxSavedRows = maxLast * nParts
	// maxSavedBytes caps one saved part: a bigger one isn't saved (it is
	// dropped instead) and is read again by the next copy.
	maxSavedBytes = 4 << 20
	// maxSavedFiles caps the changed files kept with the open pull
	// requests of one repository; past it, the rest are saved without
	// their files (read again by the next copy).
	maxSavedFiles = 20000
	// savedWriteTime bounds one background write.
	savedWriteTime = 10 * time.Second
	// maxRetryDoublings bounds the wait between retries of a failed write:
	// the drop delay doubled this many times (64 seconds).
	maxRetryDoublings = 6
)

// partNames are the parts' names in the database.
var partNames = [nParts]string{partInfo: "info", partPulls: "pulls", partRecent: "recent", partQueue: "queue", partMain: "main"}

func partByName(name string) (int, bool) {
	for i, n := range partNames {
		if n == name {
			return i, true
		}
	}
	return 0, false
}

// savedKey is one repository's part.
type savedKey struct {
	repo string // lower case
	part int
}

// savedWrite is a save of snap's part (snap set) or a drop (snap nil) at
// at, waiting to be written.
type savedWrite struct {
	at   time.Time
	snap *snapshot
}

// savedState is the router's side of saved snapshots. Its fields are
// guarded by the Router's mu, except writing, which keeps writes in order.
type savedState struct {
	// loaded: repositories whose saved parts this copy has looked for
	// (once each); seed: what was found, used as the base of the next read
	// (rebuild). Both bounded by maxLast, and when full give up the busiest
	// organization's least recently used, never another's (#3508).
	loaded *listcache.LRU[string, bool]
	seed   *listcache.LRU[string, *snapshot]
	// was: repo → the branch of each same-repository pull request that was
	// open when the parts were saved, with its number (any age the saved
	// rows have). The first fresh read of the open list tells which of them
	// closed meanwhile (releaseClosedBranches). Bounded by maxLast, evicted
	// like loaded.
	was *listcache.LRU[string, map[string]int]
	// pend: what waits to be written, the latest per part; timer writes it.
	pend  map[savedKey]savedWrite
	timer *time.Timer
	due   time.Time // when timer fires (wall clock: timers run on it)
	// fails counts writes that failed in a row (zero after one lands);
	// retryIn is the wait before the last retry timer it armed.
	fails   int
	retryIn time.Duration
	// writing makes writes one at a time, so a drop is never overtaken by
	// a save made before it.
	writing sync.Mutex
}

// savedSnapshot is the encoding of one saved part. Only the fields of its
// part are set.
type savedSnapshot struct {
	V int `json:"v"`
	// Branch: the default branch (info), or the one recent and main were
	// read for.
	Branch     string        `json:"branch,omitempty"`
	Pulls      []savedPull   `json:"pulls,omitempty"`
	MergeHours float64       `json:"merge_hours,omitempty"`
	Merged     []savedMerged `json:"merged,omitempty"`
	Queue      int           `json:"queue,omitempty"`
	Main       *savedMain    `json:"main,omitempty"`
}

type savedPull struct {
	Number    int                `json:"number"`
	Title     string             `json:"title,omitempty"`
	State     string             `json:"state,omitempty"`
	Draft     bool               `json:"draft,omitempty"`
	CreatedAt time.Time          `json:"created_at"`
	UpdatedAt time.Time          `json:"updated_at"`
	ClosedAt  *time.Time         `json:"closed_at,omitempty"`
	MergedAt  *time.Time         `json:"merged_at,omitempty"`
	MergeSHA  string             `json:"merge_commit_sha,omitempty"`
	Login     string             `json:"login,omitempty"`
	UserType  string             `json:"user_type,omitempty"`
	HeadRef   string             `json:"head_ref,omitempty"`
	HeadSHA   string             `json:"head_sha,omitempty"`
	HeadRepo  *savedRepo         `json:"head_repo,omitempty"`
	BaseRepo  *savedRepo         `json:"base_repo,omitempty"`
	BaseRef   string             `json:"base_ref,omitempty"`
	Labels    []savedLabel       `json:"labels,omitempty"`
	Files     []string           `json:"files,omitempty"`
	Closes    []int              `json:"closes,omitempty"`
	Fixes     []string           `json:"fixes,omitempty"`
	Refs      []string           `json:"refs,omitempty"`
	PartOf    []int              `json:"part_of,omitempty"`
	FollowUps []savedFollowUp    `json:"follow_ups,omitempty"`
	AfterText string             `json:"after_text,omitempty"`
	Changed   *savedChangedFiles `json:"changed,omitempty"`
}

// savedChangedFiles are a pull request's changed files at its head, as
// pullFiles read them.
type savedChangedFiles struct {
	SHA   string   `json:"sha"`
	Files []string `json:"files"`
}

type savedRepo struct {
	ID            int64     `json:"id,omitempty"`
	FullName      string    `json:"full_name,omitempty"`
	DefaultBranch string    `json:"default_branch,omitempty"`
	OwnerLogin    string    `json:"owner_login,omitempty"`
	OwnerID       int64     `json:"owner_id,omitempty"`
	OwnerType     string    `json:"owner_type,omitempty"`
	Private       bool      `json:"private,omitempty"`
	Visibility    string    `json:"visibility,omitempty"`
	CreatedAt     time.Time `json:"created_at,omitzero"`
}

type savedLabel struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type savedFollowUp struct {
	Text string `json:"text"`
	Path string `json:"path,omitempty"`
	Line int    `json:"line,omitempty"`
}

type savedMerged struct {
	PR     int       `json:"pr"`
	Closes []int     `json:"closes,omitempty"`
	PartOf []int     `json:"part_of,omitempty"`
	At     time.Time `json:"at,omitzero"`
}

type savedMain struct {
	Failing    []savedRun `json:"failing,omitempty"`
	GreenAt    time.Time  `json:"green_at"`
	RedFrom    time.Time  `json:"red_from"`
	Red        bool       `json:"red,omitempty"`
	Known      bool       `json:"known,omitempty"`
	Untested   bool       `json:"untested,omitempty"`
	Lost       []savedRun `json:"lost,omitempty"`
	FixRunning bool       `json:"fix_running,omitempty"`
}

type savedRun struct {
	ID           int64      `json:"id"`
	Name         string     `json:"name,omitempty"`
	HeadBranch   string     `json:"head_branch,omitempty"`
	HeadSHA      string     `json:"head_sha,omitempty"`
	Event        string     `json:"event,omitempty"`
	Path         string     `json:"path,omitempty"`
	Status       string     `json:"status,omitempty"`
	Conclusion   string     `json:"conclusion,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	HTMLURL      string     `json:"html_url,omitempty"`
	RunAttempt   int        `json:"run_attempt,omitempty"`
	RunStartedAt *time.Time `json:"run_started_at,omitempty"`
	UpdatedAt    time.Time  `json:"updated_at"`
	Kind         string     `json:"kind,omitempty"`
	// TextID is the run's ID where the code host's IDs aren't numbers.
	TextID string `json:"text_id,omitempty"`
}

// sameRepo stands for the change's own repository in a saved pull request,
// as its head's and its base's: only whether the two are the same is read
// back (fromFork). Saved this way every server copy reads what another
// wrote, whatever its version.
var sameRepo = &savedRepo{FullName: "own/repository"}

func toSavedPull(c codehost.Change) savedPull {
	s := savedPull{Number: c.Number, Title: c.Title, State: "open", Draft: c.Draft, CreatedAt: c.Created, UpdatedAt: c.Updated,
		MergeSHA: c.MergeSHA, Login: c.AuthorLogin, UserType: "User", HeadRef: c.Head, HeadSHA: c.HeadSHA, BaseRepo: sameRepo,
		BaseRef: c.Base, Files: c.Files, Closes: c.Closes, Fixes: c.Fixes, Refs: c.ClosingRefs, PartOf: c.PartOf, AfterText: c.AfterText}
	if c.State != codehost.ChangeOpen {
		s.State = "closed"
	}
	if c.AuthorIsBot {
		s.UserType = "Bot"
	}
	if !c.FromFork {
		s.HeadRepo = sameRepo
	}
	if !c.Closed.IsZero() {
		s.ClosedAt = &c.Closed
	}
	if !c.Merged.IsZero() {
		s.MergedAt = &c.Merged
	}
	for _, l := range c.Labels {
		s.Labels = append(s.Labels, savedLabel{Name: l})
	}
	for _, f := range c.FollowUps {
		s.FollowUps = append(s.FollowUps, savedFollowUp{Text: f.Text, Path: f.Path, Line: f.Line})
	}
	return s
}

// fromFork reports whether the pull request comes from another repository
// than the one it goes to, and also when that isn't known.
func (s savedPull) fromFork() bool {
	if s.HeadRepo == nil || s.HeadRepo.FullName == "" || s.BaseRepo == nil || s.BaseRepo.FullName == "" {
		return true
	}
	return !strings.EqualFold(s.HeadRepo.FullName, s.BaseRepo.FullName)
}

func (s savedPull) pull() codehost.Change {
	c := codehost.Change{Number: s.Number, Ref: "#" + strconv.Itoa(s.Number), Title: s.Title, Head: s.HeadRef, HeadSHA: s.HeadSHA, Base: s.BaseRef,
		AuthorID: s.Login, AuthorLogin: s.Login, AuthorIsBot: s.Login == "" || s.UserType == "" || s.UserType == "Bot", FromFork: s.fromFork(),
		Draft: s.Draft, State: codehost.ChangeOpen, Created: s.CreatedAt, Updated: s.UpdatedAt,
		Files: s.Files, Closes: s.Closes, Fixes: s.Fixes, ClosingRefs: s.Refs, PartOf: s.PartOf, AfterText: s.AfterText}
	if s.State == "closed" {
		c.State = codehost.ChangeClosed
	}
	if s.ClosedAt != nil {
		c.Closed = *s.ClosedAt
	}
	if s.MergedAt != nil {
		c.State, c.Merged, c.MergeSHA = codehost.ChangeMerged, *s.MergedAt, s.MergeSHA
	}
	for _, l := range s.Labels {
		c.Labels = append(c.Labels, l.Name)
	}
	for _, f := range s.FollowUps {
		c.FollowUps = append(c.FollowUps, codehost.FollowUpItem{Text: f.Text, Path: f.Path, Line: f.Line})
	}
	return c
}

// The words a saved run is kept in, unchanged since the first snapshots, so
// every server copy reads what another wrote, whatever its version.
var (
	savedStatuses = map[codehost.RunStatus]string{codehost.RunQueued: "queued", codehost.RunRunning: "in_progress", codehost.RunFinished: "completed"}
	savedFailures = map[codehost.RunFailure]string{codehost.FailureTests: "failure", codehost.FailureTimedOut: "timed_out", codehost.FailureStartup: "startup_failure"}
)

func toSavedRuns(runs []codehost.Run) []savedRun {
	var out []savedRun
	for _, r := range runs {
		s := savedRun{ID: runNumber(r.ID), Name: r.Name, HeadBranch: r.Branch, HeadSHA: r.SHA, Event: r.Event, Path: r.WorkflowPath,
			Status: savedStatuses[r.Status], CreatedAt: r.Created, HTMLURL: r.WebURL, RunAttempt: r.Attempt, UpdatedAt: r.Updated}
		if s.ID == 0 {
			s.TextID = r.ID
		}
		if !r.IsCI() {
			s.Kind = string(r.Kind)
		}
		if !r.Started.IsZero() {
			s.RunStartedAt = &r.Started
		}
		switch {
		case r.Result == codehost.RunPassed:
			s.Conclusion = "success"
		case r.Result == codehost.RunCancelled:
			s.Conclusion = "cancelled"
		case r.Failing():
			s.Conclusion = cmp.Or(savedFailures[r.Failure], "failure")
		case r.Result == codehost.RunFailed:
			s.Conclusion = "neutral" // neither failing nor passed
		}
		out = append(out, s)
	}
	return out
}

func savedRuns(runs []savedRun) []codehost.Run {
	var out []codehost.Run
	for _, s := range runs {
		r := codehost.Run{ID: s.TextID, Name: s.Name, Branch: s.HeadBranch, SHA: s.HeadSHA, Event: s.Event, WorkflowPath: s.Path,
			Kind: codehost.RunKind(s.Kind), Created: s.CreatedAt, WebURL: s.HTMLURL, Attempt: s.RunAttempt, Updated: s.UpdatedAt}
		if s.ID != 0 {
			r.ID = strconv.FormatInt(s.ID, 10)
		}
		if r.Kind == "" {
			r.Kind = codehost.KindCI
		}
		if s.RunStartedAt != nil {
			r.Started = *s.RunStartedAt
		}
		switch s.Status {
		case "":
		case "completed":
			r.Status, r.Finished = codehost.RunFinished, s.UpdatedAt
		case "in_progress":
			r.Status = codehost.RunRunning
		default:
			r.Status = codehost.RunQueued
		}
		switch s.Conclusion {
		case "":
		case "success":
			r.Result = codehost.RunPassed
		case "cancelled":
			r.Result = codehost.RunCancelled
		default:
			r.Result, r.Failure = codehost.RunFailed, codehost.FailureOther
			for f, word := range savedFailures {
				if word == s.Conclusion {
					r.Failure = f
				}
			}
		}
		out = append(out, r)
	}
	return out
}

// encodePart is snap's part, encoded to be saved.
func encodePart(snap *snapshot, part int) ([]byte, error) {
	s := savedSnapshot{V: savedVersion}
	switch part {
	case partInfo:
		s.Branch = snap.branch
	case partPulls:
		files := map[int][]string{}
		for _, f := range snap.inFlight {
			if f.PR > 0 {
				files[f.PR] = f.Paths
			}
		}
		left := maxSavedFiles
		s.Pulls = make([]savedPull, 0, len(snap.open))
		for _, p := range snap.open {
			sp := toSavedPull(p)
			if fs, ok := files[p.Number]; ok && p.HeadSHA != "" && len(fs) <= left {
				left -= len(fs)
				sp.Changed = &savedChangedFiles{SHA: p.HeadSHA, Files: fs}
				if sp.Changed.Files == nil {
					sp.Changed.Files = []string{}
				}
			}
			s.Pulls = append(s.Pulls, sp)
		}
	case partRecent:
		s.Branch, s.MergeHours = snap.branch, snap.signals.MergeHours
		for _, m := range snap.merged {
			s.Merged = append(s.Merged, savedMerged{PR: m.pr, Closes: m.closes, PartOf: m.partOf, At: m.at})
		}
	case partQueue:
		s.Queue = snap.signals.CIQueue
	case partMain:
		s.Branch = snap.branch
		s.Main = &savedMain{Failing: toSavedRuns(snap.failing), GreenAt: snap.greenAt, RedFrom: snap.redFrom,
			Red: snap.signals.MainRed, Known: snap.mainKnown, Untested: snap.mainUntested, Lost: toSavedRuns(snap.lost), FixRunning: snap.mainFixRunning}
	default:
		return nil, errors.New("route: no such snapshot part")
	}
	b, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	if len(b) > maxSavedBytes {
		return nil, errors.New("route: snapshot part too big to save")
	}
	return b, nil
}

// decodePart reads a saved part, refusing one from another version or
// with fields this version doesn't know.
func decodePart(data []byte) (savedSnapshot, error) {
	var s savedSnapshot
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&s); err != nil {
		return savedSnapshot{}, err
	}
	if _, err := d.Token(); err != io.EOF {
		return savedSnapshot{}, errors.New("route: data after the saved part")
	}
	if s.V != savedVersion {
		return savedSnapshot{}, errors.New("route: saved part of version " + strconv.Itoa(s.V))
	}
	return s, nil
}

// loadSaved looks once for repo's saved parts, when this copy has no
// snapshot of it yet, and keeps what it finds as the base of the next
// read (seed). Parts read less than ttl ago are kept; recent and main only
// with the default branch they were read for. The open pull requests'
// files at their heads are kept from any saved list (pullFiles). A
// database error, or a part it can't read, leaves the part out: it is
// read from the git host.
func (r *Router) loadSaved(ctx context.Context, repo string, ttl time.Duration) {
	if r.Saved == nil || ttl <= 0 {
		return
	}
	key := strings.ToLower(repo)
	now := r.now()
	r.mu.Lock()
	if r.saved.loaded == nil {
		r.saved.loaded = listcache.NewLRU[string, bool](maxLast, maxLast, repoOwner)
	}
	if _, ok := r.saved.loaded.Get(key); ok || r.cachedLocked(key) != nil || r.last[key] != nil {
		r.mu.Unlock()
		return
	}
	r.saved.loaded.Put(key, true)
	r.mu.Unlock()

	// Older rows too: the files of an open pull request's head don't
	// change, so they are used whatever the age of the list they came with.
	rows, err := r.Saved.SnapshotParts(ctx, repo, now.Add(-savedKeep))
	if err != nil {
		r.logger().Warn("route: couldn't read the saved snapshot; reading the git host", "repo", repo, "err", err)
		return
	}
	var got [nParts]*savedSnapshot
	var at [nParts]time.Time
	var young [nParts]bool
	for _, row := range rows {
		part, ok := partByName(row.Part)
		if !ok || row.ReadAt.After(now) {
			continue // a part this version doesn't know, or read in the future
		}
		s, err := decodePart(row.Data)
		if err != nil {
			continue // saved by another version: read again
		}
		got[part], at[part], young[part] = &s, row.ReadAt, now.Sub(row.ReadAt) < ttl
	}
	files := map[string]prFiles{}
	if s := got[partPulls]; s != nil {
		for _, sp := range s.Pulls {
			if c := sp.Changed; c != nil && c.SHA != "" && c.SHA == sp.HeadSHA {
				files[key+"#"+strconv.Itoa(sp.Number)] = prFiles{sha: c.SHA, files: c.Files, hasFile: true}
			}
		}
	}
	// Recent and main count only for the default branch they were read
	// for: the saved one, or, when that is too old, the one main's runs
	// were read for (the read of the branch then tells whether they
	// still count, as for a part read in memory).
	seed := &snapshot{repo: repo, built: now}
	switch {
	case young[partInfo]:
		seed.branch = got[partInfo].Branch
	case young[partMain]:
		seed.branch = got[partMain].Branch
	case young[partRecent]:
		seed.branch = got[partRecent].Branch
	}
	found := false
	if young[partInfo] && seed.branch != "" {
		seed.partAt[partInfo], found = at[partInfo], true
	}
	if s := got[partPulls]; young[partPulls] {
		seed.partAt[partPulls], found = at[partPulls], true
		seed.open = make([]codehost.Change, 0, len(s.Pulls))
		for _, sp := range s.Pulls {
			seed.open = append(seed.open, sp.pull())
		}
	}
	if s := got[partRecent]; young[partRecent] && s.Branch != "" && s.Branch == seed.branch {
		seed.partAt[partRecent], seed.signals.MergeHours, found = at[partRecent], s.MergeHours, true
		for _, m := range s.Merged {
			seed.merged = append(seed.merged, mergedCloses{pr: m.PR, closes: m.Closes, partOf: m.PartOf, at: m.At})
		}
	}
	if s := got[partQueue]; young[partQueue] {
		seed.partAt[partQueue], seed.signals.CIQueue, found = at[partQueue], s.Queue, true
	}
	if s := got[partMain]; young[partMain] && s.Main != nil && s.Branch != "" && s.Branch == seed.branch {
		m := s.Main
		seed.partAt[partMain], found = at[partMain], true
		seed.failing, seed.greenAt, seed.redFrom = savedRuns(m.Failing), m.GreenAt, m.RedFrom
		seed.signals.MainRed, seed.mainKnown, seed.lost, seed.mainFixRunning = m.Red, m.Known, savedRuns(m.Lost), m.FixRunning
		seed.mainUntested = m.Untested
	}
	if !found {
		seed = nil
	}

	var was map[string]int
	if s := got[partPulls]; s != nil {
		for _, sp := range s.Pulls {
			if sp.HeadRef != "" && (sp.HeadRepo == nil || strings.EqualFold(sp.HeadRepo.FullName, repo)) {
				if was == nil {
					was = map[string]int{}
				}
				was[sp.HeadRef] = sp.Number
			}
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cachedLocked(key) != nil || r.last[key] != nil {
		return // read while this was loading: that read is newer
	}
	if was != nil {
		if r.saved.was == nil {
			r.saved.was = listcache.NewLRU[string, map[string]int](maxLast, maxLast, repoOwner)
		}
		r.saved.was.Put(key, was)
	}
	if seed != nil {
		if r.saved.seed == nil {
			r.saved.seed = listcache.NewLRU[string, *snapshot](maxLast, maxLast, repoOwner)
		}
		// Its parts' change counts are those at start (zero): a webhook
		// since start makes the parts it changed read again.
		r.saved.seed.Put(key, seed)
	}
	if r.files == nil {
		r.files = map[string]prFiles{}
	}
	for k, f := range files {
		if _, ok := r.files[k]; !ok {
			r.files[k] = f
		}
	}
	if seed != nil && seed.signals.MainRed && !seed.partAt[partMain].IsZero() {
		// Red as saved: going green later says main was fixed (noteMain).
		if r.red == nil {
			r.red = map[string]bool{}
		}
		r.red[key] = true
	}
}

// takeSeed is key's saved base, once. The caller holds r.mu.
func (r *Router) takeSeed(key string) *snapshot {
	if r.saved.seed == nil {
		return nil
	}
	s, _ := r.saved.seed.Get(key)
	r.saved.seed.Delete(key)
	return s
}

// takeWas is key's branches that had an open pull request when the parts
// were saved, once. The caller holds r.mu.
func (r *Router) takeWas(key string) map[string]int {
	if r.saved.was == nil {
		return nil
	}
	w, _ := r.saved.was.Get(key)
	r.saved.was.Delete(key)
	return w
}

// releaseClosedBranches ends the claims on the branches of pull requests
// that were open when the saved parts were written and are not in open, the
// open list just read from the git host: they merged or closed while no
// copy ran, so their claims would hold their files until they expire. A
// merged one is released (pr_merged); one closed without merging only tells
// its agent to stop (pr_closed) and keeps the claim, as the webhook does. It
// reads nothing more. A list that may have been cut off (maxCachedPulls)
// proves nothing and ends nothing; an end that fails is tried again at the
// next read of the list. merged: whether a pull request number is known to
// have merged.
func (r *Router) releaseClosedBranches(repo string, was map[string]int, open []codehost.Change, merged func(pr int) bool) {
	if len(was) == 0 || r.Leases == nil {
		return
	}
	key := strings.ToLower(repo)
	if len(open) >= maxCachedPulls {
		return
	}
	still := map[string]bool{}
	for _, p := range open {
		still[p.Head] = true
	}
	retry := map[string]int{}
	for branch, pr := range was {
		if still[branch] {
			continue
		}
		// As the webhook does (internal/web/webhook.go): a merge releases the
		// claim; a pull request closed without merging only tells its agent
		// to stop, and the claim stays until it is given back or runs out,
		// so a reopen can renew it (docs/connector.md, pr_closed).
		var n int
		var err error
		if merged(pr) {
			n, err = r.Leases.ReleaseTaskEnded(repo, branch, "done", lease.EndPRMerged)
		} else {
			n, err = r.Leases.MarkEnded(repo, branch, lease.EndPRClosed)
		}
		if err != nil {
			r.logger().Warn("route: couldn't end a claim whose pull request closed while no copy ran", "repo", repo, "task", branch, "err", err)
			retry[branch] = pr
			continue
		}
		if n > 0 {
			r.logger().Info("claim ended: its pull request closed while no copy ran", "repo", repo, "task", branch)
		}
	}
	if len(retry) > 0 {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.saved.was == nil {
			r.saved.was = listcache.NewLRU[string, map[string]int](maxLast, maxLast, repoOwner)
		}
		if w, _ := r.saved.was.Get(key); w == nil {
			r.saved.was.Put(key, retry)
		}
	}
}

// noteSavedLocked queues the parts snap read fresh (fresh) to be saved,
// unless a webhook changed them since. The caller holds r.mu.
func (r *Router) noteSavedLocked(key string, snap *snapshot, fresh [nParts]bool) {
	if r.Saved == nil || snap.settingsErr != nil {
		return
	}
	cur := r.partsFor(key).gen
	for part, ok := range fresh {
		if ok && cur[part] == snap.parts[part] {
			r.queueSavedLocked(savedKey{key, part}, savedWrite{at: snap.partAt[part], snap: snap})
		}
	}
}

// dropSavedLocked queues drops of key's parts whose change count moved
// from before. The caller holds r.mu.
func (r *Router) dropSavedLocked(key string, before partGens, now time.Time) {
	if r.Saved == nil {
		return
	}
	cur := r.partsFor(key).gen
	for part := range cur {
		if cur[part] != before[part] {
			r.queueSavedLocked(savedKey{key, part}, savedWrite{at: now})
		}
	}
}

// queueSavedLocked keeps w as the latest write of k and makes sure a
// write is coming: within dropDelay for a drop, savedDelay for a save. A
// save replaces a drop waiting for its part: noteSavedLocked checked that
// its read started after the change. A save past the cap of waiting
// writes is left out (read again by the next copy); a drop always waits.
// With SaveDelay below zero nothing is written until FlushSaved. The
// caller holds r.mu.
func (r *Router) queueSavedLocked(k savedKey, w savedWrite) {
	if r.saved.pend == nil {
		r.saved.pend = map[savedKey]savedWrite{}
	}
	if _, ok := r.saved.pend[k]; !ok && w.snap != nil && len(r.saved.pend) >= maxSavedRows {
		return
	}
	r.saved.pend[k] = w
	delay := r.SaveDelay
	if delay == 0 {
		delay = savedDelay
	}
	if w.snap == nil {
		delay = min(delay, dropDelay)
	}
	switch {
	case r.SaveDelay < 0, r.SaveNow:
		// Nothing is armed: with SaveNow the caller writes it (SaveWaiting)
		// once it has let go of r.mu.
	case r.saved.timer == nil:
		r.saved.timer, r.saved.due = time.AfterFunc(delay, r.writeSavedLater), time.Now().Add(delay)
	case time.Now().Add(delay).Before(r.saved.due):
		// A drop behind saves: written sooner, with them.
		r.saved.timer.Reset(delay)
		r.saved.due = time.Now().Add(delay)
	}
}

// SaveWaiting is the write in requests mode (SaveNow, #4906): it writes the
// parts waiting now, before the call or reply that queued them ends, since
// a host can stop an idle copy at any moment and a timer would never fire.
// Callers have let go of r.mu. A write that fails leaves its parts waiting
// as drops, and the next call (any change, in any repository) writes them
// again. Without SaveNow it does nothing: the timer writes.
func (r *Router) SaveWaiting() {
	if r == nil || !r.SaveNow || r.Saved == nil {
		return
	}
	r.mu.Lock()
	waiting := len(r.saved.pend) > 0
	r.mu.Unlock()
	if waiting {
		r.writeSavedLater()
	}
}

// writeSavedLater is the timer's write.
func (r *Router) writeSavedLater() {
	r.mu.Lock()
	r.saved.timer = nil
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), savedWriteTime)
	defer cancel()
	if err := r.FlushSaved(ctx); err != nil {
		r.logger().Warn("route: couldn't save snapshot parts; a new copy reads them from the git host", "err", err)
	}
}

// FlushSaved writes the saved snapshot parts waiting to be written now (at
// shutdown, so the next copy starts from them). After a failed write,
// every part it held waits to be written again as a drop, on a timer that
// backs off while writes keep failing.
func (r *Router) FlushSaved(ctx context.Context) error {
	if r == nil || r.Saved == nil {
		return nil
	}
	r.saved.writing.Lock()
	defer r.saved.writing.Unlock()
	r.mu.Lock()
	batch := r.saved.pend
	r.saved.pend = nil
	r.mu.Unlock()
	if len(batch) == 0 {
		return nil
	}
	parts := make([]store.SnapshotPart, 0, len(batch))
	for k, w := range batch {
		p := store.SnapshotPart{Repo: k.repo, Part: partNames[k.part], ReadAt: w.at}
		if w.snap != nil {
			data, err := encodePart(w.snap, k.part)
			if err != nil {
				data = nil // too big to save: dropped instead, read again by the next copy
			}
			p.Data = data
		}
		parts = append(parts, p)
	}
	err := r.Saved.WriteSnapshotParts(ctx, parts, savedKeep, maxSavedRows)
	if err == nil {
		r.mu.Lock()
		r.saved.fails = 0
		r.mu.Unlock()
		return nil
	}
	// Not written: each part waits again as a drop at its time (fail
	// closed: a save that didn't land may have been meant to replace a
	// drop it was queued over), unless something newer waits for it.
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, w := range batch {
		if _, newer := r.saved.pend[k]; newer {
			continue
		}
		if r.saved.pend == nil {
			r.saved.pend = map[savedKey]savedWrite{}
		}
		r.saved.pend[k] = savedWrite{at: w.at}
	}
	// Drops wait for no other traffic: one retry timer (none if a write
	// timer is already armed), backing off while writes keep failing.
	r.saved.fails++
	if r.SaveDelay >= 0 && !r.SaveNow && r.saved.timer == nil && len(r.saved.pend) > 0 {
		base := dropDelay
		if r.SaveDelay > 0 {
			base = min(base, r.SaveDelay)
		}
		delay := base << min(r.saved.fails-1, maxRetryDoublings)
		r.saved.retryIn = delay
		r.saved.timer, r.saved.due = time.AfterFunc(delay, r.writeSavedLater), time.Now().Add(delay)
	}
	return err
}
