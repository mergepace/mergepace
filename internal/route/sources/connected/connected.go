// Package connected joins the registered task sources (sources.Default) to
// the connections repositories keep: Kinds are what a repository can connect
// to, and TaskSources are what the router reads. A repository that connects
// a tracker gets its tasks; one that doesn't costs one look at the database.
// Nothing here names a tracker.
package connected

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
	"github.com/mergepace/mergepace/internal/wording"
)

const (
	// readWait bounds one read or write of a tracker, so one that doesn't
	// answer never holds up the tasks of the others for long.
	readWait = 10 * time.Second
	// maxPage is the most bytes read of one page of tasks: a hundred with
	// long descriptions pass the client's usual 1 MB.
	maxPage = 8 << 20
	// maxKept bounds the connections whose client and state are kept in
	// memory, and maxKeptOrg those of one organization.
	maxKept, maxKeptOrg = 10000, 1000
)

// Kinds are the registered sources a repository connects to: the ones with
// something to give (an option or a secret). GitHub issues and Mergepace's
// own list have neither.
func Kinds(r *sources.Registry) []sources.Source {
	var out []sources.Source
	for _, k := range r.All() {
		if len(k.Spec.Options)+len(k.Spec.Secrets) > 0 {
			out = append(out, k)
		}
	}
	return out
}

// Tracker is an integration that reads tasks: it can be tried before anything
// is saved, and can list the places to read from.
type Tracker interface {
	integration.Connectable
	// Try reads the tasks once, as conn says, and says what it found.
	Try(ctx context.Context, conn integration.Connection) (Found, error)
	// Form says how a form asks for it.
	Form() Form
	// Places are the places conn's secret can see (sources.Source.Places).
	Places(ctx context.Context, conn integration.Connection) ([]taskhelp.Place, error)
}

// Form says how a form asks for a tracker's options.
type Form struct {
	// Place and Label are the options asked for after the secret
	// (sources.Source).
	Place, Label string
	// Lists says that Places answers, so the place can be picked.
	Lists bool
}

// Connectable is k as an integration a repository connects to.
func Connectable(k sources.Source) Tracker { return connectable{k} }

type connectable struct{ k sources.Source }

func (c connectable) Name() string           { return c.k.Spec.Name }
func (c connectable) Spec() integration.Spec { return c.k.Spec }
func (c connectable) Form() Form {
	return Form{Place: c.k.Place, Label: c.k.Label, Lists: c.k.Places != nil}
}

func (c connectable) Places(ctx context.Context, conn integration.Connection) ([]taskhelp.Place, error) {
	if c.k.Places == nil {
		return nil, nil
	}
	return c.k.Places(ctx, conn.Options, conn.Secrets, newClient(c.k))
}

// Test reads the tasks once and says what it found.
func (c connectable) Test(ctx context.Context, conn integration.Connection) (string, error) {
	f, err := c.Try(ctx, conn)
	if err != nil {
		return "", err
	}
	return f.String(), nil
}

func (c connectable) Try(ctx context.Context, conn integration.Connection) (Found, error) {
	f := Found{Tool: c.k.Spec.Title}
	src, err := c.k.New(conn.Options, conn.Secrets, newClient(c.k))
	if err != nil {
		return f, err
	}
	if p, ok := src.(sources.Placed); ok {
		if f.Place, err = p.Place(ctx); err != nil {
			return f, err
		}
	}
	for _, o := range c.k.Spec.Options {
		if o.Key == c.k.Label {
			f.Kind, f.Label = strings.ToLower(o.Label), cmp.Or(strings.TrimSpace(conn.Options[o.Key]), o.Default)
		}
	}
	tasks, err := src.Tasks(ctx, "")
	f.Tasks = len(tasks)
	return f, err
}

// Found is what trying a connection found.
type Found struct {
	// Tool and Place are their names for a person; Place is "" when the
	// tool gives none.
	Tool, Place string
	// Kind is what the tool calls a label ("label", "tag") and Label the one
	// that marks a task; "" when the tool has none to ask for.
	Kind, Label string
	// Tasks is how many open tasks have it.
	Tasks int
}

// String says it in a sentence or two.
func (f Found) String() string {
	switch {
	case (f.Place == "" || f.Label == "") && f.Tasks == 0:
		return f.Tool + " answered. It has no open tasks with that label yet."
	case f.Place == "" || f.Label == "":
		return fmt.Sprintf("Read %s from %s.", wording.Count(f.Tasks, "open task", "open tasks"), f.Tool)
	case f.Tasks == 0:
		return fmt.Sprintf("No open task in %s has the %s %s. Add the %s to one in %s and it shows here within a minute.", f.Place, f.Kind, f.Label, f.Kind, f.Tool)
	}
	return fmt.Sprintf("%s in %s %s the %s %s.", wording.Count(f.Tasks, "open task", "open tasks"), f.Place, wording.Plural(f.Tasks, "has", "have"), f.Kind, f.Label)
}

// readTasks reads src's tasks. When there are none, or the service doesn't
// find what it is set to, it looks the place up: one the secret can't see
// answers as if it were only empty.
func readTasks(ctx context.Context, src route.TaskSource, repo string) ([]route.Task, error) {
	tasks, err := src.Tasks(ctx, repo)
	if p, ok := src.(sources.Placed); ok && len(tasks) == 0 && (err == nil || taskhelp.NotFound(err)) {
		if _, placeErr := p.Place(ctx); placeErr != nil {
			return nil, placeErr
		}
	}
	return tasks, err
}

// newClient is a client for one connection. It is never shared between two:
// a rate limit and an outage are remembered per host, and one customer's key
// at its limit must not stop another's on the same service.
func newClient(k sources.Source) *integration.Client {
	return &integration.Client{Name: k.Spec.Name, Title: k.Spec.Title, MaxBody: maxPage, Health: &integration.Health{}}
}

// Opened is a repository's connection, for one call.
type Opened struct {
	integration.Connection
	// Unseal opens the connection's secrets, for a call that needs them:
	// saying whether a repository is connected doesn't. Nil when Secrets
	// holds them already.
	Unseal func(context.Context) (map[string]string, error)
	// Version changes when the connection is made again or changed, so what
	// is remembered of the old one (a refused key, an outage) is dropped.
	Version string
	// Guard checks and logs the calls made with it.
	Guard *integration.Guard
}

// Open finds repo's connection to the named tracker, its secrets still sealed;
// found is false when it has none.
type Open func(ctx context.Context, repo, name string) (c Opened, found bool, err error)

// State is how a tracker's last read for a repository went.
type State struct {
	At time.Time
	// Tasks is how many it had (Problem "").
	Tasks int
	// Problem is why it couldn't be read, in plain words, and Since when
	// that started.
	Problem string
	Since   time.Time
}

// Set is every kind for every repository.
type Set struct {
	open  Open
	log   *slog.Logger
	now   func() time.Time
	kinds []*Source

	mu   sync.Mutex
	kept *listcache.LRU[string, kept]
}

// kept is what is remembered of a repository's connection: never a secret.
type kept struct {
	version string
	client  *integration.Client
	state   State
}

// New is the set of kinds, whose connections open finds.
func New(kinds []sources.Source, open Open, log *slog.Logger, now func() time.Time) *Set {
	s := &Set{open: open, log: log, now: now, kept: listcache.NewLRU[string, kept](maxKept, maxKeptOrg, orgOf)}
	for _, k := range kinds {
		s.kinds = append(s.kinds, &Source{set: s, kind: k})
	}
	return s
}

// orgOf is the group a kept entry counts in: its repository's owner.
func orgOf(key string) string {
	_, repo, _ := strings.Cut(key, "\x00")
	org, _, _ := strings.Cut(repo, "/")
	return org
}

func keyOf(name, repo string) string { return name + "\x00" + strings.ToLower(repo) }

// TaskSources are the set's sources, for the router.
func (s *Set) TaskSources() []route.TaskSource {
	out := make([]route.TaskSource, len(s.kinds))
	for i, k := range s.kinds {
		out[i] = k
	}
	return out
}

// StateOf is how the last read of the named tracker for repo went; false
// before the first since the server started.
func (s *Set) StateOf(repo, name string) (State, bool) {
	k, ok := s.kept.Get(keyOf(name, repo))
	return k.state, ok && !k.state.At.IsZero()
}

// Source is one kind of tracker, for every repository connected to it.
type Source struct {
	set  *Set
	kind sources.Source
}

var _ route.ConnectedSource = (*Source)(nil)

// Name is the kind's name.
func (s *Source) Name() string { return s.kind.Spec.Name }

// Title is the kind's name for people.
func (s *Source) Title() string { return s.kind.Spec.Title }

// Owns says whether ref is in the kind's form.
func (s *Source) Owns(ref string) bool { return s.kind.Ref.Owns(ref) }

// Connected says whether repo is connected to this tracker.
func (s *Source) Connected(ctx context.Context, repo string) (bool, error) {
	_, found, err := s.set.open(ctx, repo, s.Name())
	return found, err
}

// State is how repo's last read went (Set.StateOf).
func (s *Source) State(repo string) (State, bool) { return s.set.StateOf(repo, s.Name()) }

// Seen keeps n as what repo's tracker holds: a try that was just saved read
// it, so a page needn't wait for the next read to say so.
func (s *Source) Seen(repo string, n int) {
	s.set.mu.Lock()
	// The old connection's client goes, and what was wrong with it.
	s.set.kept.Put(keyOf(s.Name(), repo), kept{})
	s.set.mu.Unlock()
	s.note(repo, n, nil)
}

// with calls do with the source of repo's connection, its calls checked by
// the connection's guard; it does nothing when repo has none.
func (s *Source) with(ctx context.Context, repo string, do func(context.Context, route.TaskSource) error) error {
	ctx, cancel := context.WithTimeout(ctx, readWait)
	defer cancel()
	c, found, err := s.set.open(ctx, repo, s.Name())
	if err != nil || !found {
		return err
	}
	if c.Unseal != nil {
		if c.Secrets, err = c.Unseal(ctx); err != nil {
			return err
		}
	}
	src, err := s.kind.New(c.Options, c.Secrets, s.client(repo, c.Version))
	if err != nil {
		return err
	}
	return do(integration.WithGuard(ctx, c.Guard), src)
}

// client is the connection's own client, made again when it changed.
func (s *Source) client(repo, version string) *integration.Client {
	s.set.mu.Lock()
	defer s.set.mu.Unlock()
	key := keyOf(s.Name(), repo)
	k, ok := s.set.kept.Get(key)
	if !ok || k.client == nil || k.version != version {
		was := k
		k = kept{version: version, client: newClient(s.kind)}
		if was.client == nil {
			k.state = was.state // of the connection just saved (Seen)
		}
		s.set.kept.Put(key, k)
	}
	return k.client
}

// Tasks reads repo's tasks from its tracker: none when it isn't connected.
func (s *Source) Tasks(ctx context.Context, repo string) ([]route.Task, error) {
	var tasks []route.Task
	read := false
	err := s.with(ctx, repo, func(ctx context.Context, src route.TaskSource) (err error) {
		read = true
		tasks, err = readTasks(ctx, src, repo)
		return err
	})
	if err != nil {
		if ctx.Err() == nil { // the caller gave up: that says nothing of the tracker
			s.note(repo, 0, err)
		}
		return nil, err
	}
	if read {
		s.note(repo, len(tasks), nil)
	}
	return tasks, nil
}

// Done ends ref in repo's tracker.
func (s *Source) Done(ctx context.Context, repo, ref string) error {
	return s.with(ctx, repo, func(ctx context.Context, src route.TaskSource) error { return src.Done(ctx, repo, ref) })
}

// RefState says whether ref, a task of this tracker, is done, from repo's
// connection. A repository that isn't connected to it, or a ref of another
// project or team, is not this source's (route.ErrRefNotHere).
func (s *Source) RefState(ctx context.Context, repo, ref string) (string, error) {
	st, found := "", false
	err := s.with(ctx, repo, func(ctx context.Context, src route.TaskSource) error {
		rs, ok := src.(route.RefStater)
		if !ok {
			return nil
		}
		found = true
		var err error
		st, err = rs.RefState(ctx, repo, ref)
		return err
	})
	if err != nil {
		return "", err
	}
	if !found {
		return "", route.ErrRefNotHere
	}
	return st, nil
}

// note keeps how a read went, and logs when a tracker stops or starts
// answering, once each.
func (s *Source) note(repo string, n int, err error) {
	s.set.mu.Lock()
	defer s.set.mu.Unlock()
	key, now := keyOf(s.Name(), repo), s.set.now().UTC()
	k, _ := s.set.kept.Get(key)
	was := k.state
	k.state = State{At: now, Tasks: n}
	if err != nil {
		k.state.Problem, k.state.Since = problemText(s.kind.Spec.Title, err), now
		if was.Problem != "" {
			k.state.Since = was.Since
		}
	}
	s.set.kept.Put(key, k)
	switch {
	case err != nil && was.Problem == "":
		s.set.log.Warn("task source can't be read; its tasks wait, the others go on", "repo", repo, "source", s.Name(), "err", err)
	case err == nil && was.Problem != "":
		s.set.log.Info("task source can be read again", "repo", repo, "source", s.Name())
	}
}

// problemText is err for a person.
func problemText(title string, err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return title + " didn't answer in time."
	}
	return err.Error()
}
