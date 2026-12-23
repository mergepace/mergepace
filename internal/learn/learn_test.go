package learn

import (
	"math"
	"math/rand/v2"
	"testing"
)

func days(n int, newV, oldV float64) []Day {
	d := make([]Day, n)
	for i := range d {
		d[i] = Day{New: newV, Old: oldV, HasNew: true, HasOld: true}
	}
	return d
}

// varied gives 7 pairs where the new day is lower by pct each time, with
// different sizes so the swap test has distinct totals.
func varied(pct float64) []Day {
	d := make([]Day, 7)
	for i := range d {
		old := float64(100 + 10*i)
		d[i] = Day{New: old * (1 - pct), Old: old, HasNew: true, HasOld: true}
	}
	return d
}

func TestSidesPairsAndDeterminism(t *testing.T) {
	t.Parallel()
	for seed := uint64(0); seed < 50; seed++ {
		for p := 0; p < TrialPairs; p++ {
			a, b := DaySide(seed, 2*p), DaySide(seed, 2*p+1)
			if a == b {
				t.Fatalf("seed %d pair %d: both days %s", seed, p, a)
			}
			if a != DaySide(seed, 2*p) {
				t.Fatal("not stable")
			}
		}
	}
	if DaySide(1, -1) != SideOld || DaySide(1, 14) != SideOld {
		t.Fatal("days outside 0 to 13 must be old")
	}
	newCount := 0
	for i := 0; i < 4000; i++ {
		id := "s-" + string(rune('a'+i%26)) + string(rune('a'+i/26%26)) + string(rune('a'+i/676))
		s := StartSide(7, id)
		if s != StartSide(7, id) {
			t.Fatal("start side not stable")
		}
		if s == SideNew {
			newCount++
		}
	}
	if newCount < 1800 || newCount > 2200 {
		t.Fatalf("new starts %d of 4000: not about half", newCount)
	}
}

func TestDecideDaysLimits(t *testing.T) {
	t.Parallel()
	g := Guards{}
	if v, _ := DecideDays(varied(0.30), true, g); v != Kept {
		t.Fatalf("30%% better every pair: %s", v)
	}
	// 20% exactly passes, just under does not.
	if v, w := DecideDays(varied(0.20), true, g); v != Kept {
		t.Fatalf("20%% better: %s %+v", v, w)
	}
	if v, w := DecideDays(varied(0.19), true, g); v != Dropped || w.Code != "not_better_enough" {
		t.Fatalf("19%% better: %s %+v", v, w)
	}
	// Higher is better flips the direction.
	up := varied(0.30)
	for i := range up {
		up[i].New, up[i].Old = up[i].Old, up[i].New
	}
	if v, _ := DecideDays(up, false, g); v != Kept {
		t.Fatalf("higher is better: %s", v)
	}
	if v, _ := DecideDays(up, true, g); v != Dropped {
		t.Fatalf("worse must drop: %s", v)
	}
	// Fewer than 7 pairs in: waiting.
	if v, w := DecideDays(varied(0.3)[:6], true, g); v != Waiting || w.Code != "waiting_days" {
		t.Fatalf("6 pairs in: %s", v)
	}
}

func TestDecideDaysNeedsSixPairsWithWork(t *testing.T) {
	t.Parallel()
	d := varied(0.30)
	d[0].HasNew = false
	if v, _ := DecideDays(d, true, Guards{}); v != Kept {
		t.Fatalf("6 usable pairs: %s", v)
	}
	d[1].HasOld = false
	if v, w := DecideDays(d, true, Guards{}); v != Dropped || w.Code != "not_enough_days" {
		t.Fatalf("5 usable pairs: %s %+v", v, w)
	}
}

func TestDecideDaysLuckLimit(t *testing.T) {
	t.Parallel()
	// 6 pairs, all better: p = 2/64 = 3.1% -> kept. One pair worse in a way
	// that keeps the mean 20% better but not the swap test far enough.
	d := varied(0.30)
	d[0].HasNew = false
	_, w := DecideDays(d, true, Guards{})
	if math.Abs(w.P-2.0/64) > 1e-9 {
		t.Fatalf("p = %v", w.P)
	}
	// One new day much worse than its old day: the total is still better by
	// more than 20% but one flip reaches it, so it is luck.
	m := varied(0.30)
	m[3].New = m[3].Old * 3
	if v, w := DecideDays(m, true, Guards{}); v != Dropped || w.Code != "luck" && w.Code != "not_better_enough" {
		t.Fatalf("%s %+v", v, w)
	}
	l := days(7, 70, 100)
	for i := range l {
		l[i].New = 70 + float64(i)*20 // 70..190: mean 130, worse
	}
	if v, _ := DecideDays(l, true, Guards{}); v == Kept {
		t.Fatal("worse kept")
	}
}

func TestZeroMissingNaNNeverKept(t *testing.T) {
	t.Parallel()
	nan, inf := math.NaN(), math.Inf(1)
	for _, bad := range []float64{0, nan, inf, -1} {
		d := varied(0.30)
		for i := range d {
			d[i].New = bad
		}
		if v, _ := DecideDays(d, true, Guards{}); v == Kept {
			t.Fatalf("new=%v kept", bad)
		}
		d = varied(0.30)
		for i := range d {
			d[i].Old = bad
		}
		if v, _ := DecideDays(d, true, Guards{}); v == Kept {
			t.Fatalf("old=%v kept", bad)
		}
	}
	for _, s := range []Shares{
		{}, {0, 300, 100, 300}, {10, 300, 0, 300}, {-1, 300, 100, 300},
		{10, 300, 400, 300}, {10, 0, 100, 300},
	} {
		if v, _ := DecideShares(s, Guards{}); v == Kept {
			t.Fatalf("%+v kept", s)
		}
	}
	for _, g := range []Guards{{NewAsked: nan}, {OldAsked: nan}, {TokensKnown: true, NewTokens: nan}, {TokensKnown: true, OldTokens: inf}, {NewBreaks: -1}} {
		if v, _ := DecideDays(varied(0.3), true, g); v == Kept {
			t.Fatalf("guards %+v kept", g)
		}
		if v, _ := DecideShares(Shares{80, 300, 120, 300}, g); v == Kept {
			t.Fatalf("guards %+v kept shares", g)
		}
	}
}

func TestDecideSharesLimits(t *testing.T) {
	t.Parallel()
	g := Guards{}
	if v, w := DecideShares(Shares{75, 300, 111, 300}, g); v != Kept {
		t.Fatalf("25%% vs 37%%: %s %+v", v, w)
	}
	// 229 tasks on either side: still waiting; 230: judged.
	if v, w := DecideShares(Shares{50, 229, 85, 230}, g); v != Waiting || w.Code != "waiting_tasks" {
		t.Fatalf("229 new: %s", v)
	}
	if v, _ := DecideShares(Shares{50, 230, 85, 229}, g); v != Waiting {
		t.Fatalf("229 old: %s", v)
	}
	if v, w := DecideShares(Shares{50, 230, 85, 230}, g); v != Kept {
		t.Fatalf("230 each: %s %+v", v, w)
	}
	// 20% better: 80 vs 100 of 1000 is exactly 20% and p small.
	if v, w := DecideShares(Shares{240, 1000, 300, 1000}, g); v != Kept {
		t.Fatalf("exactly 20%%: %s %+v", v, w)
	}
	if v, w := DecideShares(Shares{243, 1000, 300, 1000}, g); v != Dropped || w.Code != "not_better_enough" {
		t.Fatalf("19%%: %s %+v", v, w)
	}
	// 20%+ better but not significant: 4 of 230 vs 5 of 230.
	if v, w := DecideShares(Shares{8, 230, 10, 230}, g); v != Dropped || w.Code != "luck" {
		t.Fatalf("small numbers: %s %+v", v, w)
	}
}

func TestSharesLuckEdge(t *testing.T) {
	t.Parallel()
	// Find the smallest hit count on the new side that is NOT significant and
	// the largest that is, then check the code at each side of the line.
	last := -1
	for h := 0; h <= 100; h++ {
		if twoShareP(h, 230, 100, 230) < MaxLuck {
			last = h
		}
	}
	if last < 0 {
		t.Fatal("no significant count")
	}
	if v, _ := DecideShares(Shares{last, 230, 100, 230}, Guards{}); v != Kept {
		t.Fatalf("%d hits should keep", last)
	}
	if v, w := DecideShares(Shares{last + 1, 230, 100, 230}, Guards{}); v != Dropped || w.Code != "luck" && w.Code != "not_better_enough" {
		t.Fatalf("%d hits: %s %+v", last+1, v, w)
	}
}

func TestGuards(t *testing.T) {
	t.Parallel()
	base := func() Guards {
		return Guards{NewAsked: 1, OldAsked: 1, NewTokens: 100, OldTokens: 100, TokensKnown: true}
	}
	days7, shares := varied(0.30), Shares{75, 300, 111, 300}
	cases := []struct {
		name string
		mod  func(*Guards)
		want Verdict
		code string
	}{
		{"clean", func(*Guards) {}, Kept, "kept"},
		{"one break", func(g *Guards) { g.NewBreaks = 1 }, Kept, "kept"},
		{"one extra break", func(g *Guards) { g.NewBreaks, g.OldBreaks = 1, 0 }, Kept, "kept"},
		{"two breaks stop", func(g *Guards) { g.NewBreaks = 2 }, Stopped, "stopped_broke_main"},
		{"two breaks on both sides still stop", func(g *Guards) { g.NewBreaks, g.OldBreaks = 2, 2 }, Stopped, "stopped_broke_main"},
		{"one undone", func(g *Guards) { g.NewUndone = 1 }, Kept, "kept"},
		{"two undone", func(g *Guards) { g.NewUndone = 2 }, Dropped, "undone"},
		{"two undone, one old", func(g *Guards) { g.NewUndone, g.OldUndone = 2, 1 }, Kept, "kept"},
		{"asked 19% up", func(g *Guards) { g.NewAsked = 1.19 }, Kept, "kept"},
		{"asked 20% up", func(g *Guards) { g.NewAsked = 1.2 }, Dropped, "asked_up"},
		{"asked from none", func(g *Guards) { g.OldAsked, g.NewAsked = 0, 0.1 }, Dropped, "asked_up"},
		{"tokens 19% up", func(g *Guards) { g.NewTokens = 119 }, Kept, "kept"},
		{"tokens 20% up", func(g *Guards) { g.NewTokens = 120 }, Dropped, "tokens_up"},
		{"tokens not known", func(g *Guards) { g.TokensKnown, g.NewTokens = false, 1e9 }, Kept, "kept"},
	}
	for _, c := range cases {
		g := base()
		c.mod(&g)
		for name, got := range map[string]func() (Verdict, Why){
			"days":   func() (Verdict, Why) { return DecideDays(days7, true, g) },
			"shares": func() (Verdict, Why) { return DecideShares(shares, g) },
		} {
			v, w := got()
			if v != c.want || w.Code != c.code {
				t.Errorf("%s/%s: got %s %q, want %s %q", c.name, name, v, w.Code, c.want, c.code)
			}
		}
	}
	if _, w := DecideDays(days7, true, Guards{}); w.TokensKnown {
		t.Fatal("tokens known must be false when not reported")
	}
}

// Two breaks stop the trial whatever else, even before the days are in.
func TestStoppedBeatsWaiting(t *testing.T) {
	t.Parallel()
	g := Guards{NewBreaks: 2}
	if v, _ := DecideDays(nil, true, g); v != Stopped {
		t.Fatal(v)
	}
	if v, _ := DecideShares(Shares{}, g); v != Stopped {
		t.Fatal(v)
	}
}

func TestNoRealEffectIsRarelyKept(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(1, 2))
	keptDays, keptShares := 0, 0
	for i := 0; i < 2000; i++ {
		d := make([]Day, 7)
		for j := range d {
			d[j] = Day{New: 50 + r.Float64()*100, Old: 50 + r.Float64()*100, HasNew: true, HasOld: true}
		}
		if v, _ := DecideDays(d, true, Guards{}); v == Kept {
			keptDays++
		}
		s := Shares{NewTasks: 230, OldTasks: 230}
		for j := 0; j < 230; j++ {
			if r.Float64() < 0.31 {
				s.NewHits++
			}
			if r.Float64() < 0.31 {
				s.OldHits++
			}
		}
		if v, _ := DecideShares(s, Guards{}); v == Kept {
			keptShares++
		}
	}
	if keptDays > 100 || keptShares > 100 {
		t.Fatalf("kept with no effect: days %d, shares %d of 2000", keptDays, keptShares)
	}
}

func TestRealEffectIsUsuallyKept(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(3, 4))
	kept := 0
	for i := 0; i < 2000; i++ {
		s := Shares{NewTasks: 230, OldTasks: 230}
		for j := 0; j < 230; j++ {
			if r.Float64() < 0.25 {
				s.NewHits++
			}
			if r.Float64() < 0.37 {
				s.OldHits++
			}
		}
		if v, _ := DecideShares(s, Guards{}); v == Kept {
			kept++
		}
	}
	if kept < 1400 {
		t.Fatalf("37%% against 25%%: kept %d of 2000, want at least 1400", kept)
	}
}
