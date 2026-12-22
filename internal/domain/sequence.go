package domain

import (
	"math"
	"math/rand"
	"sort"
	"strings"
	"time"
)

// Model answers which cleaning a change of product needs.
type Model struct {
	Rules     Rules
	Levels    map[int64]Level
	Products  map[int64]Product
	Allergens map[int64]Allergen
	Pairs     []Pair
}

// Need is the cleaning between two products.
type Need struct {
	Level     *Level // nil = none
	Why       string
	Forbidden bool
}

func (m *Model) level(id int64) *Level {
	if l, ok := m.Levels[id]; ok {
		return &l
	}
	return nil
}

// top is the most thorough cleaning. It is used when nothing is known.
func (m *Model) top() *Level {
	var best *Level
	for _, l := range m.Levels {
		if l.Active && (best == nil || l.Rank > best.Rank || l.Rank == best.Rank && l.ID < best.ID) {
			best = &l
		}
	}
	return best
}

func rank(l *Level) int {
	if l == nil {
		return -1
	}
	return l.Rank
}

// Need finds the cleaning for one change. Every rule that applies is
// collected and the most thorough cleaning wins. An exception replaces the
// rules, but it never lowers the cleaning for an allergen.
func (m *Model) Need(from, to int64) Need {
	a, known := m.Products[from]
	b := m.Products[to]
	if !known {
		return Need{Level: m.top(), Why: "The last product on the line is not known"}
	}
	if from == to {
		return Need{Why: "Same product"}
	}
	var allergen Need
	var lost []string
	for _, x := range a.Allergens {
		if !b.Has(x) {
			lost = append(lost, m.Allergens[x].Name)
		}
	}
	if len(lost) > 0 {
		sort.Strings(lost)
		allergen = Need{Level: m.level(m.Rules.Allergen), Why: "Allergen: " + strings.Join(lost, ", ")}
	}
	if p, ok := m.pair(a, b); ok {
		n := Need{Level: m.level(p.LevelID), Why: "Exception: " + p.Reason, Forbidden: p.Forbidden}
		if !n.Forbidden && rank(allergen.Level) > rank(n.Level) {
			return allergen
		}
		return n
	}
	best := Need{Level: m.level(m.Rules.Product), Why: "Other product"}
	try := func(n Need) { // with the same cleaning the more exact reason is shown
		if n.Level != nil && rank(n.Level) >= rank(best.Level) {
			best = n
		}
	}
	if d := b.Shade - a.Shade; d > m.Rules.ShadeStep {
		try(Need{Level: m.level(m.Rules.Darker), Why: "Darker or stronger"})
	} else if -d > m.Rules.ShadeStep {
		try(Need{Level: m.level(m.Rules.Lighter), Why: "Lighter or milder"})
	}
	if a.GroupID != b.GroupID {
		try(Need{Level: m.level(m.Rules.Group), Why: "Other group"})
	}
	try(allergen)
	if best.Level == nil {
		best.Why = "No cleaning needed"
	}
	return best
}

// pair finds the exception for a change. A product is more exact than a
// group. With two equally exact exceptions the stricter one wins.
func (m *Model) pair(a, b Product) (Pair, bool) {
	var best Pair
	score := -1
	side := func(product, group int64, p Product) int {
		switch {
		case product != 0:
			if product == p.ID {
				return 2
			}
			return -100
		case group != 0:
			if group == p.GroupID {
				return 1
			}
			return -100
		}
		return 0
	}
	for _, p := range m.Pairs {
		s := side(p.FromProduct, p.FromGroup, a) + side(p.ToProduct, p.ToGroup, b)
		if s < 0 {
			continue
		}
		stricter := p.Forbidden && !best.Forbidden || p.Forbidden == best.Forbidden && rank(m.level(p.LevelID)) > rank(m.level(best.LevelID))
		if s > score || s == score && stricter {
			best, score = p, s
		}
	}
	return best, score >= 0
}

// Job is one order for the sequence.
type Job struct {
	Order   Order
	Minutes float64
}

// Problem is everything that decides about the sequence of one line.
type Problem struct {
	Model    *Model
	Line     Line
	Calendar Calendar
	Start    time.Time
	Last     int64 // product that ran last
	Cleaned  int   // rank of the cleaning done since then, -1 = none
	Since    float64
	Weight   float64 // minutes of cleaning for one hour of delay

	needs map[[2]int64]Need
}

func (p *Problem) need(from, to int64) Need {
	key := [2]int64{from, to}
	n, ok := p.needs[key]
	if !ok {
		if p.needs == nil {
			p.needs = map[[2]int64]Need{}
		}
		n = p.Model.Need(from, to)
		p.needs[key] = n
	}
	return n
}

// minutes is the planned time of a cleaning on this line.
func (p *Problem) minutes(l *Level) float64 {
	if l == nil {
		return 0
	}
	return l.Minutes * p.Line.Factor / 100
}

// Step is one run in the plan, with the cleaning before it.
type Step struct {
	Job
	Need       Need
	Done       bool // the cleaning before the first run was already done
	Clean      float64
	CleanStart time.Time
	CleanEnd   time.Time
	Start      time.Time
	End        time.Time
	Late       float64 // minutes after the due time
	TooLong    bool    // the run alone is longer than the line may run without cleaning
}

// Plan is the calculated timetable of one line.
type Plan struct {
	Steps     []Step
	Clean     float64 // minutes
	Cleanings int
	Cost      float64
	Late      float64 // minutes, all orders
	LateRuns  int
	Forbidden int
	End       time.Time
	Beyond    bool // the calendar is too short
	Score     float64
}

type position struct {
	at      time.Time
	last    int64
	cleaned int
	since   float64
}

func (p *Problem) first() position { return position{p.Start, p.Last, p.Cleaned, p.Since} }

// next adds one run.
//
//	cleaning = the need of the change, or the limit cleaning when
//	           time run since the last one + this run > the limit
//	delay    = end of the run - due time, not below 0
//	score    = minutes of cleaning + hours of delay x weight
func (p *Problem) next(at position, j Job, detail *Step) (position, float64, bool) {
	n := p.need(at.last, j.Order.ProductID)
	limit := p.Model.level(p.Line.LimitLevel)
	since := at.since
	if limit != nil && at.cleaned >= limit.Rank {
		since = 0
	}
	if p.Line.MaxHours > 0 && limit != nil && since > 0 && since+j.Minutes > p.Line.MaxHours*60+1e-9 && rank(n.Level) < limit.Rank {
		n = Need{Level: limit, Why: "Time limit of the line: " + num(p.Line.MaxHours) + " h", Forbidden: n.Forbidden}
	}
	done := n.Level != nil && at.cleaned >= n.Level.Rank
	clean := 0.0
	if !done {
		clean = p.minutes(n.Level)
	}
	t := at.at
	ok := true
	var cs, ce time.Time
	if clean > 0 {
		cs, ce, ok = p.Calendar.Work(t, time.Duration(clean*float64(time.Minute)))
		t = ce
	}
	if j.Order.Ready.After(t) {
		t = j.Order.Ready
	}
	start, end, ok2 := p.Calendar.Work(t, time.Duration(j.Minutes*float64(time.Minute)))
	late := 0.0
	if end.After(j.Order.Due) {
		late = end.Sub(j.Order.Due).Minutes()
	}
	score := clean + late/60*p.Weight
	if n.Forbidden {
		score += 1e7
	}
	if limit != nil && !done && rank(n.Level) >= limit.Rank {
		since = 0
	}
	if detail != nil {
		*detail = Step{Job: j, Need: n, Done: done, Clean: clean, CleanStart: cs, CleanEnd: ce, Start: start, End: end, Late: late, TooLong: p.Line.MaxHours > 0 && j.Minutes > p.Line.MaxHours*60}
	}
	return position{end, j.Order.ProductID, -1, since + j.Minutes}, score, ok && ok2
}

// Run calculates the timetable for a given order.
func (p *Problem) Run(jobs []Job) Plan {
	var out Plan
	at := p.first()
	out.End = at.at
	for _, j := range jobs {
		var s Step
		next, score, ok := p.next(at, j, &s)
		at = next
		out.Beyond = out.Beyond || !ok
		out.Score += score
		out.Clean += s.Clean
		if s.Clean > 0 {
			out.Cleanings++
			out.Cost += s.Need.Level.Cost
		}
		out.Late += s.Late
		if s.Late > 0 {
			out.LateRuns++
		}
		if s.Need.Forbidden {
			out.Forbidden++
		}
		out.End = s.End
		out.Steps = append(out.Steps, s)
	}
	return out
}

// score is Run without the details.
func (p *Problem) score(at position, jobs []Job, limit float64) float64 {
	total := 0.0
	for _, j := range jobs {
		next, s, ok := p.next(at, j, nil)
		if total += s; !ok {
			total += 1e6
		}
		if total >= limit {
			return math.Inf(1)
		}
		at = next
	}
	return total
}

// ExactUpTo is the largest number of free runs for which every order is
// looked at.
const ExactUpTo = 8

// Best looks for the order with the lowest score. Runs that are frozen keep
// their place at the front. Up to ExactUpTo free runs the result is proven
// to be the best. Above that, several good starting orders are improved by
// moving and swapping runs until nothing helps any more.
func (p *Problem) Best(jobs []Job) (best []Job, exact bool) {
	n := 0
	for n < len(jobs) && jobs[n].Order.Frozen {
		n++
	}
	fixed, free := jobs[:n], append([]Job(nil), jobs[n:]...)
	at := p.first()
	for _, j := range fixed {
		at, _, _ = p.next(at, j, nil)
	}
	if len(free) > ExactUpTo {
		return append(append([]Job(nil), fixed...), p.improve(at, free)...), false
	}
	found := append([]Job(nil), free...)
	top := p.score(at, free, math.Inf(1))
	var try func(at position, k int, sum float64)
	try = func(at position, k int, sum float64) {
		if k == len(free) {
			if sum < top-1e-9 {
				top = sum
				copy(found, free)
			}
			return
		}
		for i := k; i < len(free); i++ {
			free[k], free[i] = free[i], free[k]
			next, s, ok := p.next(at, free[k], nil)
			if !ok {
				s += 1e6
			}
			if sum+s < top-1e-9 { // what follows can only add to the score
				try(next, k+1, sum+s)
			}
			free[k], free[i] = free[i], free[k]
		}
	}
	try(at, 0, 0)
	return append(append([]Job(nil), fixed...), found...), true
}

func (p *Problem) improve(at position, jobs []Job) []Job {
	byDue := append([]Job(nil), jobs...)
	sortBy(byDue, func(a, b Job) bool { return a.Order.Due.Before(b.Order.Due) })
	var best []Job
	top := math.Inf(1)
	for _, start := range [][]Job{jobs, byDue, p.greedy(at, byDue)} {
		cur := append([]Job(nil), start...)
		if s := p.settle(at, cur); s < top-1e-9 {
			best, top = cur, s
		}
	}
	// Shake the best order a little and settle it again, to get out of an
	// order that no single move can improve. The seed is fixed, so the same
	// plan always gives the same suggestion.
	r := rand.New(rand.NewSource(1))
	n := len(jobs)
	for i := 0; i < min(80, max(10, 600/n)); i++ {
		cur := append([]Job(nil), best...)
		for k := 0; k < 3; k++ {
			a, b := r.Intn(n), r.Intn(n)
			cur[a], cur[b] = cur[b], cur[a]
		}
		if s := p.settle(at, cur); s < top-1e-9 {
			best, top = cur, s
		}
	}
	return best
}

// settle moves blocks of up to three runs and swaps pairs until nothing
// lowers the score any more. It changes the order in place.
func (p *Problem) settle(at position, cur []Job) float64 {
	s := p.score(at, cur, math.Inf(1))
	try := make([]Job, len(cur))
	for better, rounds := true, 0; better && rounds < 60; rounds++ {
		better = false
		for size := 1; size <= 3; size++ {
			for i := 0; i+size <= len(cur); i++ {
				for k := 0; k+size <= len(cur); k++ {
					if k == i {
						continue
					}
					move(try, cur, i, size, k)
					if x := p.score(at, try, s-1e-9); x < s-1e-9 {
						copy(cur, try)
						s, better = x, true
					}
				}
			}
		}
		for i := range cur {
			for k := i + 1; k < len(cur); k++ {
				copy(try, cur)
				try[i], try[k] = try[k], try[i]
				if x := p.score(at, try, s-1e-9); x < s-1e-9 {
					copy(cur, try)
					s, better = x, true
				}
			}
		}
	}
	return s
}

// move writes src to dst with a block of runs taken to another place.
func move(dst, src []Job, from, size, to int) {
	rest := dst[:0]
	n := 0
	put := func() { rest = append(rest, src[from:from+size]...) }
	for i, j := range src {
		if i >= from && i < from+size {
			continue
		}
		if n == to {
			put()
		}
		rest = append(rest, j)
		n++
	}
	if n == to {
		put()
	}
}

// greedy always takes the run that is cheapest to do next.
func (p *Problem) greedy(at position, jobs []Job) []Job {
	left := append([]Job(nil), jobs...)
	var out []Job
	for len(left) > 0 {
		pick, low := 0, math.Inf(1)
		for i, j := range left {
			if _, s, _ := p.next(at, j, nil); s < low {
				pick, low = i, s
			}
		}
		at, _, _ = p.next(at, left[pick], nil)
		out = append(out, left[pick])
		left = append(left[:pick], left[pick+1:]...)
	}
	return out
}

// ByDue sorts the free runs by their due time.
func ByDue(jobs []Job) []Job {
	out := append([]Job(nil), jobs...)
	sortBy(out, func(a, b Job) bool {
		if a.Order.Frozen != b.Order.Frozen {
			return a.Order.Frozen
		}
		return !a.Order.Frozen && a.Order.Due.Before(b.Order.Due)
	})
	return out
}

func sortBy[T any](v []T, less func(a, b T) bool) {
	sort.SliceStable(v, func(i, j int) bool { return less(v[i], v[j]) })
}
