package told

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/faults"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/store"
)

// fake is a database with the operators who signed in and the cases of
// the last minute; it keeps each notification once per person and key, as
// the real one does. Only the calls Operators makes are filled in.
type fake struct {
	notify.Store
	mu        sync.Mutex
	people    map[string]int64
	times     []store.OperatorCaseTime
	peopleErr error
	items     []notify.Item
}

func (f *fake) OperatorPeople(_ context.Context, logins []string, _ time.Time) ([]int64, error) {
	var out []int64
	for _, l := range logins {
		if id, ok := f.people[l]; ok {
			out = append(out, id)
		}
	}
	return out, f.peopleErr
}

func (f *fake) OperatorCaseTimes(context.Context, time.Time) ([]store.OperatorCaseTime, error) {
	return f.times, nil
}

func (f *fake) AddItems(_ context.Context, items []notify.Item) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, it := range items {
		if slices.ContainsFunc(f.items, func(o notify.Item) bool { return o.Person == it.Person && o.Key == it.Key }) {
			continue
		}
		f.items = append(f.items, it)
		n++
	}
	return n, nil
}

var at = time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)

func TestOperatorsToldEachCaseOnce(t *testing.T) {
	t.Parallel()
	f := &fake{people: map[string]int64{"octo": 1}, times: []store.OperatorCaseTime{{Source: operator.Report, Opened: at}}}
	for range 2 { // a second server copy telling the same case adds nothing
		if err := Operators(context.Background(), f, f, []string{"octo", "nobody"}, []int64{7}, at, "https://m.example.com/"); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.items) != 1 {
		t.Fatalf("items = %+v, want one", f.items)
	}
	it := f.items[0]
	if it.Person != 1 || it.Kind != notify.KindOperatorCase || it.Link != "https://m.example.com/admin/case/7" || it.Text != "A new case needs you." {
		t.Errorf("item = %+v", it)
	}
}

// Stuck work opens quietly, so it never makes a burst; enough told cases in
// a minute (faults.Together) make one line for all.
func TestOperatorsBurstLeavesStuckWorkOut(t *testing.T) {
	t.Parallel()
	var quiet, loud []store.OperatorCaseTime
	for range faults.Together {
		quiet = append(quiet, store.OperatorCaseTime{Source: operator.Stuck})
		loud = append(loud, store.OperatorCaseTime{Source: operator.Report})
	}
	quiet = append(quiet, store.OperatorCaseTime{Source: operator.Report})
	f := &fake{people: map[string]int64{"octo": 1}, times: quiet}
	if err := Operators(context.Background(), f, f, []string{"octo"}, []int64{9}, at, ""); err != nil {
		t.Fatal(err)
	}
	if len(f.items) != 1 || f.items[0].Link != "/admin/case/9" {
		t.Fatalf("stuck work made a burst: %+v", f.items)
	}
	f = &fake{people: map[string]int64{"octo": 1}, times: loud}
	if err := Operators(context.Background(), f, f, []string{"octo"}, []int64{9}, at, ""); err != nil {
		t.Fatal(err)
	}
	if len(f.items) != 1 || f.items[0].Text != strconv.Itoa(faults.Together)+" new cases need you." {
		t.Fatalf("burst = %+v", f.items)
	}
}

func TestOperatorsNobodyToTell(t *testing.T) {
	t.Parallel()
	f := &fake{people: map[string]int64{}}
	if err := Operators(context.Background(), f, f, []string{"octo"}, []int64{1}, at, ""); err != nil || len(f.items) != 0 {
		t.Fatalf("err %v, items %+v", err, f.items)
	}
	if err := Operators(context.Background(), nil, nil, []string{"octo"}, []int64{1}, at, ""); err != nil {
		t.Fatalf("no database: %v", err)
	}
	down := errors.New("down")
	f = &fake{people: map[string]int64{"octo": 1}, peopleErr: down}
	if err := Operators(context.Background(), f, f, []string{"octo"}, []int64{1}, at, ""); !errors.Is(err, down) {
		t.Fatalf("err = %v, want the read's", err)
	}
}
