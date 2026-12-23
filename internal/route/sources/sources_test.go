package sources_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources"
	"github.com/mergepace/mergepace/internal/route/sources/sourcetest"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
	"github.com/mergepace/mergepace/internal/store"
)

// memTasks keeps the built-in list in memory, with the store's rule that a
// done task is not done again.
type memTasks struct {
	mu    sync.Mutex
	tasks map[string]store.OwnTask
}

func (m *memTasks) PutOwnTask(context.Context, store.OwnTask, store.OwnTaskPut, time.Time) (string, error) {
	return "", fmt.Errorf("the kit seeds the store directly")
}
func (m *memTasks) RemoveOwnTask(context.Context, string, string, time.Time) (store.OwnTask, error) {
	return store.OwnTask{}, fmt.Errorf("not used")
}
func (m *memTasks) DoneOwnTask(_ context.Context, repo, ref, _ string, _ time.Time) (store.OwnTask, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[ref]
	if !ok || t.State == store.OwnTaskDone {
		return store.OwnTask{}, false, nil
	}
	t.State = store.OwnTaskDone
	m.tasks[ref] = t
	return t, true, nil
}
func (m *memTasks) OpenOwnTasks(_ context.Context, repo string, limit int) ([]store.OwnTask, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.OwnTask
	for _, t := range m.tasks {
		if t.State == store.OwnTaskOpen {
			out = append(out, t)
		}
	}
	return out[:min(len(out), limit)], nil
}

func TestBuiltinPassesTheKit(t *testing.T) {
	t.Parallel()
	src := sources.Builtin()
	sourcetest.Run(t, src.Spec, func(t *testing.T) sourcetest.Fixture {
		m := &memTasks{tasks: map[string]store.OwnTask{}}
		ts, err := src.New(nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		b := ts.(*route.Builtin)
		b.Store = m
		return sourcetest.Fixture{
			Source: b, Repo: "acme/app", DoneCloses: true, Foreign: []string{"#12", "#1", "1abc", "has space", "x/y"},
			Seed: func(items []sourcetest.Item) []string {
				m.mu.Lock()
				defer m.mu.Unlock()
				m.tasks = map[string]store.OwnTask{}
				var refs []string
				for i, it := range items {
					ref := fmt.Sprintf("mp-%06x", i+1)
					prio := 0
					if it.Urgent {
						prio = route.UrgentPriority
					}
					m.tasks[ref] = store.OwnTask{Repo: "acme/app", Ref: ref, Title: it.Title, Paths: it.Paths, DoneWhen: it.DoneWhen, Priority: prio,
						Order: time.Unix(int64(i), 0).UTC(), State: store.OwnTaskOpen}
					refs = append(refs, ref)
				}
				return refs
			},
			Closed: func(ref string) bool {
				m.mu.Lock()
				defer m.mu.Unlock()
				return m.tasks[ref].State == store.OwnTaskDone
			},
		}
	})
}

func fakeSource(name, pattern string, examples ...string) sources.Source {
	return sources.Source{
		Spec: integration.Spec{Name: name, Title: name, Area: integration.AreaTaskSource, Docs: "docs/tasks.md"},
		Ref:  taskhelp.MustPattern(pattern), Examples: examples,
		New: func(map[string]string, map[string]string, *integration.Client) (route.TaskSource, error) {
			return nil, nil
		},
	}
}

func TestRegisterRefusesMistakes(t *testing.T) {
	t.Parallel()
	var r sources.Registry
	r.Register(fakeSource("linear", `[A-Z]+-[0-9]+`, "ENG-12"))
	r.Register(fakeSource("tracker-b", `![0-9]+`, "!12"))
	if err := r.CheckEnabled([]string{"linear", "tracker-b"}); err != nil {
		t.Fatalf("two different forms: %v", err)
	}
	bad := map[string]sources.Source{
		"a second source owning the same ref": fakeSource("tracker-c", `[A-Z]{2,5}-[0-9]+`, "ENG-12"),
		"the same name twice":                 fakeSource("linear", `LIN:[0-9]+`, "LIN:1"),
		"no example refs":                     fakeSource("asana", `a:[0-9]+`),
		"an example it doesn't own":           fakeSource("trello", `t:[0-9]+`, "x:1"),
		"an area that isn't task_source": func() sources.Source {
			s := fakeSource("notify", `n:[0-9]+`, "n:1")
			s.Spec.Area = integration.AreaNotifier
			return s
		}(),
		"no New": func() sources.Source {
			s := fakeSource("plain", `p:[0-9]+`, "p:1")
			s.New = nil
			return s
		}(),
		"no ref form": {Spec: integration.Spec{Name: "blank", Title: "Blank", Area: integration.AreaTaskSource, Docs: "docs/tasks.md"},
			New: func(map[string]string, map[string]string, *integration.Client) (route.TaskSource, error) {
				return nil, nil
			}},
	}
	for name, s := range bad {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Register accepted %s", name)
				}
			}()
			r.Register(s)
		}()
	}
	if got := r.Names(); !slices.Equal(got, []string{"linear", "tracker-b"}) {
		t.Errorf("a refused source was kept: names = %v", got)
	}
}

// The built-in list's form is broad, so a tracker may own refs it also
// matches ("ABC-123"); two other sources may not.
func TestBuiltinFormMayOverlapATracker(t *testing.T) {
	t.Parallel()
	var r sources.Registry
	r.Register(sources.Builtin())
	r.Register(fakeSource("tracker-a", `[A-Z]+-[0-9]+`, "ABC-123"))
	if err := r.CheckEnabled([]string{"builtin", "tracker-a"}); err != nil {
		t.Fatalf("a tracker next to the built-in list: %v", err)
	}
	defer func() {
		if recover() == nil {
			t.Error("Register accepted two non-built-in sources with the same form")
		}
	}()
	r.Register(fakeSource("tracker-b", `[A-Z]+-[0-9]+`, "ABC-123"))
}

func TestCheckEnabledRefusesTwoTrackersWithTheSameForm(t *testing.T) {
	t.Parallel()
	var r sources.Registry
	r.Register(sources.Builtin())
	r.Register(fakeSource("tracker-a", `[A-Z]+-[0-9]+`, "ABC-123"))
	r.Register(fakeSource("tracker-c", `![0-9]+`, "!1"))
	if err := r.CheckEnabled([]string{"tracker-a", "tracker-c", "builtin"}); err != nil {
		t.Fatal(err)
	}
	if err := r.CheckEnabled([]string{"tracker-a", "nope"}); err == nil {
		t.Error("CheckEnabled accepted a source that isn't registered")
	}
}
