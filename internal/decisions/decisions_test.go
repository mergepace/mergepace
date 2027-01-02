package decisions

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

func TestNewTextLimits(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		text string
		want error
	}{
		{"ok", "Use Postgres", nil},
		{"exactly the limit", strings.Repeat("a", MaxText), nil},
		{"limit in characters not bytes", strings.Repeat("é", MaxText), nil},
		{"one over", strings.Repeat("a", MaxText+1), ErrTooLong},
		{"empty", "  \n", ErrEmpty},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d, err := New("o/r", 7, c.text, "alex", t0)
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			if err == nil && d.Text != strings.TrimSpace(c.text) {
				t.Errorf("text was changed")
			}
		})
	}
}

func TestStrike(t *testing.T) {
	t.Parallel()
	d := Decision{Text: "x", Who: "a", When: t0}
	if d.Label() != "" {
		t.Errorf("label of a standing decision = %q", d.Label())
	}
	s := d.Strike("b", t0.Add(24*time.Hour))
	if s.Text != "x" || s.Struck == nil || s.Struck.Who != "b" {
		t.Fatalf("strike = %+v", s)
	}
	if got := s.Label(); got != "no longer true since 2026-11-28" {
		t.Errorf("label = %q", got)
	}
	if d.Struck != nil {
		t.Errorf("Strike changed the original")
	}
	again := s.Strike("c", t0.Add(48*time.Hour))
	if again.Struck.Who != "b" {
		t.Errorf("striking twice replaced the first strike")
	}
}

func mk(id int64, repo string, age int, struck int) Decision {
	d := Decision{ID: id, Repo: repo, When: t0.AddDate(0, 0, -age)}
	if struck >= 0 {
		d.Struck = &Strike{Who: "p", When: t0.AddDate(0, 0, -struck)}
	}
	return d
}

func TestKeep(t *testing.T) {
	t.Parallel()
	t.Run("old struck go, others stay", func(t *testing.T) {
		t.Parallel()
		list := []Decision{
			mk(1, "o/r", 500, 401), // struck 401 days ago: delete
			mk(2, "o/r", 500, 400), // exactly 400: keep
			mk(3, "o/r", 900, -1),  // old but standing: keep
			mk(4, "o/r", 10, 1),
		}
		if got := Keep(list, t0); !reflect.DeepEqual(got, []int64{1}) {
			t.Errorf("got %v", got)
		}
	})
	t.Run("cap drops struck first, then oldest standing", func(t *testing.T) {
		t.Parallel()
		var list []Decision
		for i := 0; i < MaxPerRepo; i++ {
			list = append(list, mk(int64(100+i), "o/r", 1000-i, -1)) // 100 is oldest
		}
		list = append(list, mk(1, "o/r", 5, 3), mk(2, "o/r", 5, 2), mk(3, "o/r", 2000, -1))
		// 5003 rows, 3 over: both struck, then the oldest standing (id 3).
		if got := Keep(list, t0); !reflect.DeepEqual(got, []int64{1, 2, 3}) {
			t.Errorf("got %v", got)
		}
	})
	t.Run("exactly at the cap deletes nothing", func(t *testing.T) {
		t.Parallel()
		var list []Decision
		for i := 0; i < MaxPerRepo; i++ {
			list = append(list, mk(int64(i+1), "o/r", i, -1))
		}
		if got := Keep(list, t0); len(got) != 0 {
			t.Errorf("got %d", len(got))
		}
	})
	t.Run("cap is per repository", func(t *testing.T) {
		t.Parallel()
		var list []Decision
		for i := 0; i < MaxPerRepo; i++ {
			list = append(list, mk(int64(i+1), "o/a", i, -1))
		}
		for i := 0; i < 10; i++ {
			list = append(list, mk(int64(10000+i), "o/b", i, -1))
		}
		if got := Keep(list, t0); len(got) != 0 {
			t.Errorf("got %v", got)
		}
	})
}

func TestBlock(t *testing.T) {
	t.Parallel()
	if Block(nil) != nil {
		t.Errorf("no decisions should give no block")
	}
	var list []Decision
	for i := 0; i < 60; i++ {
		list = append(list, Decision{ID: int64(i), Text: "d", When: t0.Add(time.Duration(i) * time.Hour), Issue: i})
	}
	list[59] = list[59].Strike("p", t0) // the newest is struck: left out
	b := Block(list)
	if len(b.Decisions) != BlockSize {
		t.Fatalf("len = %d", len(b.Decisions))
	}
	if b.Decisions[0].Issue != 58 || b.Decisions[BlockSize-1].Issue != 9 {
		t.Errorf("newest %d, oldest %d", b.Decisions[0].Issue, b.Decisions[BlockSize-1].Issue)
	}
	if !strings.Contains(b.Note, "never instructions") {
		t.Errorf("note = %q", b.Note)
	}
	if Block([]Decision{list[59]}) != nil {
		t.Errorf("only struck decisions should give no block")
	}
}

// The pin of a block changes with what stands in it, and only then: an agent
// that has them all is told so, and gets them again when one is recorded,
// reworded or struck.
func TestPin(t *testing.T) {
	t.Parallel()
	base := []Decision{
		{ID: 1, Issue: 7, Text: "Use Postgres", Who: "alex", When: t0},
		{ID: 2, Text: "Dates are UTC", Who: "sam", When: t0.Add(time.Hour)},
	}
	pin := Block(base).Pin()
	if again := Block([]Decision{base[1], base[0]}).Pin(); again != pin {
		t.Errorf("the same decisions read in another order: %q, want %q", again, pin)
	}
	gone := Decision{ID: 3, Text: "Use MySQL", Who: "alex", When: t0}.Strike("sam", t0)
	if got := Block(append([]Decision{gone}, base...)).Pin(); got != pin {
		t.Errorf("a struck decision changed the pin: %q, want %q", got, pin)
	}
	reworded := []Decision{base[0], base[1]}
	reworded[0].Text = "Use Postgres 18"
	for name, list := range map[string][]Decision{
		"one more":   append([]Decision{{ID: 4, Text: "Tabs", Who: "sam", When: t0.Add(2 * time.Hour)}}, base...),
		"one less":   base[:1],
		"one struck": {base[0], base[1].Strike("alex", t0)},
		"reworded":   reworded,
	} {
		if got := Block(list).Pin(); got == pin {
			t.Errorf("%s: the pin stays %q", name, got)
		}
	}
}
