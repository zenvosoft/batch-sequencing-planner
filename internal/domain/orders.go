package domain

import (
	"encoding/csv"
	"fmt"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/batch-sequencing-planner/internal/platform/audit"
	"zenvosoft.com/batch-sequencing-planner/internal/platform/fault"
	"zenvosoft.com/batch-sequencing-planner/internal/platform/store"
)

// SaveOrder adds an order when its ID is zero and changes it otherwise.
func (s *Service) SaveOrder(actor string, n Order) (int64, error) {
	err := s.db.Update(func(tx *store.Tx) error { return s.saveOrder(tx, actor, &n) })
	return n.ID, err
}

func (s *Service) saveOrder(tx *store.Tx, actor string, n *Order) error {
	if _, dup := s.orders.First(tx, func(o Order) bool { return o.ID != n.ID && same(o.Number, n.Number) }); dup {
		return fault.Invalid("number", "Order %s already exists.", n.Number)
	}
	p, err := s.products.Get(tx, n.ProductID)
	if err != nil || !p.Active {
		return fault.Invalid("product_id", "Choose an active product.")
	}
	if n.Qty <= 0 {
		return fault.Invalid("qty", "Enter the quantity.")
	}
	if n.Due.IsZero() {
		return fault.Invalid("due", "Enter the due time.")
	}
	if !n.Ready.IsZero() && !n.Ready.Before(n.Due) {
		return fault.Invalid("ready", "The earliest start must be before the due time.")
	}
	if n.Due.After(now().AddDate(0, 0, Horizon-30)) {
		return fault.Invalid("due", "Orders can be planned %d days ahead.", Horizon-30)
	}
	text := fmt.Sprintf("%s, %s %s %s, due %s", n.Number, num(n.Qty), p.Unit, p.Label(), clock(n.Due))
	if n.ID == 0 {
		n.State = StateWaiting
		if err := s.orders.Insert(tx, n); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "created", "order", n.ID, text)
	}
	old, err := s.orders.Get(tx, n.ID)
	if err != nil {
		return err
	}
	if old.State != StateWaiting && old.State != StatePlanned {
		return fault.Invalid("", "Order %s is %s and cannot be changed.", old.Number, old.State)
	}
	if old.Frozen {
		return fault.Invalid("", "Order %s is frozen in the plan. Release it there first.", old.Number)
	}
	if old.LineID != 0 && old.ProductID != n.ProductID {
		if _, err := s.rate(tx, old.LineID, n.ProductID); err != nil {
			return err
		}
	}
	old.Number, old.ProductID, old.Qty, old.Due, old.Ready, old.Note = n.Number, n.ProductID, n.Qty, n.Due, n.Ready, n.Note
	*n = old
	if err := s.orders.Update(tx, n); err != nil {
		return err
	}
	return s.log.Add(tx, actor, "changed", "order", n.ID, text)
}

func (s *Service) rate(tx *store.Tx, line, product int64) (float64, error) {
	if r, ok := s.rates.First(tx, func(r Rate) bool { return r.LineID == line && r.ProductID == product }); ok {
		return r.PerHour, nil
	}
	l, err := s.lines.Get(tx, line)
	if err != nil {
		return 0, fault.Invalid("line_id", "Choose a line.")
	}
	p, err := s.products.Get(tx, product)
	if err != nil {
		return 0, err
	}
	return 0, fault.Invalid("line_id", "%s cannot run on %s. No speed is entered for it.", p.Code, l.Code)
}

// CancelOrder takes an order out of all plans.
func (s *Service) CancelOrder(actor string, id int64, reason string) error {
	return s.db.Update(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, id)
		if err != nil {
			return err
		}
		if o.State != StateWaiting && o.State != StatePlanned {
			return fault.Invalid("", "Order %s is %s. It cannot be cancelled.", o.Number, o.State)
		}
		line := o.LineID
		o.State, o.Why, o.LineID, o.Position, o.Frozen = StateCancelled, reason, 0, 0, false
		if err := s.orders.Update(tx, &o); err != nil {
			return err
		}
		if err := s.renumber(tx, line); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "cancelled", "order", id, reason)
	})
}

func (s *Service) sequence(tx *store.Tx, line int64) []Order {
	out := s.orders.List(tx, func(o Order) bool { return o.LineID == line && o.State == StatePlanned })
	sortBy(out, func(a, b Order) bool { return a.Position < b.Position })
	return out
}

func (s *Service) renumber(tx *store.Tx, line int64) error {
	if line == 0 {
		return nil
	}
	return s.place(tx, line, s.sequence(tx, line))
}

// place writes a new sequence.
func (s *Service) place(tx *store.Tx, line int64, orders []Order) error {
	for i, o := range orders {
		if o.LineID == line && o.State == StatePlanned && o.Position == i+1 {
			continue
		}
		o.LineID, o.State, o.Position = line, StatePlanned, i+1
		if err := s.orders.Update(tx, &o); err != nil {
			return err
		}
	}
	return nil
}

// problem describes a line as it is now: what ran last, what was cleaned
// since then and when the next job can begin.
func (s *Service) problem(tx *store.Tx, m *Model, l Line) (*Problem, error) {
	start := now()
	p := &Problem{Model: m, Line: l, Start: start, Last: l.LastProduct, Cleaned: -1, Since: l.Since, Weight: m.Rules.LateWeight}
	p.Calendar = NewCalendar(l, s.closures.List(tx, func(c Closure) bool { return c.LineID == l.ID && c.To.After(start) }), start)
	if l.Running == 0 {
		for _, c := range s.cleanings.List(tx, func(c Cleaning) bool { return c.LineID == l.ID && c.After == l.Runs && c.Check != CheckFailed }) {
			p.Cleaned = max(p.Cleaned, m.Levels[c.LevelID].Rank)
		}
		return p, nil
	}
	end, minutes, err := s.expectedEnd(tx, l)
	if err != nil {
		return nil, err
	}
	p.Since += minutes
	if end.After(start) {
		p.Start = end
	}
	return p, nil
}

// expectedEnd is when the run on the line should be finished.
func (s *Service) expectedEnd(tx *store.Tx, l Line) (time.Time, float64, error) {
	o, err := s.orders.Get(tx, l.Running)
	if err != nil {
		return time.Time{}, 0, err
	}
	perHour, err := s.rate(tx, l.ID, o.ProductID)
	if err != nil {
		return time.Time{}, 0, err
	}
	minutes := o.Qty / perHour * 60
	cal := NewCalendar(l, s.closures.List(tx, func(c Closure) bool { return c.LineID == l.ID }), o.StartedAt)
	_, end, ok := cal.Work(o.StartedAt, time.Duration(minutes*float64(time.Minute)))
	if !ok {
		end = o.StartedAt
	}
	return end, minutes, nil
}

func (s *Service) jobs(tx *store.Tx, line int64, orders []Order) ([]Job, error) {
	var out []Job
	for _, o := range orders {
		perHour, err := s.rate(tx, line, o.ProductID)
		if err != nil {
			return nil, err
		}
		out = append(out, Job{o, o.Qty / perHour * 60})
	}
	return out, nil
}

// Assign puts an order on a line, at the place where it adds least to the
// score. Without a line it looks at every line that can make the product.
func (s *Service) Assign(actor string, id, line int64) (int64, error) {
	err := s.db.Update(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, id)
		if err != nil {
			return err
		}
		line, err = s.assign(tx, actor, o, line)
		return err
	})
	return line, err
}

func (s *Service) assign(tx *store.Tx, actor string, o Order, line int64) (int64, error) {
	if o.State != StateWaiting && o.State != StatePlanned {
		return 0, fault.Invalid("", "Order %s is %s.", o.Number, o.State)
	}
	if o.Frozen {
		return 0, fault.Invalid("", "Order %s is frozen in the plan. Release it there first.", o.Number)
	}
	m, err := s.model(tx)
	if err != nil {
		return 0, err
	}
	old := o.LineID
	var pick Line
	var place []Order
	low := 0.0
	for _, r := range s.rates.List(tx, func(r Rate) bool { return r.ProductID == o.ProductID && (line == 0 || r.LineID == line) }) {
		l, err := s.lines.Get(tx, r.LineID)
		if err != nil {
			return 0, err
		}
		if !l.Active {
			continue
		}
		p, err := s.problem(tx, m, l)
		if err != nil {
			return 0, err
		}
		var rest []Order
		for _, x := range s.sequence(tx, l.ID) {
			if x.ID != o.ID {
				rest = append(rest, x)
			}
		}
		jobs, err := s.jobs(tx, l.ID, rest)
		if err != nil {
			return 0, err
		}
		before := p.Run(jobs).Score
		for i := 0; i <= len(rest); i++ {
			if i < len(rest) && rest[i].Frozen {
				continue
			}
			try := append(append(append([]Job(nil), jobs[:i]...), Job{o, o.Qty / r.PerHour * 60}), jobs[i:]...)
			run := p.Run(try)
			if run.Beyond {
				continue
			}
			// A small part for the end keeps equal lines equally busy.
			cost := run.Score - before + run.End.Sub(p.Start).Hours()/1000
			if pick.ID == 0 || cost < low-1e-9 || pick.ID == l.ID && cost < low+1e-9 { // equal places: the later one
				pick, low = l, cost
				place = append(append(append([]Order(nil), rest[:i]...), o), rest[i:]...)
			}
		}
	}
	if pick.ID == 0 {
		if line != 0 {
			_, err := s.rate(tx, line, o.ProductID)
			if err != nil {
				return 0, err
			}
		}
		return 0, fault.Invalid("line_id", "No active line can make order %s within %d days. Check the speeds of the product and the working time of the lines.", o.Number, Horizon)
	}
	if err := s.place(tx, pick.ID, place); err != nil {
		return 0, err
	}
	if old != 0 && old != pick.ID {
		if err := s.renumber(tx, old); err != nil {
			return 0, err
		}
	}
	return pick.ID, s.log.Add(tx, actor, "planned", "order", o.ID, "on "+pick.Label())
}

// AssignAll plans every waiting order, the earliest due time first.
func (s *Service) AssignAll(actor string) (int, error) {
	n := 0
	err := s.db.Update(func(tx *store.Tx) error {
		waiting := s.orders.List(tx, func(o Order) bool { return o.State == StateWaiting })
		sortBy(waiting, func(a, b Order) bool { return a.Due.Before(b.Due) })
		if len(waiting) > 200 {
			waiting = waiting[:200]
		}
		for _, o := range waiting {
			if _, err := s.assign(tx, actor, o, 0); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}

// Unassign takes an order off its line.
func (s *Service) Unassign(actor string, id int64) (int64, error) {
	var line int64
	err := s.db.Update(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, id)
		if err != nil {
			return err
		}
		if o.State != StatePlanned {
			return fault.Invalid("", "Order %s is not planned.", o.Number)
		}
		if o.Frozen {
			return fault.Invalid("", "Order %s is frozen in the plan. Release it first.", o.Number)
		}
		line = o.LineID
		o.State, o.LineID, o.Position = StateWaiting, 0, 0
		if err := s.orders.Update(tx, &o); err != nil {
			return err
		}
		if err := s.renumber(tx, line); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "took off the line", "order", id, "")
	})
	return line, err
}

// Move shifts an order by one place.
func (s *Service) Move(actor string, id int64, down bool) (int64, error) {
	var line int64
	err := s.db.Update(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, id)
		if err != nil {
			return err
		}
		if o.State != StatePlanned {
			return fault.Invalid("", "Order %s is not planned.", o.Number)
		}
		line = o.LineID
		seq := s.sequence(tx, line)
		i := o.Position - 1
		k := i - 1
		if down {
			k = i + 1
		}
		if k < 0 || k >= len(seq) {
			return fault.Invalid("", "Order %s is already at the end of the list.", o.Number)
		}
		if seq[i].Frozen || seq[k].Frozen {
			return fault.Invalid("", "Frozen orders keep their place.")
		}
		seq[i], seq[k] = seq[k], seq[i]
		if err := s.place(tx, line, seq); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "moved", "order", id, fmt.Sprintf("to place %d", k+1))
	})
	return line, err
}

// Freeze fixes all orders up to a place. 0 releases everything.
func (s *Service) Freeze(actor string, line int64, upTo int) error {
	return s.db.Update(func(tx *store.Tx) error {
		l, err := s.lines.Get(tx, line)
		if err != nil {
			return err
		}
		seq := s.sequence(tx, line)
		if upTo < 0 || upTo > len(seq) {
			return fault.Invalid("", "There are %d orders on this line.", len(seq))
		}
		for i, o := range seq {
			if o.Frozen == (i < upTo) {
				continue
			}
			o.Frozen = i < upTo
			if err := s.orders.Update(tx, &o); err != nil {
				return err
			}
		}
		return s.log.Add(tx, actor, "froze", "line", l.ID, fmt.Sprintf("the first %d orders", upTo))
	})
}

// LineView is the plan of one line.
type LineView struct {
	Line      Line
	Plan      Plan
	Last      Product
	Running   *OrderRow
	RunEnd    time.Time
	Cleaned   []CleaningRow // since the last run
	Recent    []CleaningRow
	Closures  []Closure
	Limit     *Level
	Since     float64
	Frozen    int
	Products  map[int64]Product
	Rules     Rules
	History   []audit.Entry
	Potential float64 // cleaning minutes that the best order would save
}

// Product finds a product for a step.
func (v LineView) Product(id int64) Product { return v.Products[id] }

func (s *Service) lineView(tx *store.Tx, m *Model, l Line) (LineView, *Problem, []Job, error) {
	v := LineView{Line: l, Last: m.Products[l.LastProduct], Products: m.Products, Rules: m.Rules, Limit: m.level(l.LimitLevel)}
	p, err := s.problem(tx, m, l)
	if err != nil {
		return v, nil, nil, err
	}
	seq := s.sequence(tx, l.ID)
	for _, o := range seq {
		if o.Frozen {
			v.Frozen++
		}
	}
	jobs, err := s.jobs(tx, l.ID, seq)
	if err != nil {
		return v, nil, nil, err
	}
	v.Plan, v.Since = p.Run(jobs), p.Since
	if v.Limit != nil && p.Cleaned >= v.Limit.Rank {
		v.Since = 0
	}
	if l.Running != 0 {
		rows, err := s.orderRows(tx, m, func(o Order) bool { return o.ID == l.Running })
		if err != nil {
			return v, nil, nil, err
		}
		v.Running = &rows[0]
		if v.RunEnd, _, err = s.expectedEnd(tx, l); err != nil {
			return v, nil, nil, err
		}
	}
	return v, p, jobs, nil
}

// LineDetail returns the plan of a line with its state.
func (s *Service) LineDetail(id int64) (LineView, error) {
	var v LineView
	err := s.db.View(func(tx *store.Tx) error {
		m, err := s.model(tx)
		if err != nil {
			return err
		}
		l, err := s.lines.Get(tx, id)
		if err != nil {
			return err
		}
		if v, _, _, err = s.lineView(tx, m, l); err != nil {
			return err
		}
		if v.Recent, err = s.cleaningRows(tx, m, func(c Cleaning) bool { return c.LineID == id }); err != nil {
			return err
		}
		for _, c := range v.Recent {
			if c.After == l.Runs && l.Running == 0 {
				v.Cleaned = append(v.Cleaned, c)
			}
		}
		v.Recent = v.Recent[:min(12, len(v.Recent))]
		v.Closures = s.closures.List(tx, func(c Closure) bool { return c.LineID == id && c.To.After(now()) })
		sortBy(v.Closures, func(a, b Closure) bool { return a.From.Before(b.From) })
		v.History = s.log.For(tx, "line", id)
		return nil
	})
	return v, err
}

// Variant is one possible order of the runs.
type Variant struct {
	Key, Name string
	Exact     bool
	Plan      Plan
	Same      bool // equal to the plan of today
}

// IDs lists the orders of a variant for the form that applies it.
func (v Variant) IDs() string {
	ids := make([]string, 0, len(v.Plan.Steps))
	for _, s := range v.Plan.Steps {
		ids = append(ids, strconv.FormatInt(s.Order.ID, 10))
	}
	return strings.Join(ids, ",")
}

// MaxRuns is the largest sequence that is searched.
const MaxRuns = 60

// Variants compares the plan with other orders of the same runs.
func (s *Service) Variants(line int64, weight float64) (LineView, []Variant, error) {
	var v LineView
	var out []Variant
	err := s.db.View(func(tx *store.Tx) error {
		m, err := s.model(tx)
		if err != nil {
			return err
		}
		l, err := s.lines.Get(tx, line)
		if err != nil {
			return err
		}
		if weight >= 0 {
			m.Rules.LateWeight = weight
		}
		var p *Problem
		var jobs []Job
		if v, p, jobs, err = s.lineView(tx, m, l); err != nil {
			return err
		}
		if len(jobs) < 2 {
			return nil
		}
		if len(jobs) > MaxRuns {
			return fault.Invalid("", "There are %d orders on this line. The search works for up to %d.", len(jobs), MaxRuns)
		}
		add := func(key, name string, exact bool, order []Job) {
			x := Variant{Key: key, Name: name, Exact: exact, Plan: p.Run(order)}
			x.Same = true
			for i := range jobs {
				x.Same = x.Same && jobs[i].Order.ID == order[i].Order.ID
			}
			out = append(out, x)
		}
		best, exact := p.Best(jobs)
		add("best", "Suggested order", exact, best)
		add("now", "Plan of today", false, jobs)
		add("due", "By due time", false, ByDue(jobs))
		p.Weight = 0
		least, exact := p.Best(jobs)
		p.Weight = m.Rules.LateWeight
		add("clean", "Least cleaning, due times ignored", exact, least)
		return nil
	})
	return v, out, err
}

// Apply writes a new order of the runs of a line.
func (s *Service) Apply(actor string, line int64, variant string, ids []int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		m, err := s.model(tx)
		if err != nil {
			return err
		}
		l, err := s.lines.Get(tx, line)
		if err != nil {
			return err
		}
		v, p, jobs, err := s.lineView(tx, m, l)
		if err != nil {
			return err
		}
		byID := map[int64]Job{}
		for _, j := range jobs {
			byID[j.Order.ID] = j
		}
		var order []Job
		for i, id := range ids {
			j, ok := byID[id]
			if !ok || i < v.Frozen && jobs[i].Order.ID != id {
				return fault.Invalid("", "The plan of this line was changed in the meantime. Look for a better order again.")
			}
			delete(byID, id)
			order = append(order, j)
		}
		if len(byID) > 0 {
			return fault.Invalid("", "The plan of this line was changed in the meantime. Look for a better order again.")
		}
		plan := p.Run(order)
		var seq []Order
		for _, j := range order {
			seq = append(seq, j.Order)
		}
		if err := s.place(tx, line, seq); err != nil {
			return err
		}
		x := Saving{LineID: line, Runs: len(order), CleanBefore: v.Plan.Clean, CleanAfter: plan.Clean, LateBefore: v.Plan.Late, LateAfter: plan.Late, By: actor, ChosenVariant: variant}
		if err := s.savings.Insert(tx, &x); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed order", "line", line, fmt.Sprintf("%d runs, cleaning %s before and %s now, delay %s before and %s now", len(order), Span(v.Plan.Clean), Span(plan.Clean), Span(v.Plan.Late), Span(plan.Late)))
	})
}

// OrderRow is an order with names.
type OrderRow struct {
	Order
	Product Product
	Line    Line
}

// Overdue tells whether an open order is past its due time.
func (o OrderRow) Overdue() bool {
	return (o.State == StateWaiting || o.State == StatePlanned || o.State == StateRunning) && o.Due.Before(time.Now())
}

// OrderFilter narrows the list of orders.
type OrderFilter struct {
	State, Search   string
	ProductID, Line int64
	From, To        time.Time // due time, To is excluded
}

// Orders lists orders, the earliest due time first; finished ones last.
func (s *Service) Orders(f OrderFilter) ([]OrderRow, error) {
	var out []OrderRow
	find := strings.ToLower(strings.TrimSpace(f.Search))
	err := s.db.View(func(tx *store.Tx) error {
		m, err := s.model(tx)
		if err != nil {
			return err
		}
		out, err = s.orderRows(tx, m, func(o Order) bool {
			return (f.State == "" || o.State == f.State) && (f.ProductID == 0 || o.ProductID == f.ProductID) && (f.Line == 0 || o.LineID == f.Line) && !o.Due.Before(f.From) && (f.To.IsZero() || o.Due.Before(f.To)) &&
				(find == "" || strings.Contains(strings.ToLower(o.Number+" "+o.Note), find))
		})
		return err
	})
	return out, err
}

func (s *Service) orderRows(tx *store.Tx, m *Model, keep func(Order) bool) ([]OrderRow, error) {
	var out []OrderRow
	for _, o := range s.orders.List(tx, keep) {
		r := OrderRow{Order: o, Product: m.Products[o.ProductID]}
		if o.LineID != 0 {
			var err error
			if r.Line, err = s.lines.Get(tx, o.LineID); err != nil {
				return nil, err
			}
		}
		out = append(out, r)
	}
	open := func(o OrderRow) bool { return o.State != StateDone && o.State != StateCancelled }
	sortBy(out, func(a, b OrderRow) bool {
		if open(a) != open(b) {
			return open(a)
		}
		if open(a) {
			return a.Due.Before(b.Due)
		}
		return a.Due.After(b.Due)
	})
	return out, nil
}

// OrderView is the page of an order.
type OrderView struct {
	OrderRow
	Step    *Step // place in the plan
	Lines   []Line
	History []audit.Entry
}

// OrderDetail returns one order with its place in the plan.
func (s *Service) OrderDetail(id int64) (OrderView, error) {
	var v OrderView
	err := s.db.View(func(tx *store.Tx) error {
		m, err := s.model(tx)
		if err != nil {
			return err
		}
		if _, err := s.orders.Get(tx, id); err != nil {
			return err
		}
		rows, err := s.orderRows(tx, m, func(o Order) bool { return o.ID == id })
		if err != nil {
			return err
		}
		v.OrderRow = rows[0]
		if v.State == StatePlanned {
			l, _, _, err := s.lineView(tx, m, v.Line)
			if err != nil {
				return err
			}
			for _, x := range l.Plan.Steps {
				if x.Order.ID == id {
					v.Step = &x
				}
			}
		}
		for _, r := range s.rates.List(tx, func(r Rate) bool { return r.ProductID == v.ProductID }) {
			l, err := s.lines.Get(tx, r.LineID)
			if err != nil {
				return err
			}
			if l.Active {
				v.Lines = append(v.Lines, l)
			}
		}
		v.History = s.log.For(tx, "order", id)
		return nil
	})
	return v, err
}

// OrderID finds an order by its number.
func (s *Service) OrderID(number string) (int64, error) {
	var id int64
	err := s.db.View(func(tx *store.Tx) error {
		o, ok := s.orders.First(tx, func(o Order) bool { return same(o.Number, number) })
		if !ok {
			return store.ErrNotFound
		}
		id = o.ID
		return nil
	})
	return id, err
}

// Import reads orders from a CSV file, all lines or none.
func (s *Service) Import(actor, text string) (int, error) {
	bad := func(format string, args ...any) error { return fault.Invalid("text", format, args...) }
	text = strings.TrimSpace(strings.NewReplacer("\ufeff", "", "\r\n", "\n", "\r", "\n").Replace(text))
	first, _, _ := strings.Cut(text, "\n")
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord, r.TrimLeadingSpace = -1, true
	if strings.Contains(first, ";") {
		r.Comma = ';'
	}
	all, err := r.ReadAll()
	switch {
	case err != nil:
		return 0, bad("The file is not a readable CSV file: %v.", err)
	case len(all) < 2:
		return 0, bad("The file needs a line with column names and at least one order.")
	case len(all) > 1001:
		return 0, bad("The file has more than 1000 orders.")
	}
	col := map[string]int{}
	for i, h := range all[0] {
		col[strings.ToLower(strings.TrimSpace(h))] = i
	}
	for _, need := range []string{"order", "product", "quantity", "due"} {
		if _, ok := col[need]; !ok {
			return 0, bad("The column %q is missing.", need)
		}
	}
	err = s.db.Update(func(tx *store.Tx) error {
		for i, row := range all[1:] {
			cell := func(name string) string {
				if n, ok := col[name]; ok && n < len(row) {
					return strings.TrimSpace(row[n])
				}
				return ""
			}
			err := s.importOrder(tx, actor, cell)
			if f, ok := fault.As(err); ok {
				return bad("Line %d: %s", i+2, f.Message)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	return len(all) - 1, err
}

func (s *Service) importOrder(tx *store.Tx, actor string, cell func(string) string) error {
	o := Order{Number: cell("order"), Note: cell("note")}
	if o.Number == "" || len([]rune(o.Number)) > 40 || len([]rune(o.Note)) > 200 {
		return fault.Invalid("", "The order number needs 1 to 40 characters and the note at most 200.")
	}
	p, ok := s.products.First(tx, func(p Product) bool { return same(p.Code, cell("product")) })
	if !ok {
		return fault.Invalid("", "There is no product %q.", cell("product"))
	}
	o.ProductID = p.ID
	var err error
	if o.Qty, err = ParseNumber(cell("quantity")); err != nil {
		return err
	}
	if o.Due, err = parseTime(cell("due"), true); err != nil {
		return err
	}
	if v := cell("ready"); v != "" {
		if o.Ready, err = parseTime(v, false); err != nil {
			return err
		}
	}
	return s.saveOrder(tx, actor, &o)
}

// parseTime reads a local time. A day without a time means its end for a due
// time and its start otherwise.
func parseTime(v string, end bool) (time.Time, error) {
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02T15:04", "02.01.2006 15:04", time.RFC3339} {
		if t, err := time.ParseInLocation(layout, v, time.Local); err == nil {
			return t, nil
		}
	}
	for _, layout := range []string{"2006-01-02", "02.01.2006"} {
		if t, err := time.ParseInLocation(layout, v, time.Local); err == nil {
			if end {
				t = time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 0, 0, time.Local)
			}
			return t, nil
		}
	}
	return time.Time{}, fault.Invalid("", "%q is not a time. Write it as 2026-05-31 14:00.", v)
}

// ParseNumber reads a number with a decimal point or comma. Separators for
// thousands are refused, because 1,250 can mean two things.
func ParseNumber(v string) (float64, error) {
	text := strings.TrimSpace(v)
	if at := strings.Index(text, ","); at >= 0 {
		if strings.Contains(text, ".") || strings.Count(text, ",") > 1 || len(text)-at == 4 && !strings.HasPrefix(text, "0") {
			return 0, fault.Invalid("", "%q can be read in two ways. Write numbers without separators for thousands, such as 1250 or 1.25.", v)
		}
		text = strings.Replace(text, ",", ".", 1)
	}
	n, err := strconv.ParseFloat(text, 64)
	if err != nil || strings.ContainsAny(strings.ToLower(text), "xpin_") || n > 1e12 || n < -1e12 {
		return 0, fault.Invalid("", "%q is not a number.", v)
	}
	return n, nil
}
