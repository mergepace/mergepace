package codehost

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/match"
)

// Found entries (ui design, "Lists found in each repository"): worked out
// from the default branch's tree (match.Find) each time Trees reads one,
// and saved per repository with the head they came from. They only ever add
// to the lists in force, and they fail closed:
//   - a new head replaces them only after its tree was read in full;
//   - a tree cut short (or a .gitattributes or CODEOWNERS that couldn't be
//     read) only adds entries, never drops any;
//   - a tree that can't be read keeps the last saved ones;
//   - with nothing saved yet there are none: the lists in force alone;
//   - with a database set whose saved entries this copy couldn't read yet
//     (down since the start), what this copy read is in force but never
//     counts as complete, and CantLoad says the saved ones may hold more.

// Found is a repository's found entries.
type Found struct {
	// Head is the commit of the tree they came from: the last one read in
	// full when Complete.
	Head string `json:"head"`
	// Complete is true when Head's tree, and the files read with it, were
	// read in full. Entries from later trees cut short may be added.
	Complete bool `json:"complete"`
	// CutShort is true when the latest tree read was cut short: there may
	// be more ("at least").
	CutShort bool `json:"cut_short"`
	// ReadAt is when the head of the latest tree read was read.
	ReadAt time.Time `json:"read_at"`
	// Lists are the entries, with where each came from.
	Lists match.Found `json:"lists"`
}

// FoundStore keeps found entries per repository (*store.DB is one).
type FoundStore interface {
	// LoadFound reads repo's saved found entries; ok is false when none
	// are saved.
	LoadFound(ctx context.Context, repo string) (f Found, ok bool, err error)
	// UpdateFound reads repo's saved entries (ok false: none), saves what
	// fn returns when fn says it changed, and answers what is saved then.
	// One server copy at a time runs it for a repository.
	UpdateFound(ctx context.Context, repo string, fn func(saved Found, ok bool) (Found, bool)) (Found, error)
}

// CodeownersReader is the optional part of a TreeReader that says where its
// code host reads CODEOWNERS from, first match wins. Without it, or when it
// answers nil (a wrapper whose source doesn't say), the places set on the
// cache (Trees.SetCodeowners) are tried, else the places the design names
// in its order (Codeowners).
type CodeownersReader interface {
	CodeownersPaths() []string
}

// CodeownersPaths is where h (a Permissions, or a host's web pages) reads
// CODEOWNERS from, first match wins; nil when h doesn't say (the places
// the design names, Codeowners, are then tried).
func CodeownersPaths(h any) []string {
	if cr, ok := h.(CodeownersReader); ok {
		return cr.CodeownersPaths()
	}
	return nil
}

// Codeowners are the places a CODEOWNERS file is read from when the code
// host doesn't say, first match wins.
var Codeowners = []string{"CODEOWNERS", ".github/CODEOWNERS", "docs/CODEOWNERS"}

// maxFoundFile caps the bytes of .gitattributes or CODEOWNERS read; past
// it the file counts as not read in full.
const maxFoundFile = 1 << 20

// FoundNow is what Trees.Found answers.
type FoundNow struct {
	Found
	// Saved is false when nothing was found or saved yet: the lists in
	// force are used alone.
	Saved bool
	// CantRead is true when the tree couldn't be read just now: the last
	// saved entries are in force (from ReadAt).
	CantRead bool
	// CantLoad is true when found entries are kept in a database (Trees.Saved
	// is set) but this copy couldn't read the saved ones yet: the entries
	// here are only what this copy read (Complete false, CutShort true) and
	// the saved ones may hold more. Fail closed: count them as unknown,
	// the strictest, never as "nothing saved".
	CantLoad bool
	// Busy is true, with CantLoad, when this read didn't ask the database
	// and no read of the repository was waiting on it: either its wait ran
	// out while another read held the turn reading the code host, or its
	// ctx had ended already when it got here. Nothing is known wrong with
	// the database then; still fail closed. A read stuck in the database
	// is never Busy.
	Busy bool
}

// foundState is a treeRepo's found entries.
type foundState struct {
	cur  Found // in force
	have bool  // cur holds something saved or read
	// synced is true once this copy read the saved entries (or saved its
	// own, which answers what is saved then); until then cur may lack
	// entries the database has.
	synced bool
	// loadedAt is when the saved entries were last read (or saved: the
	// database answers what is saved then); loadFailAt is when reading
	// them last failed.
	loadedAt   time.Time
	loadFailAt time.Time
	// inDB is true while a read holding the turn (treeRepo.sem) waits on
	// the database (LoadFound or UpdateFound).
	inDB bool
	// pending is a read not saved yet (kept until a database saves it);
	// saveFailAt is when saving last failed.
	pending    *Found
	saveFailAt time.Time
}

func (c *Trees) store() FoundStore {
	if c.Saved == nil {
		return nil
	}
	return c.Saved()
}

// find works out the found entries of a tree read at head. files are its
// files (all the code host listed); complete is whether it listed them all.
// failed is true when a file couldn't be read for an error (worth reading
// again), not because it is missing or too big.
func (c *Trees) find(ctx context.Context, rd TreeReader, owner, name, head string, files []string, complete bool, readAt time.Time) (f Found, failed bool) {
	in := match.Input{Tree: files}
	whole := complete
	has := func(p string) bool { _, ok := slices.BinarySearch(files, p); return ok }
	fr, _ := rd.(FileReader)
	readOne := func(p string) string {
		if fr == nil {
			whole = false
			return ""
		}
		body, found, err := fr.ReadFile(ctx, owner, name, head, p)
		if err != nil {
			failed = true
		}
		if err != nil || !found || len(body) > maxFoundFile {
			whole = false
			return ""
		}
		return string(body)
	}
	if has(".gitattributes") {
		in.GitAttributes = readOne(".gitattributes")
	}
	places := Codeowners
	if p := c.codeowners.Load(); p != nil {
		places = *p
	}
	if cr, ok := rd.(CodeownersReader); ok {
		if p := cr.CodeownersPaths(); p != nil {
			places = p
		}
	}
	for _, p := range places {
		if has(p) {
			in.Codeowners = readOne(p)
			break
		}
	}
	// Microseconds, as the database keeps them, so merges compare like with like.
	return Found{Head: head, Complete: whole, CutShort: !whole, ReadAt: readAt.UTC().Truncate(time.Microsecond), Lists: match.Find(in)}, failed
}

// MaxClockSkew is how far apart server copies' clocks may be. Which of two
// heads is newer is known only from when each was read, so a read in full
// of another head replaces saved entries only when it was read more than
// this after them: a copy whose clock runs ahead can't put an older head's
// entries back in place of a newer one's (it only adds to them).
const MaxClockSkew = 5 * time.Second

// Merge is what to keep given the saved entries (have false: none) and a
// fresh read, and whether that differs from saved. A read in full replaces
// saved unless a later read is saved already: of the same head, read no
// earlier; of another head, read more than MaxClockSkew later. Anything
// else only adds.
func Merge(saved Found, have bool, read Found) (Found, bool) {
	if !have {
		return read, true
	}
	newer := !read.ReadAt.Before(saved.ReadAt)
	if read.Head != saved.Head {
		newer = read.ReadAt.Sub(saved.ReadAt) > MaxClockSkew
	}
	if read.Complete && newer {
		return read, !sameFound(saved, read)
	}
	out := saved
	out.Lists.Risky, out.Lists.MoreRisky = addEntries(saved.Lists.Risky, saved.Lists.MoreRisky, read.Lists.Risky, read.Lists.MoreRisky)
	out.Lists.Generated, out.Lists.MoreGenerated = addEntries(saved.Lists.Generated, saved.Lists.MoreGenerated, read.Lists.Generated, read.Lists.MoreGenerated)
	if read.ReadAt.After(saved.ReadAt) {
		out.ReadAt, out.CutShort = read.ReadAt, !read.Complete
	}
	return out, !sameFound(saved, out)
}

// addEntries is have plus the entries of add it lacks: at most
// match.MaxOwnFound of the repository's own, the ones closest to the
// repository root kept as match.Find keeps them, with how many more there
// are at least, plus code under docs folders (match.IsDocsCode), kept
// outside that cap as match.Find keeps them, so they never drop out. The
// ones each side counted but didn't list may be the same, or among the
// other's entries, so they are never added up.
func addEntries(have []match.Entry, haveMore int, add []match.Entry, addMore int) ([]match.Entry, int) {
	byPattern := make(map[string]match.Entry, len(have)+len(add))
	for _, list := range [][]match.Entry{have, add} {
		for _, e := range list {
			if cur, ok := byPattern[e.Pattern]; !ok || e.From < cur.From {
				byPattern[e.Pattern] = e
			}
		}
	}
	var own, docs []match.Entry
	for _, e := range byPattern {
		if match.IsDocsCode(e.Pattern) {
			docs = append(docs, e)
		} else {
			own = append(own, e)
		}
	}
	match.SortEntries(own)
	total := max(len(own), ownCount(have)+haveMore, ownCount(add)+addMore)
	if len(own) > match.MaxOwnFound {
		own = own[:match.MaxOwnFound]
	}
	out := append(own, docs...)
	match.SortEntries(out)
	return out, total - len(own)
}

// ownCount is how many of es are the repository's own (not code under
// docs folders).
func ownCount(es []match.Entry) int {
	n := 0
	for _, e := range es {
		if !match.IsDocsCode(e.Pattern) {
			n++
		}
	}
	return n
}

func sameFound(a, b Found) bool {
	return a.Head == b.Head && a.Complete == b.Complete && a.CutShort == b.CutShort && a.ReadAt.Equal(b.ReadAt) &&
		slices.Equal(a.Lists.Risky, b.Lists.Risky) && slices.Equal(a.Lists.Generated, b.Lists.Generated) &&
		a.Lists.MoreRisky == b.Lists.MoreRisky && a.Lists.MoreGenerated == b.Lists.MoreGenerated
}

// settle takes a fresh read into e's found entries and saves them. The
// caller holds e.sem.
func (c *Trees) settle(ctx context.Context, e *treeRepo, read *Found) {
	e.mu.Lock()
	p := *read
	if e.found.pending != nil {
		p, _ = Merge(*e.found.pending, true, *read)
	}
	e.found.pending = &p
	e.found.saveFailAt = time.Time{} // a new read: try saving at once
	e.mu.Unlock()
	c.flush(ctx, e)
}

// flush saves e's pending read, if any and not refused in the last
// FailTTL. While it can't be saved, it is merged into the entries in force
// here, so a read is never lost. The caller holds e.sem.
func (c *Trees) flush(ctx context.Context, e *treeRepo) {
	e.mu.Lock()
	p := e.found.pending
	retry := e.found.saveFailAt.IsZero() || c.now().Sub(e.found.saveFailAt) >= FailTTL
	e.mu.Unlock()
	if p == nil {
		return
	}
	db := c.store()
	if db == nil || !retry {
		e.mu.Lock()
		e.found.cur, _ = Merge(e.found.cur, e.found.have, *p)
		e.found.have = true
		e.mu.Unlock()
		return
	}
	e.mu.Lock()
	e.found.inDB = true
	e.mu.Unlock()
	saved, err := db.UpdateFound(ctx, e.key, func(s Found, ok bool) (Found, bool) { return Merge(s, ok, *p) })
	e.mu.Lock()
	defer e.mu.Unlock()
	e.found.inDB = false
	if err != nil {
		// A save cut off by the caller's ctx ending says nothing about
		// the database: other callers may try again at once.
		if ctx.Err() == nil {
			e.found.saveFailAt = c.now()
		}
		e.found.cur, _ = Merge(e.found.cur, e.found.have, *p)
		e.found.have = true
		return
	}
	e.found.cur, e.found.have, e.found.loadedAt, e.found.pending, e.found.synced = saved, true, c.now(), nil, true
}

// load reads e's saved entries again, so every copy of the server uses
// the same ones: other copies may have saved a newer head, or added to the
// same one. It reads them when never read yet, then at least every
// HeadTTL, and every FailTTL while the tree can't be read (cantRead), so
// the last saved entries are the ones in force then; never sooner than
// FailTTL after a failed read. What this copy read but couldn't save yet
// is added on top. The caller holds e.sem.
func (c *Trees) load(ctx context.Context, e *treeRepo, cantRead bool) {
	db := c.store()
	if db == nil {
		return
	}
	now := c.now()
	every := HeadTTL
	if cantRead {
		every = FailTTL
	}
	e.mu.Lock()
	due := (e.found.loadedAt.IsZero() || now.Sub(e.found.loadedAt) >= every) &&
		(e.found.loadFailAt.IsZero() || now.Sub(e.found.loadFailAt) >= FailTTL)
	e.found.inDB = due
	e.mu.Unlock()
	if !due {
		return
	}
	saved, ok, err := db.LoadFound(ctx, e.key)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.found.inDB = false
	if err != nil {
		// As for a save: only a failure while the caller still waited
		// holds other callers off. Unread, the saved entries stay unknown
		// (synced false): fail closed either way.
		if ctx.Err() == nil {
			e.found.loadFailAt = c.now()
		}
		return
	}
	e.found.loadedAt, e.found.loadFailAt, e.found.synced = c.now(), time.Time{}, true
	if !ok {
		// Nothing saved (yet, or any more): keep what this copy has.
		return
	}
	// Everything this copy read was saved, except pending: what is saved
	// is in force, plus pending.
	cur := saved
	if e.found.pending != nil {
		cur, _ = Merge(saved, true, *e.found.pending)
	}
	e.found.cur, e.found.have = cur, true
}

// KeptFound is repo's found entries in force as this copy last read them,
// without asking the code host or the database and without waiting for a
// read under way: for a page that is brought up to date behind. ok is false
// when it keeps none, or hasn't read the saved ones yet.
func (c *Trees) KeptFound(repo string) (now FoundNow, ok bool) {
	c.mu.Lock()
	el := c.byKey[strings.ToLower(repo)]
	c.mu.Unlock()
	if el == nil {
		return FoundNow{}, false
	}
	e := el.Value.(*treeRepo)
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.found.have || (c.Saved != nil && !e.found.synced) {
		return FoundNow{}, false
	}
	return FoundNow{Found: e.found.cur, Saved: true}, true
}

// Found is repo's found entries in force: from the tree at the head of its
// default branch (read as Tree reads it), else the last saved ones. branch
// and headAfter are as for Tree.
func (c *Trees) Found(ctx context.Context, rd TreeReader, repo, branch string, headAfter time.Time) FoundNow {
	_, _, ok := c.read(ctx, rd, repo, branch, headAfter)
	e := c.get(repo)
	// asked is whether this read had its turn to ask the database. A ctx
	// that ended already doesn't take the turn even when it is free: the
	// database would only be asked with a dead ctx and counted as failed.
	asked := false
	if ctx.Err() == nil {
		select {
		case e.sem <- struct{}{}:
			asked = true
			c.flush(ctx, e)
			c.load(ctx, e, !ok)
			<-e.sem
		case <-ctx.Done():
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	now := FoundNow{Found: e.found.cur, Saved: e.found.have, CantRead: !ok}
	if c.Saved != nil && !e.found.synced {
		// The saved entries may hold more than this copy read: never
		// complete until they are read.
		now.CantLoad, now.Complete, now.CutShort = true, false, true
		// Busy only when this read didn't ask (its turn was held
		// elsewhere, or its ctx had ended), and no read holding the turn
		// waits on the database: that one says the database is slow.
		now.Busy = !asked && !e.found.inDB
	}
	return now
}
