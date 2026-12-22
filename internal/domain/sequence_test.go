package domain

import (
	"math"
	"math/rand"
	"testing"
	"time"
)

// Monday, 1 June 2026.
func at(day, hour, minute int) time.Time {
	return time.Date(2026, 6, day, hour, minute, 0, 0, time.Local)
}

// bakery has a rinse (10), a wash (30) and an allergen clean (90 minutes).
func bakery() *Model {
	m := &Model{Rules: Rules{Allergen: 3, Group: 2, Lighter: 2, Darker: 1, ShadeStep: 5, Product: 1}, Levels: map[int64]Level{}, Products: map[int64]Product{}, Allergens: map[int64]Allergen{1: {Name: "Nuts"}, 2: {Name: "Milk"}}}
	for i, x := range []float64{10, 30, 90} {
		l := Level{Rank: i + 1, Minutes: x, Active: true}
		l.ID = int64(i + 1)
		m.Levels[l.ID] = l
	}
	add := func(id int64, shade float64, group int64, allergens ...int64) {
		p := Product{Shade: shade, GroupID: group, Allergens: allergens, Active: true}
		p.ID = id
		m.Products[id] = p
	}
	add(1, 10, 1)       // light
	add(2, 50, 1)       // dark
	add(3, 50, 1, 1)    // dark with nuts
	add(4, 10, 2)       // light, other group
	add(5, 52, 1, 1, 2) // nuts and milk
	return m
}

func TestNeed(t *testing.T) {
	m := bakery()
	for _, c := range []struct {
		from, to int64
		rank     int
	}{
		{1, 2, 1},  // darker: rinse
		{2, 1, 2},  // lighter: wash
		{3, 2, 3},  // nuts go: allergen clean
		{2, 3, 1},  // nuts come: only another product
		{3, 5, 1},  // keeps the nuts, shade within the step
		{5, 3, 3},  // milk goes
		{1, 4, 2},  // other group
		{1, 1, -1}, // the same product
		{0, 1, 3},  // nothing known: the most thorough one
	} {
		if got := rank(m.Need(c.from, c.to).Level); got != c.rank {
			t.Errorf("%d to %d: rank %d, want %d (%s)", c.from, c.to, got, c.rank, m.Need(c.from, c.to).Why)
		}
	}
}

func TestExceptions(t *testing.T) {
	m := bakery()
	m.Pairs = []Pair{{FromProduct: 2, ToProduct: 1, Reason: "tested"}, {FromProduct: 3, ToProduct: 2, LevelID: 1}, {FromGroup: 1, ToGroup: 2, Forbidden: true}, {FromProduct: 1, ToGroup: 2, LevelID: 1}}
	if n := m.Need(2, 1); n.Level != nil || n.Forbidden {
		t.Errorf("the exception without cleaning was not used: %+v", n)
	}
	if n := m.Need(3, 2); rank(n.Level) != 3 {
		t.Error("an exception lowered the cleaning for an allergen")
	}
	if !m.Need(2, 4).Forbidden {
		t.Error("the change between the groups is not forbidden")
	}
	if n := m.Need(1, 4); n.Forbidden || rank(n.Level) != 1 {
		t.Error("the exact exception does not win")
	}
}

func TestCalendar(t *testing.T) {
	l := Line{Days: "12345", From: 6 * 60, To: 14 * 60}
	c := NewCalendar(l, []Closure{{From: at(2, 8, 0), To: at(2, 10, 0)}}, at(1, 12, 0))
	for _, x := range []struct {
		from       time.Time
		hours      float64
		start, end time.Time
	}{
		{at(1, 12, 0), 2, at(1, 12, 0), at(1, 14, 0)},
		{at(1, 12, 0), 3, at(1, 12, 0), at(2, 7, 0)},   // over night
		{at(1, 12, 0), 5, at(1, 12, 0), at(2, 11, 0)},  // and over the closure
		{at(1, 15, 0), 1, at(2, 6, 0), at(2, 7, 0)},    // starts next morning
		{at(5, 13, 0), 2, at(5, 13, 0), at(8, 7, 0)},   // over the weekend
		{at(6, 9, 0), 1, at(8, 6, 0), at(8, 7, 0)},     // Saturday
		{at(1, 14, 0), 0.5, at(2, 6, 0), at(2, 6, 30)}, // end of work is not a start
	} {
		s, e, ok := c.Work(x.from, time.Duration(x.hours*float64(time.Hour)))
		if !ok || !s.Equal(x.start) || !e.Equal(x.end) {
			t.Errorf("%v + %v h: got %v to %v", x.from, x.hours, s, e)
		}
	}
	night := NewCalendar(Line{Days: "1", From: 22 * 60, To: 6 * 60}, nil, at(2, 1, 0))
	if s, e, _ := night.Work(at(2, 1, 0), 6*time.Hour); !s.Equal(at(2, 1, 0)) || !e.Equal(at(8, 23, 0)) {
		t.Errorf("night shift: got %v to %v", s, e)
	}
	if _, _, ok := c.Work(at(1, 12, 0), 5000*time.Hour); ok {
		t.Error("a job longer than the calendar was planned")
	}
}

func problem(m *Model) *Problem {
	l := Line{Days: "1234567", From: 0, To: 0, Factor: 100}
	return &Problem{Model: m, Line: l, Calendar: NewCalendar(l, nil, at(1, 6, 0)), Start: at(1, 6, 0), Last: 1, Cleaned: -1, Weight: 60}
}

func job(id, product int64, minutes float64, due time.Time) Job {
	o := Order{ProductID: product, Due: due}
	o.ID = id
	return Job{o, minutes}
}

func TestTimetable(t *testing.T) {
	p := problem(bakery())
	far := at(20, 0, 0)
	r := p.Run([]Job{job(1, 3, 60, far), job(2, 2, 60, at(1, 9, 0)), job(3, 1, 60, far)})
	// rinse 10, run to 7:10, allergen clean to 8:40, run to 9:40, wash 30, run to 11:10
	if r.Clean != 130 || r.Cleanings != 3 || !r.End.Equal(at(1, 11, 10)) {
		t.Errorf("cleaning %v, %d times, end %v", r.Clean, r.Cleanings, r.End)
	}
	if r.LateRuns != 1 || r.Late != 40 || r.Score != 170 {
		t.Errorf("late %d runs, %v min, score %v", r.LateRuns, r.Late, r.Score)
	}
}

func TestReadyAndCleaned(t *testing.T) {
	p := problem(bakery())
	p.Cleaned = 3
	j := job(1, 2, 60, at(20, 0, 0))
	j.Order.Ready = at(1, 10, 0)
	r := p.Run([]Job{j})
	if r.Clean != 0 || !r.Steps[0].Done || !r.Steps[0].Start.Equal(at(1, 10, 0)) {
		t.Errorf("got %+v", r.Steps[0])
	}
}

func TestTimeLimit(t *testing.T) {
	p := problem(bakery())
	p.Line.MaxHours, p.Line.LimitLevel, p.Since = 4, 2, 60
	far := at(20, 0, 0)
	r := p.Run([]Job{job(1, 1, 120, far), job(2, 1, 120, far), job(3, 1, 120, far)})
	// 1 h + 2 h fit into 4 h, the next 2 h do not. After the wash 2 h + 2 h fit.
	if r.Clean != 30 || r.Steps[1].Clean != 30 || r.Steps[2].Clean != 0 {
		t.Errorf("cleanings %v %v %v", r.Steps[0].Clean, r.Steps[1].Clean, r.Steps[2].Clean)
	}
}

func permutations(jobs []Job, k int, visit func([]Job)) {
	if k == len(jobs) {
		visit(jobs)
		return
	}
	for i := k; i < len(jobs); i++ {
		jobs[k], jobs[i] = jobs[i], jobs[k]
		permutations(jobs, k+1, visit)
		jobs[k], jobs[i] = jobs[i], jobs[k]
	}
}

func random(r *rand.Rand, n int) []Job {
	var jobs []Job
	for i := 0; i < n; i++ {
		jobs = append(jobs, job(int64(i+1), int64(r.Intn(5)+1), float64(30+r.Intn(120)), at(1, 8+r.Intn(16), 0)))
	}
	return jobs
}

func TestBestIsProven(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for round := 0; round < 25; round++ {
		p, jobs := problem(bakery()), random(r, 6)
		low := math.Inf(1)
		permutations(append([]Job(nil), jobs...), 0, func(x []Job) { low = min(low, p.Run(x).Score) })
		best, exact := p.Best(jobs)
		if got := p.Run(best).Score; !exact || math.Abs(got-low) > 1e-6 {
			t.Fatalf("round %d: score %v, best possible %v", round, got, low)
		}
	}
}

func TestSearchIsClose(t *testing.T) {
	r := rand.New(rand.NewSource(11))
	hit := 0
	for round := 0; round < 25; round++ {
		p, jobs := problem(bakery()), random(r, 7)
		best, _ := p.Best(jobs)
		low := p.Run(best).Score
		got := p.Run(p.improve(p.first(), jobs)).Score
		if got < low-1e-6 || got > low*1.15+1e-6 {
			t.Errorf("round %d: search found %v, best is %v", round, got, low)
		}
		if got < low+1e-6 {
			hit++
		}
	}
	if hit < 20 {
		t.Errorf("the search found the best order only %d times of 25", hit)
	}
}

func TestSearchKeepsAllRuns(t *testing.T) {
	p, jobs := problem(bakery()), random(rand.New(rand.NewSource(3)), 40)
	jobs[0].Order.Frozen, jobs[1].Order.Frozen = true, true
	begin := time.Now()
	best, exact := p.Best(jobs)
	t.Logf("40 runs in %v", time.Since(begin))
	if exact || len(best) != 40 || best[0].Order.ID != 1 || best[1].Order.ID != 2 {
		t.Fatal("frozen runs moved or runs were lost")
	}
	seen := map[int64]bool{}
	for _, j := range best {
		seen[j.Order.ID] = true
	}
	if len(seen) != 40 || p.Run(best).Score > p.Run(ByDue(jobs)).Score {
		t.Error("runs are double or the result is worse than by due time")
	}
}

func TestForbidden(t *testing.T) {
	m := bakery()
	m.Pairs = []Pair{{FromProduct: 1, ToProduct: 2, Forbidden: true}}
	p := problem(m)
	far := at(20, 0, 0)
	best, _ := p.Best([]Job{job(1, 2, 60, far), job(2, 4, 60, far)})
	if best[0].Order.ID != 2 || p.Run(best).Forbidden != 0 {
		t.Error("the forbidden change was not avoided")
	}
}

func TestSpanAndNumber(t *testing.T) {
	for in, want := range map[float64]string{0: "0 min", 59.6: "1 h", 95: "1 h 35 min", -30: "-30 min", 4320: "3 days", 4500: "3 days 3 h"} {
		if got := Span(in); got != want {
			t.Errorf("%v: %q", in, got)
		}
	}
	if v, err := ParseNumber("12,5"); err != nil || v != 12.5 {
		t.Error(v, err)
	}
	for _, x := range []string{"", "1,250", "nan", "a"} {
		if _, err := ParseNumber(x); err == nil {
			t.Errorf("%q was read", x)
		}
	}
}
