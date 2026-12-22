package domain

import (
	"fmt"
	"time"

	"zenvosoft.com/batch-sequencing-planner/internal/platform/fault"
	"zenvosoft.com/batch-sequencing-planner/internal/platform/store"
)

func notFuture(field string, t time.Time) error {
	if t.IsZero() {
		return fault.Invalid(field, "Enter the time.")
	}
	if t.After(now().Add(time.Minute)) {
		return fault.Invalid(field, "%s is in the future.", clock(t))
	}
	return nil
}

// lastEnd is when the last run or cleaning on a line ended.
func (s *Service) lastEnd(tx *store.Tx, line int64) time.Time {
	var t time.Time
	for _, o := range s.orders.List(tx, func(o Order) bool { return o.LineID == line && o.State == StateDone }) {
		if o.EndedAt.After(t) {
			t = o.EndedAt
		}
	}
	for _, c := range s.cleanings.List(tx, func(c Cleaning) bool { return c.LineID == line }) {
		if c.End.After(t) {
			t = c.End
		}
	}
	return t
}

// AddCleaning notes a cleaning that was done.
func (s *Service) AddCleaning(actor string, c Cleaning) error {
	return s.db.Update(func(tx *store.Tx) error {
		l, err := s.lines.Get(tx, c.LineID)
		if err != nil {
			return err
		}
		if l.Running != 0 {
			return fault.Invalid("", "A run is on %s. Finish it before you clean.", l.Code)
		}
		x, err := s.levels.Get(tx, c.LevelID)
		if err != nil || !x.Active {
			return fault.Invalid("level_id", "Choose an active cleaning.")
		}
		if err := notFuture("end", c.End); err != nil {
			return err
		}
		if !c.End.After(c.Start) {
			return fault.Invalid("end", "The end must be after the start.")
		}
		if c.End.Sub(c.Start) > 72*time.Hour {
			return fault.Invalid("start", "A cleaning of more than 72 hours is not possible.")
		}
		if last := s.lastEnd(tx, l.ID); c.Start.Before(last.Truncate(time.Minute)) {
			return fault.Invalid("start", "The last run or cleaning on %s ended at %s.", l.Code, clock(last))
		}
		c.Standard, c.Cost, c.After, c.By = x.Minutes*l.Factor/100, x.Cost, l.Runs, actor
		if x.Verify {
			c.Check = CheckOpen
		}
		if err := s.cleanings.Insert(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "cleaned", "line", l.ID, fmt.Sprintf("%s, %s, planned %s", x.Label(), Span(c.Minutes()), Span(c.Standard)))
	})
}

// CheckCleaning releases a line or sends the cleaning back. The person who
// cleaned cannot do it.
func (s *Service) CheckCleaning(actor string, id int64, passed bool, remark string) (int64, error) {
	var line int64
	err := s.db.Update(func(tx *store.Tx) error {
		c, err := s.cleanings.Get(tx, id)
		if err != nil {
			return err
		}
		line = c.LineID
		if c.Check != CheckOpen {
			return fault.Invalid("", "This cleaning does not wait for a release.")
		}
		if c.By == actor {
			return fault.Invalid("", "You did this cleaning. Another person must release it.")
		}
		if !passed && remark == "" {
			return fault.Invalid("remark", "Write down what was found.")
		}
		c.Check, c.CheckBy, c.CheckAt, c.CheckFor = CheckPassed, actor, now(), remark
		action := "released cleaning"
		if !passed {
			c.Check, action = CheckFailed, "refused cleaning"
		}
		if err := s.cleanings.Update(tx, &c); err != nil {
			return err
		}
		x, err := s.levels.Get(tx, c.LevelID)
		if err != nil {
			return err
		}
		return s.log.Add(tx, actor, action, "line", line, x.Label()+" of "+clock(c.End)+". "+remark)
	})
	return line, err
}

// Start begins the first run of a line. It needs the cleaning that the
// change asks for, released where a second person is required.
func (s *Service) Start(actor string, id int64, at time.Time) (int64, error) {
	var line int64
	err := s.db.Update(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, id)
		if err != nil {
			return err
		}
		if o.State != StatePlanned {
			return fault.Invalid("", "Order %s is %s, not planned.", o.Number, o.State)
		}
		line = o.LineID
		l, err := s.lines.Get(tx, line)
		if err != nil {
			return err
		}
		if l.Running != 0 {
			return fault.Invalid("", "Another run is still on %s.", l.Code)
		}
		if o.Position != 1 {
			return fault.Invalid("", "Order %s is at place %d. Change the order of the runs first.", o.Number, o.Position)
		}
		if err := notFuture("at", at); err != nil {
			return err
		}
		if last := s.lastEnd(tx, line); at.Before(last.Truncate(time.Minute)) {
			return fault.Invalid("at", "The last run or cleaning on %s ended at %s.", l.Code, clock(last))
		}
		m, err := s.model(tx)
		if err != nil {
			return err
		}
		p, err := s.problem(tx, m, l)
		if err != nil {
			return err
		}
		jobs, err := s.jobs(tx, line, []Order{o})
		if err != nil {
			return err
		}
		var step Step
		p.next(p.first(), jobs[0], &step)
		if step.Need.Forbidden {
			return fault.Invalid("", "%s must not run directly after %s. %s", m.Products[o.ProductID].Code, m.Products[l.LastProduct].Code, step.Need.Why)
		}
		if step.Need.Level != nil {
			if err := s.cleanEnough(tx, m, l, step.Need); err != nil {
				return err
			}
		}
		o.Before = LineState{l.LastProduct, l.Since}
		if x := m.level(l.LimitLevel); x != nil && p.Cleaned >= x.Rank {
			l.Since = 0
		}
		o.State, o.StartedAt, o.Position, o.Frozen = StateRunning, at, 0, false
		l.LastProduct, l.Running, l.Runs = o.ProductID, o.ID, l.Runs+1
		if err := s.orders.Update(tx, &o); err != nil {
			return err
		}
		if err := s.lines.Update(tx, &l); err != nil {
			return err
		}
		if err := s.renumber(tx, line); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "started", "order", id, "on "+l.Label()+" at "+clock(at))
	})
	return line, err
}

func (s *Service) cleanEnough(tx *store.Tx, m *Model, l Line, n Need) error {
	waits := false
	for _, c := range s.cleanings.List(tx, func(c Cleaning) bool { return c.LineID == l.ID && c.After == l.Runs && c.Check != CheckFailed }) {
		if m.Levels[c.LevelID].Rank < n.Level.Rank {
			continue
		}
		if c.Check != CheckOpen {
			return nil
		}
		waits = true
	}
	if waits {
		return fault.Invalid("", "The cleaning of %s waits for the release by a second person.", l.Code)
	}
	return fault.Invalid("", "%s needs the cleaning %s first. %s.", l.Code, n.Level.Label(), n.Why)
}

// TakeBack undoes a start that was a mistake.
func (s *Service) TakeBack(actor string, id int64, reason string) error {
	return s.db.Update(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, id)
		if err != nil {
			return err
		}
		if o.State != StateRunning {
			return fault.Invalid("", "Order %s is not running.", o.Number)
		}
		l, err := s.lines.Get(tx, o.LineID)
		if err != nil {
			return err
		}
		l.LastProduct, l.Since, l.Running, l.Runs = o.Before.LastProduct, o.Before.Since, 0, l.Runs-1
		if err := s.lines.Update(tx, &l); err != nil {
			return err
		}
		o.State, o.StartedAt, o.Position = StatePlanned, time.Time{}, 0 // before place 1
		if err := s.orders.Update(tx, &o); err != nil {
			return err
		}
		if err := s.renumber(tx, l.ID); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "took the start back", "order", id, reason)
	})
}

// Finish ends the run on a line.
func (s *Service) Finish(actor string, id int64, at time.Time, made float64) (int64, error) {
	var line int64
	err := s.db.Update(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, id)
		if err != nil {
			return err
		}
		if o.State != StateRunning {
			return fault.Invalid("", "Order %s is not running.", o.Number)
		}
		if err := notFuture("at", at); err != nil {
			return err
		}
		if !at.After(o.StartedAt) {
			return fault.Invalid("at", "The run started at %s. The end must be after that.", clock(o.StartedAt))
		}
		line = o.LineID
		l, err := s.lines.Get(tx, line)
		if err != nil {
			return err
		}
		minutes := s.worked(tx, l, o.StartedAt, at)
		l.Running = 0
		l.Since += minutes
		o.State, o.EndedAt, o.Made = StateDone, at, made
		if err := s.lines.Update(tx, &l); err != nil {
			return err
		}
		if err := s.orders.Update(tx, &o); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "finished", "order", id, fmt.Sprintf("%s made of %s in %s", num(made), num(o.Qty), Span(minutes)))
	})
	return line, err
}

// SetState corrects what the application knows about a line, for example at
// the first use.
func (s *Service) SetState(actor string, line, product int64, hours float64, reason string) error {
	return s.db.Update(func(tx *store.Tx) error {
		l, err := s.lines.Get(tx, line)
		if err != nil {
			return err
		}
		if l.Running != 0 {
			return fault.Invalid("", "A run is on %s.", l.Code)
		}
		name := "not known"
		if product != 0 {
			p, err := s.products.Get(tx, product)
			if err != nil {
				return fault.Invalid("product_id", "Choose a product.")
			}
			name = p.Label()
		}
		// A new count of runs makes sure that older cleanings do not count.
		l.LastProduct, l.Since, l.Runs = product, hours*60, l.Runs+1
		if err := s.lines.Update(tx, &l); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "set state", "line", line, fmt.Sprintf("last product %s, %s h since the limit cleaning. %s", name, num(hours), reason))
	})
}

// CleaningRow is a cleaning with names.
type CleaningRow struct {
	Cleaning
	Level Level
	Line  Line
}

func (s *Service) cleaningRows(tx *store.Tx, m *Model, keep func(Cleaning) bool) ([]CleaningRow, error) {
	var out []CleaningRow
	for _, c := range s.cleanings.List(tx, keep) {
		l, err := s.lines.Get(tx, c.LineID)
		if err != nil {
			return nil, err
		}
		out = append(out, CleaningRow{c, m.Levels[c.LevelID], l})
	}
	sortBy(out, func(a, b CleaningRow) bool { return a.End.After(b.End) })
	return out, nil
}

// Board is the start page.
type Board struct {
	Rules    Rules
	Lines    []LineView
	Waiting  []OrderRow
	Checks   []CleaningRow
	LateRuns int
	Clean    float64
	Gain     float64 // cleaning minutes that better orders would save without more delay
}

// Board collects the state of all lines.
func (s *Service) Board() (Board, error) {
	var b Board
	err := s.db.View(func(tx *store.Tx) error {
		m, err := s.model(tx)
		if err != nil {
			return err
		}
		b.Rules = m.Rules
		lines := s.lines.List(tx, func(l Line) bool { return l.Active })
		sortBy(lines, func(a, b Line) bool { return a.Code < b.Code })
		for _, l := range lines {
			v, p, jobs, err := s.lineView(tx, m, l)
			if err != nil {
				return err
			}
			if len(jobs) > 1 && len(jobs) <= 15 { // a longer search belongs on the page of the line
				order, _ := p.Best(jobs)
				if best := p.Run(order); best.Score < v.Plan.Score-0.5 && best.Clean < v.Plan.Clean && best.Late <= v.Plan.Late+0.5 {
					v.Potential = v.Plan.Clean - best.Clean
				}
			}
			b.LateRuns += v.Plan.LateRuns
			b.Clean += v.Plan.Clean
			b.Gain += v.Potential
			b.Lines = append(b.Lines, v)
		}
		if b.Waiting, err = s.orderRows(tx, m, func(o Order) bool { return o.State == StateWaiting }); err != nil {
			return err
		}
		b.Checks, err = s.cleaningRows(tx, m, func(c Cleaning) bool { return c.Check == CheckOpen })
		return err
	})
	return b, err
}

// LevelRow sums up one kind of cleaning on one line.
type LevelRow struct {
	Line     Line
	Level    Level
	Count    int
	Failed   int
	Planned  float64
	Actual   float64
	Cost     float64
	Mean     float64 // actual minutes of one cleaning
	Standard float64 // planned minutes of one cleaning
	Advice   string
}

// LineRow sums up one line.
type LineRow struct {
	Line    Line
	Runs    int
	RunTime float64
	Clean   float64
	Late    int
}

// Share is the cleaning in percent of cleaning and running time.
func (r LineRow) Share() float64 { return 100 * ratio(r.Clean, r.Clean+r.RunTime) }

// SavingRow is a change of the order of runs.
type SavingRow struct {
	Saving
	Line Line
}

// Less is the cleaning time that the change was expected to save.
func (r SavingRow) Less() float64 { return r.CleanBefore - r.CleanAfter }

// Report is the cleaning report.
type Report struct {
	Levels    []LevelRow
	ByLine    []LineRow
	Savings   []SavingRow
	Saved     float64
	Cleanings []CleaningRow
}

// Report sums up cleanings and runs that ended in a period. To is excluded.
func (s *Service) Report(line int64, from, to time.Time) (Report, error) {
	var r Report
	in := func(id int64, t time.Time) bool {
		return (line == 0 || id == line) && !t.Before(from) && (to.IsZero() || t.Before(to))
	}
	err := s.db.View(func(tx *store.Tx) error {
		m, err := s.model(tx)
		if err != nil {
			return err
		}
		if r.Cleanings, err = s.cleaningRows(tx, m, func(c Cleaning) bool { return in(c.LineID, c.End) }); err != nil {
			return err
		}
		levels := map[[2]int64]*LevelRow{}
		lines := map[int64]*LineRow{}
		of := func(l Line) *LineRow {
			if lines[l.ID] == nil {
				lines[l.ID] = &LineRow{Line: l}
			}
			return lines[l.ID]
		}
		for _, c := range r.Cleanings {
			k := [2]int64{c.LineID, c.LevelID}
			x := levels[k]
			if x == nil {
				x = &LevelRow{Line: c.Line, Level: c.Level}
				levels[k] = x
			}
			x.Count++
			if c.Check == CheckFailed {
				x.Failed++
			}
			x.Planned += c.Standard
			x.Actual += c.Minutes()
			x.Cost += c.Cost
			of(c.Line).Clean += c.Minutes()
		}
		rows, err := s.orderRows(tx, m, func(o Order) bool { return o.State == StateDone && in(o.LineID, o.EndedAt) })
		if err != nil {
			return err
		}
		for _, o := range rows {
			x := of(o.Line)
			x.Runs++
			x.RunTime += s.worked(tx, o.Line, o.StartedAt, o.EndedAt)
			if o.EndedAt.After(o.Due) {
				x.Late++
			}
		}
		for _, x := range levels {
			x.Mean, x.Standard = x.Actual/float64(x.Count), x.Level.Minutes*x.Line.Factor/100
			// Five cleanings are the least that say something about the standard.
			if d := x.Mean - x.Standard; x.Count >= 5 && (d > 0.15*x.Standard || -d > 0.15*x.Standard) {
				x.Advice = fmt.Sprintf("Takes %s. Check the planned %s.", Span(x.Mean), Span(x.Standard))
			}
			r.Levels = append(r.Levels, *x)
		}
		sortBy(r.Levels, func(a, b LevelRow) bool {
			return a.Line.Code < b.Line.Code || a.Line.Code == b.Line.Code && a.Level.Rank < b.Level.Rank
		})
		for _, x := range lines {
			r.ByLine = append(r.ByLine, *x)
		}
		sortBy(r.ByLine, func(a, b LineRow) bool { return a.Line.Code < b.Line.Code })
		for _, x := range s.savings.List(tx, func(x Saving) bool { return in(x.LineID, x.CreatedAt) }) {
			l, err := s.lines.Get(tx, x.LineID)
			if err != nil {
				return err
			}
			r.Savings = append(r.Savings, SavingRow{x, l})
			r.Saved += x.CleanBefore - x.CleanAfter
		}
		sortBy(r.Savings, func(a, b SavingRow) bool { return a.CreatedAt.After(b.CreatedAt) })
		return nil
	})
	return r, err
}
