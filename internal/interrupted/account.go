package interrupted

import (
	"context"
	"hash/fnv"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Account holds (docs/design/resume/README.md, section 5; #1468). Credits
// belong to an account: one run that stopped for credits holds every
// launcher whose runs sign in as that account, and one run of that account
// that calls in again frees them all. While an account is held, one start
// tries whether its credits are back: at the reset time when the stop said
// it, else 30 minutes after the stop, then every hour. A reset more than a
// day away is tried once a day until then. Once a run calls in, the
// account's launchers follow over FollowSpread, each at its own time,
// never all at once.
//
// A hold never marks a launcher as stopped (broken): its tries don't count
// toward launcher.Broken (launcher.CreditsTryNote), and the hold ends by
// itself. It only takes launchers away from a run: the starts a day, the
// pace, a pause and Watch only still decide every start, the try included.

const (
	// FirstTry is how long after a stop with no reset time its first try
	// comes.
	FirstTry = 30 * time.Minute
	// TryEvery is the wait after each try that didn't free the account
	// (and after a known reset has passed).
	TryEvery = time.Hour
	// TryDaily is the longest wait between tries before a known reset: a
	// reset more than a day away is tried again each day.
	TryDaily = 24 * time.Hour
	// TryHeadStart is how long the repository whose run stopped has a due
	// try to itself. Any other repository whose launchers sign in as the
	// account may take it after that and its own place in FollowSpread
	// (TryAt), so a hold whose own repository can't make the try (no
	// launcher that can start a builder, no builder work, gone quiet or
	// disconnected) never waits for good.
	TryHeadStart = 5 * time.Minute
	// FollowSpread is how long after the account is freed its launchers
	// all start again, each at its own place in it (FollowOffset).
	FollowSpread = 5 * time.Minute
	// AccountKeep is how long a freed hold is kept before it is deleted.
	AccountKeep = 7 * 24 * time.Hour
	// MaxReset is the latest reset a stop may name, from its time: a later
	// one counts as MaxReset (tried daily until then all the same).
	MaxReset = 31 * 24 * time.Hour
	// MaxAnswers is how many of the platform's answers to tries a hold
	// keeps, the newest.
	MaxAnswers = 10
	// AnswerChars is the longest answer kept (CleanAnswer).
	AnswerChars = 200
	// MaxLaunchers is how many launcher IDs a hold keeps (Launchers).
	MaxLaunchers = 100
)

// Answer is what a launcher's platform answered to a start made while its
// account was held: the start's result (sent, failed, limited, pending)
// and its detail, cleaned (CleanAnswer). Mergepace's own words for the
// answer, with its status code: never its body, a secret or outside text.
type Answer struct {
	At     time.Time `json:"at"`
	Start  string    `json:"start"`
	Result string    `json:"result"`
	Detail string    `json:"detail"`
}

// AccountHold is one account held for credits.
type AccountHold struct {
	// Account is the login the runs sign in as, in lower case.
	Account string
	// Repo and Start are the stop that made the hold: the repository
	// whose run said it was out of credits, which makes the tries, and
	// that run's start ID.
	Repo  string
	Start string
	// Since is when the stop was received; ResetsAt when the stop said the
	// credits come back (zero: not known).
	Since    time.Time
	ResetsAt time.Time
	// TriedAt is the latest try (zero: none yet).
	TriedAt time.Time
	// FreedAt is when a run of the account that was started after Since
	// called in (zero: still held).
	FreedAt time.Time
	// Answers are the platform's answers to the tries, the newest last, at
	// most MaxAnswers.
	Answers []Answer
	// Launchers are the IDs of the launchers seen running as the account
	// while it was held, at most MaxLaunchers: kept so they stay held when
	// the starts that showed their account are older than a run reads.
	Launchers []string
}

// Freed says whether a run of the account called in again.
func (h AccountHold) Freed() bool { return !h.FreedAt.IsZero() }

// NextTry is when the hold's next try is due: before a known reset, at
// that reset or a day after the latest try (or the stop) if that is
// sooner; with none known, or once it passed, FirstTry after the stop,
// then TryEvery after each try.
func (h AccountHold) NextTry() time.Time {
	base, tried := h.Since, !h.TriedAt.IsZero()
	if tried {
		base = h.TriedAt
	}
	if !h.ResetsAt.IsZero() && h.ResetsAt.After(base) {
		return earliest(h.ResetsAt, base.Add(TryDaily))
	}
	switch {
	case tried:
		return base.Add(TryEvery)
	case !h.ResetsAt.IsZero():
		return base // the reset passed before the stop was seen: try now
	}
	return base.Add(FirstTry)
}

// TryDue says whether a try is due at now: the account is still held and
// its NextTry has come.
func (h AccountHold) TryDue(now time.Time) bool {
	return !h.Freed() && !now.Before(h.NextTry())
}

// TryAt is when repo's run may take the hold's next try: its NextTry for
// the repository whose run stopped, TryHeadStart and repo's own place in
// FollowSpread (FollowOffset) later for any other, so they don't all try
// at once. Zero once freed. Still one try across repositories and server
// copies: taking it is a compare-and-swap (TakeAccountTry).
func (h AccountHold) TryAt(repo string) time.Time {
	if h.Freed() {
		return time.Time{}
	}
	next := h.NextTry()
	if strings.EqualFold(h.Repo, repo) {
		return next
	}
	return next.Add(TryHeadStart + FollowOffset(strings.ToLower(repo)))
}

// TryDueFor says whether repo's run may take a try at now (TryAt).
func (h AccountHold) TryDueFor(repo string, now time.Time) bool {
	return !h.Freed() && !now.Before(h.TryAt(repo))
}

// HoldsLauncher says whether the hold keeps launcher id from starting at
// now: while the account is held, and once it is freed until the
// launcher's own place in FollowSpread.
func (h AccountHold) HoldsLauncher(id string, now time.Time) bool {
	return !h.Freed() || now.Before(h.FreedAt.Add(FollowOffset(id)))
}

// Over says whether the hold holds nothing at now: freed, and every
// launcher's place in FollowSpread has come.
func (h AccountHold) Over(now time.Time) bool {
	return h.Freed() && !now.Before(h.FreedAt.Add(FollowSpread))
}

// FollowOffset is launcher id's place in FollowSpread, from a hash of its
// ID, so an account's launchers start again over a few minutes.
func FollowOffset(id string) time.Duration {
	f := fnv.New32a()
	f.Write([]byte(id))
	return time.Duration(f.Sum32()%uint32(FollowSpread/time.Second)) * time.Second
}

// MergeStop is the hold kept after stop s (a fresh hold: Account, Repo,
// Start, Since and ResetsAt) arrives, given the account's hold before it
// (nil: none), and whether anything changed. A stop while the account is
// held keeps the hold and its tries, and takes the later of the two
// resets (the strictest; a known one over none); a stop received after the hold was freed makes a
// new one; an older stop changes nothing.
func MergeStop(prev *AccountHold, s AccountHold) (AccountHold, bool) {
	s.Account = strings.ToLower(s.Account)
	s.TriedAt, s.FreedAt, s.Answers, s.Launchers = time.Time{}, time.Time{}, nil, nil
	if !s.ResetsAt.IsZero() && s.ResetsAt.After(s.Since.Add(MaxReset)) {
		s.ResetsAt = s.Since.Add(MaxReset)
	}
	if prev == nil {
		return s, true
	}
	h := *prev
	h.Answers, h.Launchers = slices.Clone(prev.Answers), slices.Clone(prev.Launchers)
	if h.Freed() {
		if s.Since.After(h.FreedAt) {
			return s, true
		}
		return h, false
	}
	if s.ResetsAt.After(h.ResetsAt) {
		h.ResetsAt = s.ResetsAt
		return h, true
	}
	return h, false
}

// WithAnswer is h with a added, the oldest dropped past MaxAnswers, and
// a's detail cleaned (CleanAnswer).
func (h AccountHold) WithAnswer(a Answer) AccountHold {
	a.Detail = CleanAnswer(a.Detail)
	a.Result = CleanAnswer(a.Result)
	list := append(slices.Clone(h.Answers), a)
	if len(list) > MaxAnswers {
		list = list[len(list)-MaxAnswers:]
	}
	h.Answers = list
	return h
}

// WithLaunchers is h with ids added to its Launchers (sorted, once each, at
// most MaxLaunchers: the ones it had first), and whether any was new.
func (h AccountHold) WithLaunchers(ids []string) (AccountHold, bool) {
	list := slices.Clone(h.Launchers)
	added := false
	for _, id := range ids {
		if id != "" && len(list) < MaxLaunchers && !slices.Contains(list, id) {
			list = append(list, id)
			added = true
		}
	}
	slices.Sort(list)
	h.Launchers = list
	return h, added
}

// secretRun is the shortest run of letters, digits, '-' and '_' that
// CleanAnswer takes for a token and leaves out.
const secretRun = 24

// CleanAnswer is s fit to keep: control characters and runs of white space
// made one space, any long word that could be a token or a key (secretRun
// letters, digits, '-' or '_' in a row) and any address (a word with
// "://", whose path or query may carry one) replaced with "…", and the whole
// clipped to AnswerChars characters.
func CleanAnswer(s string) string {
	words := strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
	for i, w := range words {
		if longRun(w) || strings.Contains(w, "://") {
			words[i] = "…"
		}
	}
	out := strings.Join(words, " ")
	if r := []rune(out); len(r) > AnswerChars {
		out = string(r[:AnswerChars-1]) + "…"
	}
	return out
}

// longRun says whether w holds secretRun or more token characters in a row.
func longRun(w string) bool {
	n := 0
	for _, r := range w {
		if r == '-' || r == '_' || (r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r))) {
			n++
			if n >= secretRun {
				return true
			}
			continue
		}
		n = 0
	}
	return false
}

func earliest(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// AccountMemory keeps account holds in memory, with the methods of the
// dispatcher's store for them (dispatch.CreditStore, the stops apart): for
// tests. The database keeps them on a server.
type AccountMemory struct {
	mu   sync.Mutex
	rows map[string]AccountHold // by account, lower case
}

// HoldAccount keeps stop s for its account (MergeStop) and returns the
// hold as kept.
func (m *AccountMemory) HoldAccount(_ context.Context, s AccountHold) (AccountHold, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[string]AccountHold{}
	}
	key := strings.ToLower(s.Account)
	var prev *AccountHold
	if h, ok := m.rows[key]; ok {
		prev = &h
	}
	h, _ := MergeStop(prev, s)
	m.rows[key] = h
	return h, nil
}

// AccountHolds is the holds of accounts (any case) and those that keep one
// of launchers, in no order.
func (m *AccountMemory) AccountHolds(_ context.Context, accounts, launchers []string) ([]AccountHold, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	want := lowered(accounts)
	var out []AccountHold
	for _, a := range slices.Sorted(maps.Keys(m.rows)) {
		h := m.rows[a]
		if !slices.Contains(want, a) && !slices.ContainsFunc(h.Launchers, func(id string) bool { return slices.Contains(launchers, id) }) {
			continue
		}
		h.Answers, h.Launchers = slices.Clone(h.Answers), slices.Clone(h.Launchers)
		out = append(out, h)
	}
	return out, nil
}

// TakeAccountTry records a try at now on account's hold since since,
// only while it is still held and its latest try is still prev (zero:
// none): two runs never both take the same try. It says whether this one
// did.
func (m *AccountMemory) TakeAccountTry(_ context.Context, account string, since, prev, now time.Time) (bool, error) {
	return m.update(account, since, func(h *AccountHold) bool {
		if h.Freed() || !h.TriedAt.Equal(prev) {
			return false
		}
		h.TriedAt = now
		return true
	}), nil
}

// FreeAccount frees account's hold since since at at, if it is still held.
func (m *AccountMemory) FreeAccount(_ context.Context, account string, since, at time.Time) (bool, error) {
	return m.update(account, since, func(h *AccountHold) bool {
		if h.Freed() {
			return false
		}
		h.FreedAt = at
		return true
	}), nil
}

// NoteAccountAnswer keeps a on account's hold since since (WithAnswer).
func (m *AccountMemory) NoteAccountAnswer(_ context.Context, account string, since time.Time, a Answer) error {
	m.update(account, since, func(h *AccountHold) bool {
		*h = h.WithAnswer(a)
		return true
	})
	return nil
}

// NoteAccountLaunchers adds ids to account's hold since since
// (WithLaunchers).
func (m *AccountMemory) NoteAccountLaunchers(_ context.Context, account string, since time.Time, ids []string) error {
	m.update(account, since, func(h *AccountHold) bool {
		var added bool
		*h, added = h.WithLaunchers(ids)
		return added
	})
	return nil
}

// update runs f on account's hold since since, if there is one, and keeps
// what f did when it says it changed something.
func (m *AccountMemory) update(account string, since time.Time, f func(*AccountHold) bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := strings.ToLower(account)
	h, ok := m.rows[key]
	if !ok || !h.Since.Equal(since) {
		return false
	}
	h.Answers, h.Launchers = slices.Clone(h.Answers), slices.Clone(h.Launchers)
	if !f(&h) {
		return false
	}
	m.rows[key] = h
	return true
}

// Hold is account's hold (AccountHolds without its context, for tests).
func (m *AccountMemory) Hold(account string) (AccountHold, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h, ok := m.rows[strings.ToLower(account)]
	return h, ok
}

func lowered(list []string) []string {
	out := make([]string, 0, len(list))
	for _, s := range list {
		if s != "" {
			out = append(out, strings.ToLower(s))
		}
	}
	return out
}
