// Package scim is the part of SCIM 2.0 (RFC 7643 and 7644) a company's
// sign-in needs to keep a workspace's people in sync (#1432): it says who
// works there and which groups they are in, and Mergepace's roles follow.
//
// A company's key reaches its own workspace only. What it sends never touches
// a code host, never makes anyone an Owner and never matches a person by a
// name or an email: only by externalId, the ID their sign-in carries. Where
// the rules live is the Store (store.DB), so every change is one transaction
// with its audit entry.
package scim

import (
	"context"
	"errors"
	"strings"
	"time"
)

// Path is where a company's sign-in calls.
const Path = "/scim/v2"

// Limits of one workspace, and of one call.
const (
	MaxPeople = 20000
	MaxGroups = 2000
	MaxPage   = 200     // people or groups in one answer
	maxBody   = 1 << 20 // bytes
	maxText   = 256     // characters of a name or an ID
)

// Person is someone who works at the company.
type Person struct {
	ID         string // ours
	ExternalID string // the company's: the subject of their sign-in
	UserName   string
	Name       string
	Active     bool
	Created    time.Time
	Updated    time.Time
}

// formerPrefix starts a FormerID. Our IDs of people are UUIDs, which
// never hold a colon, so the two never mix.
const formerPrefix = "externalId:"

// FormerID is how Handler.Left is told of an externalId a person had
// before the company gave them another: whoever signed in with it lost
// what it gave them (#1749).
func FormerID(externalID string) string { return formerPrefix + externalID }

// ParseFormerID is the externalId in a FormerID; false for anything else,
// such as a person's ID.
func ParseFormerID(s string) (string, bool) {
	id, ok := strings.CutPrefix(s, formerPrefix)
	return id, ok && id != ""
}

// Group is a group of the company. Members are people's IDs.
type Group struct {
	ID         string
	ExternalID string
	Name       string
	Members    []string
	Created    time.Time
	Updated    time.Time
}

// Find narrows a list to one attribute's exact value; the zero Find lists all.
type Find struct{ Attr, Value string }

// The attributes a list can be narrowed by.
const (
	ByUserName   = "userName"
	ByExternalID = "externalId"
	ByName       = "displayName"
)

// Members is a change of a group's members: with Replace, Add is all of them.
type Members struct {
	Replace     bool
	Add, Remove []string
}

// The Store's answers.
var (
	ErrNotFound = errors.New("scim: not there")
	// ErrTaken: another person or group of the company has the ID or name.
	ErrTaken = errors.New("scim: already used")
	// ErrFull: the workspace has as many as it can.
	ErrFull = errors.New("scim: too many")
	// ErrNoSuchMember: a member named isn't a person of the company.
	ErrNoSuchMember = errors.New("scim: no such member")
)

// Store keeps the people and groups (store.DB). workspace is always the one
// SyncWorkspace gave for the caller's key.
type Store interface {
	// SyncWorkspace is the workspace whose key this is; false for none.
	SyncWorkspace(ctx context.Context, key string, now time.Time) (string, bool, error)
	SyncPeople(ctx context.Context, workspace string, f Find, offset, limit int) ([]Person, int, error)
	SyncPerson(ctx context.Context, workspace, id string) (Person, error)
	// SaveSyncPerson adds p (no ID) or changes it. Turned off, everything
	// they have through the company ends in the same transaction.
	SaveSyncPerson(ctx context.Context, workspace string, p Person, now time.Time) (Person, error)
	RemoveSyncPerson(ctx context.Context, workspace, id string, now time.Time) error
	// SyncGroups lists groups, with their members when asked.
	SyncGroups(ctx context.Context, workspace string, f Find, offset, limit int, members bool) ([]Group, int, error)
	SyncGroup(ctx context.Context, workspace, id string, members bool) (Group, error)
	// SaveSyncGroup adds g (no ID) or changes its name and external ID, and
	// its members by m.
	SaveSyncGroup(ctx context.Context, workspace string, g Group, m Members, now time.Time) (Group, error)
	RemoveSyncGroup(ctx context.Context, workspace, id string, now time.Time) error
}
