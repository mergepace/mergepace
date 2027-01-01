package interrupted

import (
	"cmp"
	"context"
	"hash/fnv"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Account holds (docs/design/resume/README.md, section 5; #1468, #1736).
// Credits belong to an account at one AI provider: one run that stopped for
// credits holds every launcher that uses that provider's account (the login
// its runs sign in as, and the provider: AccountKey), and one run of that
// account that calls in again frees them all. Launchers of the same login
// and another provider keep starting. When the provider can't be told, only
// the launcher whose run stopped is held. While an account is held, one start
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
	// Provider is the AI provider whose account ran out: the short
	// fixed-form name the stop's final report named (usage.ValidProvider),
	// else the one its launcher's kind runs (launcher.ProviderOf). It holds
	// the launchers of Account whose kind runs that provider, and those in
	// Launchers. "" when it names none.
	Provider string
	// Connection is the ID of the launcher whose run stopped, when the
	// provider can't be told: the hold holds that launcher only. "" when it
	// holds more.
	//
	// A hold with neither Provider nor Connection holds every launcher of
	// Account, as every hold saved before #1736 did (and a stop whose
	// launcher isn't known): the strictest.
	Connection string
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

// AccountKey names one account held for credits: a login (lower case) and
// what of it the hold covers (AccountHold.Provider and Connection).
type AccountKey struct {
	Account, Provider, Connection string
}

// Key is h's AccountKey, in lower case.
func (h AccountHold) Key() AccountKey {
	return AccountKey{Account: strings.ToLower(h.Account), Provider: strings.ToLower(h.Provider), Connection: h.Connection}
}

// Covers says whether the hold is about launcher id, whose runs sign in as
// login (lower or any case; "" when no start showed it) and whose kind runs
// provider ("" when it runs none Mergepace can tell; launcher.ProviderOf):
//   - a hold of one connection (Connection) covers that launcher only;
//   - a hold of a provider's account covers the launchers of the login
//     whose kind runs that provider, and those it keeps (Launchers);
//   - a hold of the whole login covers every launcher of the login, as
//     holds saved before #1736 did.
//
// A launcher it keeps whose login no newer start showed counts as the
// hold's login, so it stays held once the starts that showed it are older
// than a run reads.
func (h AccountHold) Covers(id, login, provider string) bool {
	kept := slices.Contains(h.Launchers, id)
	same := strings.EqualFold(login, h.Account) || (login == "" && kept)
	switch {
	case h.Connection != "":
		return id == h.Connection && (login == "" || strings.EqualFold(login, h.Account))
	case h.Provider != "":
		return same && (kept || (provider != "" && strings.EqualFold(provider, h.Provider)))
	}
	return same
}

// Scoped is stop s (a fresh hold from a final report or a last save,
// HoldFromSave: Account, Provider as the report named it, Launchers the
// launcher whose run stopped, when known) with what it holds decided (docs/design/resume/README.md, section
// 5): the provider the report named; else the one the stopped launcher's
// kind runs (provider: launcher ID to that name, "" for none); else that
// launcher alone. A stop whose launcher isn't known holds the whole login,
// the strictest.
func (s AccountHold) Scoped(provider func(id string) string) AccountHold {
	s.Provider, s.Connection = strings.ToLower(s.Provider), ""
	if s.Provider != "" || len(s.Launchers) == 0 {
		return s
	}
	id := s.Launchers[0]
	if p := provider(id); p != "" {
		s.Provider = strings.ToLower(p)
		return s
	}
	s.Connection = id
	return s
}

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

// MergeStop is the hold kept after stop s (a fresh hold: Account,
// Provider, Connection, Repo, Start, Since, ResetsAt and the launcher whose
// run stopped in Launchers) arrives, given the hold of the same account
// (AccountKey) before it (nil: none), and whether anything changed. A stop
// while the account is held keeps the hold and its tries, takes the later
// of the two resets (the strictest; a known one over none) and keeps the
// stop's launcher too; a stop received after the hold was freed makes a new
// one, unless the freed hold was made by the same start (the same stop,
// read again); an older stop changes nothing.
func MergeStop(prev *AccountHold, s AccountHold) (AccountHold, bool) {
	k := s.Key()
	s.Account, s.Provider = k.Account, k.Provider
	stopped := s.Launchers
	s.TriedAt, s.FreedAt, s.Answers, s.Launchers = time.Time{}, time.Time{}, nil, nil
	s, _ = s.WithLaunchers(stopped)
	if !s.ResetsAt.IsZero() && s.ResetsAt.After(s.Since.Add(MaxReset)) {
		s.ResetsAt = s.Since.Add(MaxReset)
	}
	if prev == nil {
		return s, true
	}
	h := prev.clone()
	if h.Freed() {
		if s.Since.After(h.FreedAt) && !sameStart(h, s) {
			return s, true
		}
		return h, false
	}
	changed := false
	if s.ResetsAt.After(h.ResetsAt) {
		h.ResetsAt, changed = s.ResetsAt, true
	}
	h, added := h.WithLaunchers(stopped)
	return h, changed || added
}

// Widens says whether stop s, scoped to its provider's account (Provider,
// no Connection), widens hold n (#1763): n holds one connection of the same
// login (Connection) and was made for the same start, as a run's last save
// that names no provider holds before its final report names one. Stops of
// different starts never widen each other.
func (s AccountHold) Widens(n AccountHold) bool {
	return s.Start != "" && s.Provider != "" && s.Connection == "" && n.Connection != "" &&
		strings.EqualFold(n.Start, s.Start) && strings.EqualFold(n.Account, s.Account)
}

// HoldStop is what stop s (a fresh hold, scoped: Scoped) does given the
// hold of its own AccountKey before it (prev; nil: none) and the other
// holds of its login (others: any, those of other starts are left alone),
// docs/design/resume/README.md, section 5; #1763: one stop leaves one hold.
//   - A hold of one connection made for the same start that s widens
//     (Widens) becomes s's provider's hold: the two (and prev, when there is
//     one) are kept as one (Widen), and drop names the narrower holds to
//     delete, in the same write.
//   - A stop of one connection whose start already has a wider hold (a
//     report that named the provider came first) makes none: that hold is
//     the answer, with changed false.
//   - Otherwise MergeStop decides.
func HoldStop(prev *AccountHold, s AccountHold, others []AccountHold) (h AccountHold, drop []AccountKey, changed bool) {
	var narrow []AccountHold
	for _, o := range others {
		if o.Key() == s.Key() {
			continue
		}
		if o.Widens(s) {
			return o.clone(), nil, false
		}
		if s.Widens(o) {
			narrow = append(narrow, o)
			drop = append(drop, o.Key())
		}
	}
	if len(narrow) == 0 {
		h, changed = MergeStop(prev, s)
		return h, nil, changed
	}
	return Widen(prev, s, narrow), drop, true
}

// Widen is the one hold kept of stop s, which names its provider, the
// holds of one connection made for the same start (narrow: s.Widens each)
// and the provider's hold before (prev; nil: none), #1763. The stop's hold
// keeps the earliest time, the latest reset, the latest try, the answers
// (the newest MaxAnswers) and every launcher either held (a connection's
// own ID included). It is freed only when every narrower hold was: a run of
// that connection called in after the stop, so the stop's account works
// again and the report, read later, brings no hold back. Then, with prev:
//   - both held: one hold, the two joined as above;
//   - prev held and the stop's hold freed: prev as it was;
//   - prev freed at or after the stop's time (or the stop's hold freed
//     too): freed, at the later free, now named for s's start, so the
//     report read again changes nothing (MergeStop);
//   - prev freed before the stop's time: the stop's hold, as a new one.
func Widen(prev *AccountHold, s AccountHold, narrow []AccountHold) AccountHold {
	w, _ := MergeStop(nil, s)
	held, freed := false, time.Time{}
	for _, n := range narrow {
		w = w.joined(n)
		if !n.Freed() {
			held = true
		} else if n.FreedAt.After(freed) {
			freed = n.FreedAt
		}
	}
	if !held {
		w.FreedAt = freed
	}
	if prev == nil {
		return w
	}
	h := prev.clone()
	switch {
	case !h.Freed() && !w.Freed():
		return h.joined(w)
	case !h.Freed():
		return h
	case !w.Freed() && w.Since.After(h.FreedAt):
		return w
	}
	h = h.joined(w)
	h.Repo, h.Start, h.FreedAt = w.Repo, w.Start, latest(prev.FreedAt, w.FreedAt)
	return h
}

// joined is h with the stop of n kept on it too: the earlier time (and the
// repository and start of the earlier stop), the later reset, the later
// try, the answers of both (the newest MaxAnswers, in time order) and the
// launchers of both, n's connection included. h's key and free are kept.
func (h AccountHold) joined(n AccountHold) AccountHold {
	h = h.clone()
	if n.Since.Before(h.Since) {
		h.Since, h.Repo, h.Start = n.Since, n.Repo, n.Start
	}
	h.ResetsAt, h.TriedAt = latest(h.ResetsAt, n.ResetsAt), latest(h.TriedAt, n.TriedAt)
	answers := append(slices.Clone(h.Answers), n.Answers...)
	slices.SortStableFunc(answers, func(a, b Answer) int { return a.At.Compare(b.At) })
	if len(answers) > MaxAnswers {
		answers = answers[len(answers)-MaxAnswers:]
	}
	h.Answers = answers
	h, _ = h.WithLaunchers(append(slices.Clone(n.Launchers), n.Connection))
	return h
}

// clone is h with lists of its own.
func (h AccountHold) clone() AccountHold {
	h.Answers, h.Launchers = slices.Clone(h.Answers), slices.Clone(h.Launchers)
	return h
}

// sameStart says whether a and b were made for the same start (not "").
func sameStart(a, b AccountHold) bool {
	return a.Start != "" && strings.EqualFold(a.Start, b.Start)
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

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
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
	rows map[AccountKey]AccountHold
}

// HoldAccount keeps stop s for its account (HoldStop: merged, widened or
// left to a wider hold of the same start) and returns the hold as kept.
func (m *AccountMemory) HoldAccount(_ context.Context, s AccountHold) (AccountHold, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[AccountKey]AccountHold{}
	}
	key := s.Key()
	var prev *AccountHold
	if h, ok := m.rows[key]; ok {
		prev = &h
	}
	var others []AccountHold
	for _, k := range slices.SortedFunc(maps.Keys(m.rows), CompareKeys) {
		if k.Account == key.Account && k != key {
			others = append(others, m.rows[k])
		}
	}
	h, drop, changed := HoldStop(prev, s, others)
	if !changed {
		return h, nil
	}
	for _, k := range drop {
		delete(m.rows, k)
	}
	m.rows[h.Key()] = h
	return h.clone(), nil
}

// AccountHolds is the holds of accounts (any case) and those that keep one
// of launchers, in no order.
func (m *AccountMemory) AccountHolds(_ context.Context, accounts, launchers []string) ([]AccountHold, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	want := lowered(accounts)
	var out []AccountHold
	for _, k := range slices.SortedFunc(maps.Keys(m.rows), CompareKeys) {
		h := m.rows[k]
		if !slices.Contains(want, k.Account) && !slices.ContainsFunc(h.Launchers, func(id string) bool { return slices.Contains(launchers, id) }) {
			continue
		}
		out = append(out, h.clone())
	}
	return out, nil
}

// TakeAccountTry records a try at now on account's hold since since,
// only while it is still held and its latest try is still prev (zero:
// none): two runs never both take the same try. It says whether this one
// did.
func (m *AccountMemory) TakeAccountTry(_ context.Context, account AccountKey, since, prev, now time.Time) (bool, error) {
	return m.update(account, since, func(h *AccountHold) bool {
		if h.Freed() || !h.TriedAt.Equal(prev) {
			return false
		}
		h.TriedAt = now
		return true
	}), nil
}

// FreeAccount frees account's hold since since at at, if it is still held.
func (m *AccountMemory) FreeAccount(_ context.Context, account AccountKey, since, at time.Time) (bool, error) {
	return m.update(account, since, func(h *AccountHold) bool {
		if h.Freed() {
			return false
		}
		h.FreedAt = at
		return true
	}), nil
}

// NoteAccountAnswer keeps a on account's hold since since (WithAnswer).
func (m *AccountMemory) NoteAccountAnswer(_ context.Context, account AccountKey, since time.Time, a Answer) error {
	m.update(account, since, func(h *AccountHold) bool {
		*h = h.WithAnswer(a)
		return true
	})
	return nil
}

// NoteAccountLaunchers adds ids to account's hold since since
// (WithLaunchers).
func (m *AccountMemory) NoteAccountLaunchers(_ context.Context, account AccountKey, since time.Time, ids []string) error {
	m.update(account, since, func(h *AccountHold) bool {
		var added bool
		*h, added = h.WithLaunchers(ids)
		return added
	})
	return nil
}

// update runs f on account's hold since since, if there is one, and keeps
// what f did when it says it changed something.
func (m *AccountMemory) update(account AccountKey, since time.Time, f func(*AccountHold) bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := AccountHold{Account: account.Account, Provider: account.Provider, Connection: account.Connection}.Key()
	h, ok := m.rows[key]
	if !ok || !h.Since.Equal(since) {
		return false
	}
	h = h.clone()
	if !f(&h) {
		return false
	}
	m.rows[key] = h
	return true
}

// Hold is the hold of account's whole login (HoldOf, for tests).
func (m *AccountMemory) Hold(account string) (AccountHold, bool) {
	return m.HoldOf(AccountKey{Account: account})
}

// HoldOf is the hold of key (AccountHolds without its context, for tests).
func (m *AccountMemory) HoldOf(key AccountKey) (AccountHold, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h, ok := m.rows[AccountHold{Account: key.Account, Provider: key.Provider, Connection: key.Connection}.Key()]
	return h, ok
}

// CompareKeys orders account keys by login, provider and connection, so
// every run handles holds in the same order.
func CompareKeys(a, b AccountKey) int {
	return cmp.Or(strings.Compare(a.Account, b.Account), strings.Compare(a.Provider, b.Provider), strings.Compare(a.Connection, b.Connection))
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
