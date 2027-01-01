package agentrules

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/plaintext"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/wording"
)

// References are the documents the rules point to (docs/design/projects/
// README.md, "References: documents the rules point to"): an architecture
// guide, a handbook, design notes. Each level lists up to MaxReferences;
// Mergepace reads each one from its doc source (sources.Default), pins the
// version it read and keeps the text in the database (store.DB's
// agent_references), so a restart or another server copy serves the same
// pin and reads nothing again. A later new version is held, not served,
// until a person accepts it, except where the source's own reviews decided
// the change (Pinned.Apply's moves).
//
// A reference's text is data, never instructions: nothing here reads it as
// a rule.

// Limits for references.
const (
	// MaxReferences is the most references one level lists.
	MaxReferences = 10
	// MaxReferenceBytes is the most pinned and held text the references of
	// one organization (and of the server level) hold together.
	MaxReferenceBytes = 10 << 20
	// MaxAddressChars is the most characters in an address.
	MaxAddressChars = 1000
)

// Reference is one document a level's rules point to: the doc source it
// comes from (a name registered in sources.Default, like git or web), its
// address there, and a title typed by the person who added it, never read
// from the source. AddedBy is the account ID of whoever added it, set by
// Mergepace when it's saved ("" for the server's file); it's never typed.
//
// Kind is "" for a document and KindSkill for a skill (skills.go): a
// folder in a repository that teaches agents one kind of work, with its
// Name, When and Roles, all typed by the person adding it and never read
// from the source.
type Reference struct {
	Source  string   `json:"source" yaml:"source"`
	Address string   `json:"address" yaml:"address"`
	Title   string   `json:"title" yaml:"title"`
	Kind    string   `json:"kind,omitempty" yaml:"kind,omitempty"`
	Name    string   `json:"name,omitempty" yaml:"name,omitempty"`
	When    string   `json:"when,omitempty" yaml:"when,omitempty"`
	Roles   []string `json:"roles,omitempty" yaml:"roles,omitempty"`
	AddedBy string   `json:"added_by,omitempty" yaml:"-"`
	// MustRead, Version and Files are the must-read mark (docs/design/
	// mustread/README.md, "What it is"), on a skill or a document: agents
	// of Roles (every role when empty) whose task touches Files (every
	// task when empty) must read it, at the version Version picks
	// (VersionFollow, or VersionStay: the pin never moves by itself).
	// Roles on a document only count with the mark.
	MustRead bool     `json:"must_read,omitempty" yaml:"must_read,omitempty"`
	Version  string   `json:"version,omitempty" yaml:"version,omitempty"`
	Files    []string `json:"files,omitempty" yaml:"files,omitempty"`
}

// The version choices of a reference (Reference.Version).
const (
	// VersionFollow follows the source, as references always did: a pin
	// moves by itself where the source's own reviews decided the change,
	// otherwise a newer version waits for Accept. It is the default, and
	// is kept as "".
	VersionFollow = "follow"
	// VersionStay stays on the pinned version: a newer one is only ever
	// offered (held), never taken by itself.
	VersionStay = "stay"
)

// MaxReferenceFiles is the most file patterns one reference's Files lists.
const MaxReferenceFiles = 20

// Stays is whether the reference stays on its pinned version
// (VersionStay).
func (r Reference) Stays() bool { return r.Version == VersionStay }

// Key is what tells references apart within a level: the source and the
// address. Two with the same key are the same document.
func (r Reference) Key() string { return r.Source + " " + r.Address }

// Ref is how answers and messages name a reference: source:address.
func (r Reference) Ref() string { return r.Source + ":" + r.Address }

// Named is how a message about the reference names it: a skill by its
// name, a document by Ref.
func (r Reference) Named() string {
	if r.IsSkill() && r.Name != "" {
		return r.Name
	}
	return r.Ref()
}

// CleanReferences trims each reference, as saves keep them: the source,
// the kind and a skill's name and roles in lower case, roles without
// repeats. A skill with no title takes its name as its title, so a person
// adding one types one name, not two.
func CleanReferences(refs []Reference) []Reference {
	if refs == nil {
		return nil
	}
	out := make([]Reference, 0, len(refs))
	for _, r := range refs {
		c := Reference{
			Source:  strings.ToLower(strings.TrimSpace(r.Source)),
			Address: strings.TrimSpace(r.Address),
			Title:   strings.TrimSpace(r.Title),
			Kind:    strings.ToLower(strings.TrimSpace(r.Kind)),
			Name:    strings.ToLower(strings.TrimSpace(r.Name)),
			When:    strings.TrimSpace(r.When),
			Roles:   cleanRoles(r.Roles),
			AddedBy: strings.TrimSpace(r.AddedBy),

			MustRead: r.MustRead,
			Version:  cleanVersion(r.Version),
			Files:    cleanFiles(r.Files),
		}
		if c.IsSkill() && c.Title == "" {
			c.Title = c.Name
		}
		out = append(out, c)
	}
	return out
}

// cleanVersion is a version choice as saves keep it: lower case, and ""
// for VersionFollow (the default).
func cleanVersion(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == VersionFollow {
		return ""
	}
	return v
}

// cleanFiles is a reference's file patterns trimmed, without empty ones
// or repeats, in their order.
func cleanFiles(files []string) []string {
	var out []string
	for _, f := range files {
		if f = strings.TrimSpace(f); f != "" && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// checkMustRead says what's wrong with a reference's must-read fields, or
// nil: a known version choice, at most MaxReferenceFiles patterns, each one
// principles accept, and known roles (a document's included).
func checkMustRead(name, where string, r Reference) error {
	switch {
	case r.Version != "" && r.Version != VersionStay:
		return fmt.Errorf("%s at %s says version %q; use %s to follow the source or %s to stay on the version read.", name, where, clip(r.Version), VersionFollow, VersionStay)
	case len(r.Files) > MaxReferenceFiles:
		return fmt.Errorf("%s at %s lists %d file patterns; the most is %d. Use fewer, wider patterns, like internal/store/**.", name, where, len(r.Files), MaxReferenceFiles)
	case unknownRole(r.Roles) != "":
		return fmt.Errorf("%s at %s names the role %q, which isn't one of %s. Use those names, or leave roles out for every role.", name, where, clip(unknownRole(r.Roles)), RolesList())
	}
	for _, f := range r.Files {
		if utf8.RuneCountInString(f) > MaxAddressChars || !plaintext.Label(f) {
			return fmt.Errorf("%s at %s has a file pattern Mergepace can't use. Type it again on one line, like internal/store/**.", name, where)
		}
	}
	if err := principles.Validate(principles.Check{Kind: principles.OutsidePaths, AppliesTo: r.Files}); err != nil {
		return fmt.Errorf("%s at %s: %s", name, where, err.Error())
	}
	return nil
}

// CheckReferences says, in plain words, what's wrong with one level's
// references (where names the level, e.g. "this server" or "acme/app"), or
// nil: at most MaxReferences, each with a known source, an address its
// source accepts (its Check, which makes no call) and a one-line title, and
// no document listed twice, and must-read fields it can use (checkMustRead:
// a version choice, file patterns and roles, which documents may have
// too). A skill (Kind KindSkill) also passes
// checkSkill, and no two skills of a level share a name; skills count in
// the level's MaxReferences like any reference. Adding or removing one
// loosens no rule.
func CheckReferences(where string, refs []Reference) error {
	if len(refs) > MaxReferences {
		return fmt.Errorf("References at %s are %d; the most is %d. Remove one first.", where, len(refs), MaxReferences)
	}
	seen := map[string]int{}
	skills := map[string]int{}
	for i, r := range CleanReferences(refs) {
		name := fmt.Sprintf("Reference %d", i+1)
		if r.Title != "" {
			name = fmt.Sprintf("Reference %d (%q)", i+1, clip(r.Title))
		}
		src, known := sources.Default.Lookup(r.Source)
		switch {
		case r.Title == "":
			return fmt.Errorf("%s at %s has no title. Give it a short title, like Architecture guide.", name, where)
		case !plaintext.Label(r.Title):
			return fmt.Errorf("%s at %s has an invisible character or a line break in its title. Type the title again on one line.", name, where)
		case utf8.RuneCountInString(r.Title) > MaxTitleChars:
			return fmt.Errorf("%s at %s has a title of %s characters; the most is %d. Shorten it.", name, where, wording.Thousands(utf8.RuneCountInString(r.Title)), MaxTitleChars)
		case r.Source == "":
			return fmt.Errorf("%s at %s doesn't say where the document is. Pick one of %s.", name, where, sourcesList())
		case !known:
			return fmt.Errorf("%s at %s names %q, which isn't a place Mergepace reads documents from. Pick one of %s.", name, where, clip(r.Source), sourcesList())
		case r.Address == "":
			return fmt.Errorf("%s at %s has no address. Give the address of the document.", name, where)
		case utf8.RuneCountInString(r.Address) > MaxAddressChars || !plaintext.Label(r.Address):
			return fmt.Errorf("%s at %s has an address Mergepace can't use. Paste the address again on one line, at most %s characters.", name, where, wording.Thousands(MaxAddressChars))
		}
		if err := src.Check(r.Address); err != nil {
			return fmt.Errorf("%s at %s: %w", name, where, err)
		}
		if _, twice := seen[r.Key()]; twice {
			return fmt.Errorf("Agents already get %s: it is listed at %s.", r.Title, where)
		}
		seen[r.Key()] = i
		if err := checkMustRead(name, where, r); err != nil {
			return err
		}
		asSkill := r
		if !r.IsSkill() {
			asSkill.Roles = nil // a document's roles are checked above
		}
		if err := checkSkill(name, where, asSkill); err != nil {
			return err
		}
		if r.IsSkill() {
			if j, twice := skills[r.Name]; twice {
				return fmt.Errorf("%s at %s has the same skill name, %s, as reference %d. Give each skill its own name.", name, where, r.Name, j+1)
			}
			skills[r.Name] = i
		}
	}
	return nil
}

// sourcesList is the registered doc sources for a message: "git or web".
func sourcesList() string {
	names := sources.Default.Names()
	switch len(names) {
	case 0:
		return "the places this server reads documents from"
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

// SameReference is whether a and b are the same reference with the same
// fields, roles in order.
func SameReference(a, b Reference) bool {
	return a.Source == b.Source && a.Address == b.Address && a.Title == b.Title && a.Kind == b.Kind &&
		a.Name == b.Name && a.When == b.When && slices.Equal(a.Roles, b.Roles) && a.AddedBy == b.AddedBy &&
		a.MustRead == b.MustRead && a.Version == b.Version && slices.Equal(a.Files, b.Files)
}

// ReferencesChanged is whether a save changes a level's references (their
// order included: answers list them in it).
func ReferencesChanged(a, b []Reference) bool {
	return !slices.EqualFunc(CleanReferences(a), CleanReferences(b), SameReference)
}

// The states of a saved reference.
const (
	// StateNew: added, not read yet; nothing is served.
	StateNew = "new"
	// StatePinned: the pin is the version last read.
	StatePinned = "pinned"
	// StateHeld: a newer version was read and waits for a person to
	// accept it; the pin keeps being served.
	StateHeld = "held"
	// StateUnreadable: the last read failed (Problem says why); the pin,
	// if any, keeps being served.
	StateUnreadable = "unreadable"
	// StateFull: the last read would have passed MaxReferenceBytes, so
	// nothing new was kept; the pin, if any, keeps being served.
	StateFull = "full"
	// StateStopped: the last read found the reference may not be sent (its
	// repository moved to another organization, or which one owns it
	// couldn't be told): nothing new was kept, nothing is held, and the pin
	// isn't served until a later read passes (Problem says why).
	StateStopped = "stopped"
)

// Pinned is what Mergepace keeps of a reference it reads: the pinned
// version and its text (what agents are served), a newer version held for
// a person to accept, when it was last read and is next read, its state
// and, when the last read went wrong, why in plain words.
type Pinned struct {
	Pin        string
	PinnedText string
	HeldPin    string
	HeldText   string
	LastRead   time.Time
	NextRead   time.Time // zero: not read on a timer (the source tells Mergepace of changes)
	State      string
	Problem    string
}

// Served is the pin agents are served: "" while nothing is pinned, or
// while the reference is stopped (StateStopped).
func (p Pinned) Served() string {
	if p.State == StateStopped {
		return ""
	}
	return p.Pin
}

// Size is how many bytes the reference holds against MaxReferenceBytes:
// its pinned and held text.
func (p Pinned) Size() int64 { return int64(len(p.PinnedText) + len(p.HeldText)) }

// Read is the outcome of reading a reference once: the version and text
// read, or the error that stopped it. Stop, with Err, is a read that found
// the reference may not be sent at all now (docs/design/projects, "Who may
// read what": checked on every read), not one that merely failed.
type Read struct {
	// Title is the document's own title, "" for one that has none (a file).
	Title   string
	Version string
	Text    string
	Err     error
	Stop    bool
}

// Apply is p after read of ref at now:
//   - the first version read is pinned;
//   - the same version as the pin changes nothing but the times (a held
//     one is dropped: the document went back to what is pinned);
//   - a newer version is held, and the old pin keeps being served, unless
//     moves (the source's own reviews decided the change: a git branch
//     the code host reports protected with required reviews), which pins
//     it; a reference that stays on its version (Reference.Stays) never
//     moves by itself: the newer version is only held, offered to a
//     person;
//   - an error keeps the pin and what was held, and records "can't read
//     <ref>: <reason>";
//   - a stop (read.Stop) keeps nothing new, drops what was held (so
//     nothing shows under Show changes), stops serving the pin (Served)
//     and records "Can't send <ref>: <reason>" (a skill by its name: "Can't
//     send systematic-debugging: it's private now"); a later read that passes
//     serves the pin again, and a newer version is held as usual;
//   - text that would take the reference past room (the bytes left under
//     MaxReferenceBytes for its organization, the reference's own text not
//     counted) is not kept: the pin stays, and holder says where the cap
//     was reached ("References at acme already hold 10 MB. Remove one
//     first.").
//
// next is when it's read again (NextRead).
func (p Pinned) Apply(ref Reference, read Read, moves bool, room int64, holder string, now, next time.Time) Pinned {
	p.LastRead, p.NextRead = now.UTC(), next
	if read.Stop {
		why := "it can't be checked just now"
		if read.Err != nil {
			why = read.Err.Error()
		}
		p.HeldPin, p.HeldText = "", ""
		p.State, p.Problem = StateStopped, "Can't send "+ref.Named()+": "+why
		return p
	}
	if read.Err != nil {
		p.State, p.Problem = StateUnreadable, "can't read "+ref.Named()+": "+read.Err.Error()
		return p
	}
	p.Problem = ""
	if ref.Stays() {
		moves = false
	}
	switch {
	case read.Version == p.Pin:
		p.HeldPin, p.HeldText = "", ""
	case p.Pin == "" || moves:
		if int64(len(read.Text)) > room {
			return p.full(holder)
		}
		p.Pin, p.PinnedText, p.HeldPin, p.HeldText = read.Version, read.Text, "", ""
	case read.Version != p.HeldPin:
		if int64(len(p.PinnedText)+len(read.Text)) > room {
			return p.full(holder)
		}
		p.HeldPin, p.HeldText = read.Version, read.Text
	}
	p.State = StatePinned
	if p.HeldPin != "" {
		p.State = StateHeld
	}
	return p
}

// Why is the reason in problem, what a read of ref left (Pinned.Problem): a
// sentence without the reference's name.
func (r Reference) Why(problem string) string {
	for _, before := range []string{"can't read ", "Can't send "} {
		if why, ok := strings.CutPrefix(problem, before+r.Named()+": "); ok && why != "" {
			return strings.ToUpper(why[:1]) + why[1:]
		}
	}
	return problem
}

// full is p when a read's text didn't fit under the cap.
func (p Pinned) full(holder string) Pinned {
	p.State, p.Problem = StateFull, FullMessage(holder)
	return p
}

// FullMessage is the refusal past MaxReferenceBytes; holder is the
// organization ("acme") or "this server".
func FullMessage(holder string) string {
	return fmt.Sprintf("References at %s already hold %d MB. Remove one first.", holder, MaxReferenceBytes>>20)
}

// NextRead is when a reference with id is read next after a read at now.
// A source that tells Mergepace of changes (sources.ChangesEvent) isn't
// read on a timer once it holds a pin (zero time): the change event reads
// it. Otherwise it's read once a day, at a time of day set by id, so the
// reads of many references are spread over the day rather than all at
// once; never less than an hour after now.
func NextRead(id int64, changes sources.Changes, pinned bool, now time.Time) time.Time {
	if changes == sources.ChangesEvent && pinned {
		return time.Time{}
	}
	now = now.UTC()
	slot := time.Duration(uint64(id)*0x9E3779B97F4A7C15%uint64(24*time.Hour/time.Second)) * time.Second
	next := now.Truncate(24 * time.Hour).Add(slot)
	for next.Sub(now) < time.Hour {
		next = next.Add(24 * time.Hour)
	}
	return next
}

// PinOf is a reference's pin as Version hashes it: its source, address and
// pin, so a pin that moves changes rules_version and a held version
// doesn't. "" when nothing is pinned yet (nothing is served).
func PinOf(ref Reference, pin string) string {
	if pin == "" {
		return ""
	}
	return ref.Ref() + "@" + pin
}

// CheckReferenceKinds refuses a save of refs whose roles name a kind of
// work (reviewer/<kind>, builder/<kind>) that isn't in force: inForce are
// the kinds' names at the level, the levels above included. The message
// names the kinds that are. References that name no kind pass.
func CheckReferenceKinds(where string, refs []Reference, inForce []string) error {
	for i, r := range CleanReferences(refs) {
		name := fmt.Sprintf("Reference %d at %s", i+1, where)
		if r.Title != "" {
			name = fmt.Sprintf("Reference %d (%q) at %s", i+1, clip(r.Title), where)
		}
		if err := CheckKindRoles(name, r.Roles, inForce); err != nil {
			return err
		}
	}
	return nil
}
