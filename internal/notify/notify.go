// Package notify keeps each person's notifications: alerts about a
// repository, changes on the pull requests they follow, and (once the
// security reviewer is built) security finding notices (docs/design/launch,
// "A ready-made team", part 3: "Notifications" and "Follow a pull
// request").
//
// It decides from facts only: Mergepace's own events and Stuck now items
// become drafts (Draft), and Deliver hands each draft to the people it is
// for. Who those are is a fact too: a pull request's followers; for alerts,
// people with write access who have seen the repository in the last 30
// days; for security notices, its admins. The texts hold numbers, refs and
// Mergepace's own words, never pull request titles or other outside text.
//
// What is kept is bounded: at most MaxPerPerson notifications per person,
// each for KeepFor; at most MaxFollows followed pull requests per person,
// each for at most FollowFor. A Store keeps them (the database in
// production, Memory in tests), so they survive a restart, and a
// notification's key makes delivering the same change twice, from a
// second server copy or after a restart, add it once.
package notify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Limits from the design.
const (
	// MaxPerPerson: notifications kept per person, the newest.
	MaxPerPerson = 500
	// KeepFor: how long a notification is kept.
	KeepFor = 30 * 24 * time.Hour
	// MaxFollows: pull requests one person follows at a time.
	MaxFollows = 50
	// FollowFor: a follow ends after this, if its pull request is still
	// open.
	FollowFor = 7 * 24 * time.Hour
	// SeenFor: alerts go to people with write access who have seen the
	// repository within this.
	SeenFor = 30 * 24 * time.Hour
)

// Kinds of notifications.
const (
	// On a followed pull request.
	KindMerged       = "pr_merged"
	KindClosed       = "pr_closed"
	KindChangesAsked = "changes_asked"
	KindCIRed        = "ci_red"
	KindStuck        = "stuck"
	// KindCINotRun: no job of the pull request's CI got a runner, so
	// nothing was tested (a Stuck now item, #1339).
	KindCINotRun = "ci_not_run"
	// KindOtherCheckFailed: only checks from other apps that aren't
	// required failed on the pull request (a website preview), so no
	// builder is started; a person must look (a Stuck now item, #1365).
	KindOtherCheckFailed = "other_check_failed"
	// Alerts about a repository.
	KindMainRed        = "main_red"
	KindPaused         = "paused_everything"
	KindLauncherBroken = "launcher_broken"
	KindCINotStarted   = "ci_not_started"
	// KindDeployMissing: the default branch's newest commit isn't
	// deployed an hour after its CI passed, though deploys normally
	// follow (the deploy fact, #860; DeployMissing).
	KindDeployMissing = "deploy_missing"
	// The fix lines that end a problem above (Fold pairs them): tests on
	// main pass again, a launcher works again.
	KindMainGreen     = "main_green"
	KindLauncherFixed = "launcher_fixed"
	// KindAgentMerged: in Hand out work, where people merge, an agent's
	// account merged an agent pull request (trust design, section 1).
	KindAgentMerged = "agent_merged_in_hand_out"
	// Alerts about a limit holding work back, for the repository's admins
	// (#883): most of today's start budget is used, all of it is, or
	// another limit has held waiting work for LimitHeldAfter.
	KindBudgetNear   = "budget_near"
	KindBudgetUsedUp = "budget_used_up"
	KindLimitHeld    = "limit_held"
	// KindModelChecksUsedUp: the month's model checks for stuck-work
	// recovery are used up, for the repository's admins (#138). News: it
	// needs nothing, and recovery uses Mergepace's rules until the month
	// ends.
	KindModelChecksUsedUp = "model_checks_used_up"
	// KindSecurity: a security finding notice, for the repository's admins
	// only; its details never go in a notification.
	KindSecurity = "security_finding"
	// KindSettingsLooser: a saved change made a rule, the mode or a limit
	// looser (#3131). It goes to every admin, the person who made it
	// included, and stays until each one keeps it or undoes it. It is not
	// a setting people can turn off: there is no such setting.
	KindSettingsLooser = "settings_looser"
	// KindSuggestionApplied: Mergepace applied an auto suggestion
	// ("Mergepace [did X] because [numbers]. Undo"), for the repository's
	// admins. It is news: it needs nothing, and Undo is one button.
	KindSuggestionApplied = "suggestion_applied"
	// KindSettingsKept: the marker "Keep it" leaves for one person. It is
	// never shown (List and ForDigest drop it); it hides that person's
	// notices of the same setting up to the one they kept.
	KindSettingsKept = "settings_kept"
)

// Audience is who a draft is for.
type Audience int

const (
	// Followers: the people following the draft's pull request.
	Followers Audience = iota
	// Writers: people with write access who have seen the repository
	// within SeenFor (alerts).
	Writers
	// Admins: the repository's admins who have seen it within SeenFor
	// (security notices, limits holding work back).
	Admins
)

// Item is one notification in a person's list.
type Item struct {
	ID   int64  `json:"id"`
	Repo string `json:"repo"`
	PR   int    `json:"pr,omitempty"`
	Kind string `json:"kind"`
	// Text says what happened, in plain words.
	Text string `json:"text"`
	// Link is where to look: a pull request on the code host, or the
	// repository's page on Mergepace.
	Link string `json:"link,omitempty"`
	// At is when it was delivered (Deliver sets it).
	At time.Time `json:"at"`
	// New: it came after the person last opened their list.
	New bool `json:"new"`
	// Person is the code host account ID it is for; Key tells one change from
	// another (the same change is kept once per person).
	Person int64  `json:"-"`
	Key    string `json:"-"`
}

// Follow is one person following one pull request.
type Follow struct {
	Person int64     `json:"-"`
	Login  string    `json:"-"`
	Repo   string    `json:"repo"`
	PR     int       `json:"pr"`
	Since  time.Time `json:"since"`
	Ends   time.Time `json:"ends"`
}

// Viewer is a signed-in person who opened a repository's pages, with the
// access they had then ("admin", "maintain", "write", "triage", "read").
type Viewer struct {
	Person int64
	Login  string
	Repo   string
	Access string
	Seen   time.Time
	// First is when they first opened it (within SeenFor of each later
	// look; zero when unknown, then Seen counts). Alerts about what
	// happened before it don't reach them.
	First time.Time
}

// Writes says the access lets the person change things (write or more).
func Writes(access string) bool {
	return access == "admin" || access == "maintain" || access == "write"
}

// Reads says the access lets the person see the repository (read or
// more); anything else ("none", "", unknown) doesn't.
func Reads(access string) bool {
	return Writes(access) || access == "triage" || access == "read"
}

// ErrTooManyFollows: the person already follows MaxFollows pull requests.
var ErrTooManyFollows = fmt.Errorf("You already follow %d pull requests, the most at once. Unfollow one on Needs you, then try again.", MaxFollows)

// Store keeps notifications, follows and who saw which repository.
// Repository names compare in any case.
type Store interface {
	// AddItems keeps items, each once per person and key, and then only
	// each person's newest MaxPerPerson. A settings_looser item replaces
	// that person's older one for the same repository and setting
	// (LooserFamily), so changing one setting again and again keeps one
	// notice. It says how many were new.
	AddItems(ctx context.Context, items []Item) (int, error)
	// Items are the person's notifications at or after since, newest
	// first, at most limit (and never older than KeepFor).
	Items(ctx context.Context, person int64, since time.Time, limit int) ([]Item, error)
	// ReadUntil is when the person last opened their list (zero: never);
	// MarkRead sets it.
	ReadUntil(ctx context.Context, person int64) (time.Time, error)
	MarkRead(ctx context.Context, person int64, at time.Time) error

	// AddFollow starts (or renews) a follow; ErrTooManyFollows when the
	// person already follows MaxFollows other pull requests.
	AddFollow(ctx context.Context, f Follow, now time.Time) error
	// EndFollow ends one person's follow; it says whether there was one.
	EndFollow(ctx context.Context, person int64, repo string, pr int) (bool, error)
	// EndFollows ends every follow of a pull request (it merged or closed).
	EndFollows(ctx context.Context, repo string, pr int) error
	// Follows are the person's follows still running at now, newest first.
	Follows(ctx context.Context, person int64, now time.Time) ([]Follow, error)
	// Followers are the follows of repo still running at now; pr 0: of
	// every pull request there.
	Followers(ctx context.Context, repo string, pr int, now time.Time) ([]Follow, error)
	// FollowedRepos are the repositories with a follow running at now.
	FollowedRepos(ctx context.Context, now time.Time) ([]string, error)

	// SeeRepo records that a person opened a repository's pages.
	SeeRepo(ctx context.Context, v Viewer) error
	// Viewers are the people who saw repo at or after since.
	Viewers(ctx context.Context, repo string, since time.Time) ([]Viewer, error)
	// ViewedRepos are the repositories someone saw at or after since.
	ViewedRepos(ctx context.Context, since time.Time) ([]string, error)

	// Clean deletes what is past its time: notifications older than
	// KeepFor, ended follows, and views older than SeenFor.
	Clean(ctx context.Context, now time.Time) error
}

// ErrOff: notifications need the database (and sign-in with the code host, to
// know who each person is).
var ErrOff = errors.New("notifications need a database: start Mergepace with DATABASE_URL set")

// List is a person's list for the bell and the API: their newest
// notifications (at most limit, at most MaxPerPerson), each marked New when
// it came after they last opened the list.
func List(ctx context.Context, st Store, person int64, limit int, now time.Time) ([]Item, error) {
	if limit <= 0 || limit > MaxPerPerson {
		limit = MaxPerPerson
	}
	// Read all the kept ones, so a problem's repeats and its fix fold
	// into one line wherever the limit falls.
	items, err := st.Items(ctx, person, now.Add(-KeepFor), MaxPerPerson)
	if err != nil {
		return nil, err
	}
	read, err := st.ReadUntil(ctx, person)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].New = items[i].At.After(read)
	}
	items = Fold(HideKept(items))
	if len(items) > limit {
		items = items[:limit]
	}
	return items, nil
}

// Unread counts the lines of the person's list marked New: the same count
// on every page, the bell and the API (List folds repeats first).
func Unread(ctx context.Context, st Store, person int64, now time.Time) (int, error) {
	items, err := List(ctx, st, person, MaxPerPerson, now)
	n := 0
	for _, it := range items {
		if it.New {
			n++
		}
	}
	return n, err
}

// ForDigest is what the digest (#155) sends a person: their notifications
// since its last send, oldest first, the same items the list shows.
func ForDigest(ctx context.Context, st Store, person int64, since, now time.Time) ([]Item, error) {
	if old := now.Add(-KeepFor); since.Before(old) {
		since = old
	}
	items, err := st.Items(ctx, person, since, MaxPerPerson)
	if err != nil {
		return nil, err
	}
	items = HideKept(items)
	for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
		items[i], items[j] = items[j], items[i]
	}
	return items, nil
}

// CleanText keeps text short and on one line, for the texts a draft
// builds from Mergepace's own words.
func CleanText(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		s = string(r[:n-1]) + "…"
	}
	return s
}

// DeployMissing is the deploy_missing alert for repo's writers: commit,
// the newest on branch, isn't deployed though its CI passed an hour ago and
// deploys normally follow (launch design, part 3, "Deploy fact"). It comes
// once per commit (the commit is in its key), from any server copy, and
// is still true when delivered, so anyone who looks at the repository gets
// it. The text is Mergepace's own words, the branch and the short commit.
func DeployMissing(repo, branch, commit string, l Links) (Draft, bool) {
	commit = strings.ToLower(strings.TrimSpace(commit))
	if repo == "" || commit == "" {
		return Draft{}, false
	}
	short := commit[:min(len(commit), 12)]
	branch = CleanText(branch, 100)
	if branch == "" {
		branch = "the default branch"
	}
	d := Draft{To: Writers, Item: Item{Repo: repo, Kind: KindDeployMissing, Link: l.repo(repo)}}
	d.Text = fit(fmt.Sprintf("The latest commit on %s in %s isn't deployed yet. Check your deploy.", branch, repo),
		"The latest commit in "+repo+" isn't deployed yet. Check your deploy.")
	d.Key = KindDeployMissing + ":" + short
	return d, true
}

// SecurityPath is the repository's Security page, under its address on
// Mergepace, where a security notice leads.
const SecurityPath = "/security"

// SecurityFinding is the security_finding notice for repo's admins only:
// a security reviewer run sent finding id at at (launch design, "A
// ready-made team", Security reviewer). Its text is always "Security
// finding in <repo>: open Mergepace" and it leads to the Security page:
// never the finding's title, severity, files or details, which stay
// sealed there. The key holds the finding's ID, so each finding is one
// notice per admin, from any server copy.
func SecurityFinding(repo, id string, at time.Time, l Links) (Draft, bool) {
	id = strings.TrimSpace(id)
	if repo == "" || id == "" || strings.ContainsAny(id, ": ") || at.IsZero() {
		return Draft{}, false
	}
	link := l.repo(repo)
	if link != "" {
		link = strings.TrimRight(link, "/") + SecurityPath
	}
	d := Draft{To: Admins, Happened: at, Item: Item{Repo: repo, Kind: KindSecurity, Link: link, At: at}}
	d.Text = "A security reviewer found something in " + repo + ". Open it to read more."
	d.Key = KindSecurity + ":" + id
	return d, true
}

// SettingsLooser is the settings_looser notice for repo's admins: who made
// what looser (name: before → after) at at. It reads "octo-owner made this
// looser in acme/app: Agent starts a day: 200 → 1,000." and leads to Settings ›
// What changed here, where Undo restores the old value (asking first). A
// change that isn't a saved setting leads to where it is undone instead:
// undoAt is that page's path under the repository ("/setup#...", "" for
// What changed here). The
// key holds the setting and who changed it, so several changes by one person
// to one setting before anyone looks show as one notice, the newest
// (HideKept), and "Keep it" covers all of them; another person's change to
// it is a notice of its own. Words are Mergepace's own and the setting's value,
// never outside text.
func SettingsLooser(repo, who, setting, change string, at time.Time, l Links) (Draft, bool) {
	return SettingsLooserAt(repo, who, setting, change, "", at, l)
}

// SettingsLooserAt is SettingsLooser for a change that is undone on
// another page: undoAt is its path under the repository ("/setup#...").
// "" leads to Settings › What changed here.
func SettingsLooserAt(repo, who, setting, change, undoAt string, at time.Time, l Links) (Draft, bool) {
	link := strings.TrimRight(l.repo(repo), "/")
	if link != "" {
		// What changed here and Setup are panels of Settings, not pages of
		// the repository's own.
		settings := strings.TrimSuffix(link, "/r/"+repo) + "/settings?repo=" + repo + "&open="
		if row, ok := strings.CutPrefix(undoAt, "/setup"); ok {
			link = settings + "setup" + row
		} else if strings.HasPrefix(undoAt, "/") {
			link += undoAt
		} else {
			link = settings + "changes"
		}
	}
	return settingsLooser(repo, who, setting, change, link, at)
}

// SettingsLooserTo is SettingsLooser for a change that is undone on a page
// outside Mergepace (the code host's): link is that page's absolute address,
// which the caller built itself. Anything but an http(s) address leads to
// Settings › What changed here instead.
func SettingsLooserTo(repo, who, setting, change, link string, at time.Time, l Links) (Draft, bool) {
	if !strings.HasPrefix(link, "https://") && !strings.HasPrefix(link, "http://") {
		return SettingsLooserAt(repo, who, setting, change, "", at, l)
	}
	return settingsLooser(repo, who, setting, change, link, at)
}

func settingsLooser(repo, who, setting, change, link string, at time.Time) (Draft, bool) {
	slug := settingSlug(setting)
	if repo == "" || slug == "" || at.IsZero() {
		return Draft{}, false
	}
	d := Draft{To: Admins, Happened: at, By: strings.TrimSpace(who), Item: Item{Repo: repo, Kind: KindSettingsLooser, Link: link, At: at}}
	d.Text = withTail(CleanText(who, 20)+looserNamed+repo+": ", CleanText(change, 300)+".", CleanText(who, 15)+looserShort+repo+". Undo it if wrong.")
	d.Key = fmt.Sprintf("%s:%s:%s:%s:%d", KindSettingsLooser, strings.ToLower(repo), slug, byKey(d.By), at.UnixNano())
	return d, true
}

// settingSlug is a setting's name as a key part: lower case words with no
// colons.
func settingSlug(name string) string {
	return strings.ReplaceAll(strings.ToLower(strings.Join(strings.Fields(name), "-")), ":", "")
}

// byKey is who made a change as a key part: short, whatever the name.
func byKey(who string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(who)))
	return hex.EncodeToString(sum[:6])
}

// LooserFamily is the key prefix shared by the settings_looser notices of
// one setting changed by one person ("settings_looser:repo:setting:who:",
// the time left off), for a store that replaces a person's older notice of
// the family when a new one is added (#3771). Notices about two people's
// changes are never one family: each person is asked about the other's and
// not about their own (OwnLooser), so neither may stand in for the other. ok is false for any other item.
func LooserFamily(it Item) (prefix string, at int64, ok bool) {
	if it.Kind != KindSettingsLooser {
		return "", 0, false
	}
	fam, at, ok := looserKey(KindSettingsLooser, it.Key)
	if !ok {
		return "", 0, false
	}
	return KindSettingsLooser + ":" + fam + ":", at, true
}

// looserKey reads a settings_looser or settings_kept key: the repository,
// the setting and who changed it (notices saved before leave that out), and when (Unix nanoseconds). ok is false for any
// other key.
func looserKey(kind, key string) (family string, at int64, ok bool) {
	parts := strings.Split(key, ":")
	if len(parts) < 4 || parts[0] != kind {
		return "", 0, false
	}
	n, err := strconv.ParseInt(parts[len(parts)-1], 10, 64)
	if err != nil {
		return "", 0, false
	}
	return strings.Join(parts[1:len(parts)-1], ":"), n, true
}

// Keep is "Keep it": it clears the settings_looser notice id for this
// person only, and with it the older ones of its family (LooserFamily), by leaving
// a marker (KindSettingsKept) in their own list. It says whether id was one
// of their settings_looser notices. A newer change to the setting comes as
// a new notice.
func Keep(ctx context.Context, st Store, person, id int64, now time.Time) (bool, error) {
	items, err := st.Items(ctx, person, now.Add(-KeepFor), MaxPerPerson)
	if err != nil {
		return false, err
	}
	for _, it := range items {
		if it.ID != id || it.Kind != KindSettingsLooser {
			continue
		}
		fam, at, ok := looserKey(KindSettingsLooser, it.Key)
		if !ok {
			return false, nil
		}
		_, err := st.AddItems(ctx, []Item{{Person: person, Repo: it.Repo, Kind: KindSettingsKept, At: now,
			Key: fmt.Sprintf("%s:%s:%d", KindSettingsKept, fam, at)}})
		return err == nil, err
	}
	return false, nil
}

// HideKept drops the settings_kept markers and the settings_looser notices
// they cover, and shows one notice for each family (LooserFamily): the newest. items are
// newest first and one person's.
func HideKept(items []Item) []Item {
	kept := map[string]int64{}
	found := false
	for _, it := range items {
		if it.Kind == KindSettingsKept {
			found = true
			if fam, at, ok := looserKey(KindSettingsKept, it.Key); ok {
				kept[strings.ToLower(it.Repo)+"|"+fam] = max(kept[strings.ToLower(it.Repo)+"|"+fam], at)
			}
		}
		if it.Kind == KindSettingsLooser {
			found = true
		}
	}
	if !found {
		return items
	}
	seen := map[string]bool{}
	out := make([]Item, 0, len(items))
	for _, it := range items {
		switch it.Kind {
		case KindSettingsKept:
			continue
		case KindSettingsLooser:
			fam, at, ok := looserKey(KindSettingsLooser, it.Key)
			k := strings.ToLower(it.Repo) + "|" + fam
			if ok && (at <= kept[k] || seen[k]) {
				continue
			}
			seen[k] = true
		}
		out = append(out, it)
	}
	return out
}
