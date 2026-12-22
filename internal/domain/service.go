package domain

import (
	"fmt"
	"strings"
	"time"

	"zenvosoft.com/batch-sequencing-planner/internal/platform/audit"
	"zenvosoft.com/batch-sequencing-planner/internal/platform/fault"
	"zenvosoft.com/batch-sequencing-planner/internal/platform/store"
)

// Service is the entry point to all operations.
type Service struct {
	db        *store.DB
	log       *audit.Log
	rules     *store.Table[Rules, *Rules]
	levels    *store.Table[Level, *Level]
	allergens *store.Table[Allergen, *Allergen]
	groups    *store.Table[Group, *Group]
	products  *store.Table[Product, *Product]
	pairs     *store.Table[Pair, *Pair]
	lines     *store.Table[Line, *Line]
	closures  *store.Table[Closure, *Closure]
	rates     *store.Table[Rate, *Rate]
	orders    *store.Table[Order, *Order]
	cleanings *store.Table[Cleaning, *Cleaning]
	savings   *store.Table[Saving, *Saving]
}

// New registers the tables.
func New(db *store.DB, log *audit.Log) *Service {
	return &Service{
		db: db, log: log,
		rules:     store.NewTable[Rules](db, "rules"),
		levels:    store.NewTable[Level](db, "levels"),
		allergens: store.NewTable[Allergen](db, "allergens"),
		groups:    store.NewTable[Group](db, "groups"),
		products:  store.NewTable[Product](db, "products"),
		pairs:     store.NewTable[Pair](db, "pairs"),
		lines:     store.NewTable[Line](db, "lines"),
		closures:  store.NewTable[Closure](db, "closures"),
		rates:     store.NewTable[Rate](db, "rates"),
		orders:    store.NewTable[Order](db, "orders"),
		cleanings: store.NewTable[Cleaning](db, "cleanings"),
		savings:   store.NewTable[Saving](db, "savings"),
	}
}

// save inserts or updates one master record whose code must be unique.
func save[T any, P store.Row[T]](s *Service, actor, entity, code, label string, t *store.Table[T, P], v *T, codeOf func(T) string, check func(tx *store.Tx, old *T) error) (int64, error) {
	meta := P(v).GetMeta()
	err := s.db.Update(func(tx *store.Tx) error {
		if _, dup := t.First(tx, func(x T) bool { return P(&x).GetMeta().ID != meta.ID && same(codeOf(x), code) }); dup {
			return fault.Invalid("code", "Code %s is already used.", code)
		}
		if meta.ID == 0 {
			if err := check(tx, nil); err != nil {
				return err
			}
			if err := t.Insert(tx, v); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "created", entity, meta.ID, label)
		}
		old, err := t.Get(tx, meta.ID)
		if err != nil {
			return err
		}
		if err := check(tx, &old); err != nil {
			return err
		}
		*meta = *P(&old).GetMeta()
		if err := t.Update(tx, v); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", entity, meta.ID, label)
	})
	return meta.ID, err
}

func state(active bool) string {
	if active {
		return "active"
	}
	return "inactive"
}

func (s *Service) currentRules(tx *store.Tx) Rules {
	if v, ok := s.rules.First(tx, nil); ok {
		return v
	}
	return DefaultRules()
}

// SaveRules replaces the cleaning rules.
func (s *Service) SaveRules(actor string, n Rules) error {
	return s.db.Update(func(tx *store.Tx) error {
		names := []string{}
		for _, x := range []struct {
			field, name string
			id          int64
		}{{"allergen", "allergen", n.Allergen}, {"group", "group", n.Group}, {"lighter", "lighter", n.Lighter}, {"darker", "darker", n.Darker}, {"product", "other product", n.Product}} {
			if x.id == 0 {
				names = append(names, x.name+" none")
				continue
			}
			l, err := s.levels.Get(tx, x.id)
			if err != nil || !l.Active {
				return fault.Invalid(x.field, "Choose an active cleaning.")
			}
			names = append(names, x.name+" "+l.Code)
		}
		old, found := s.rules.First(tx, nil)
		var err error
		if n.Meta = old.Meta; found {
			err = s.rules.Update(tx, &n)
		} else {
			err = s.rules.Insert(tx, &n)
		}
		if err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "rules", n.ID, fmt.Sprintf("%s, shade step %s, one hour late counts as %s min of cleaning", strings.Join(names, ", "), num(n.ShadeStep), num(n.LateWeight)))
	})
}

// SaveLevel adds or changes a kind of cleaning.
func (s *Service) SaveLevel(actor string, l Level) (int64, error) {
	check := ""
	if l.Verify {
		check = ", second person releases"
	}
	return save(s, actor, "level", l.Code, fmt.Sprintf("%s, rank %d, %s min, cost %s%s, %s", l.Label(), l.Rank, num(l.Minutes), num(l.Cost), check, state(l.Active)), s.levels, &l, func(x Level) string { return x.Code },
		func(tx *store.Tx, old *Level) error {
			if x, dup := s.levels.First(tx, func(x Level) bool { return x.ID != l.ID && x.Rank == l.Rank }); dup {
				return fault.Invalid("rank", "%s already has rank %d. Every cleaning needs its own rank.", x.Code, l.Rank)
			}
			if old == nil || l.Active {
				return nil
			}
			r := s.currentRules(tx)
			used := r.Allergen == l.ID || r.Group == l.ID || r.Lighter == l.ID || r.Darker == l.ID || r.Product == l.ID ||
				s.pairs.Count(tx, func(p Pair) bool { return p.LevelID == l.ID })+s.lines.Count(tx, func(x Line) bool { return x.Active && x.LimitLevel == l.ID }) > 0
			if used {
				return fault.Invalid("active", "A rule, an exception or a line still uses this cleaning.")
			}
			return nil
		})
}

// SaveAllergen adds or changes an allergen.
func (s *Service) SaveAllergen(actor string, a Allergen) (int64, error) {
	return save(s, actor, "allergen", a.Code, a.Label()+", "+state(a.Active), s.allergens, &a, func(x Allergen) string { return x.Code }, func(tx *store.Tx, old *Allergen) error {
		if old != nil && !a.Active {
			if p, ok := s.products.First(tx, func(p Product) bool { return p.Active && p.Has(a.ID) }); ok {
				return fault.Invalid("active", "Product %s contains it.", p.Code)
			}
		}
		return nil
	})
}

// SaveGroup adds or changes a product group.
func (s *Service) SaveGroup(actor string, g Group) (int64, error) {
	return save(s, actor, "group", g.Code, g.Label()+", "+state(g.Active), s.groups, &g, func(x Group) string { return x.Code }, func(tx *store.Tx, old *Group) error {
		if old != nil && !g.Active {
			if p, ok := s.products.First(tx, func(p Product) bool { return p.Active && p.GroupID == g.ID }); ok {
				return fault.Invalid("active", "Product %s is in this group.", p.Code)
			}
		}
		return nil
	})
}

// SaveProduct adds or changes a product.
func (s *Service) SaveProduct(actor string, p Product) (int64, error) {
	return save(s, actor, "product", p.Code, fmt.Sprintf("%s, shade %s, %d allergens, group %d, %s", p.Label(), num(p.Shade), len(p.Allergens), p.GroupID, state(p.Active)), s.products, &p, func(x Product) string { return x.Code },
		func(tx *store.Tx, old *Product) error {
			if p.GroupID != 0 {
				if g, err := s.groups.Get(tx, p.GroupID); err != nil || !g.Active {
					return fault.Invalid("group_id", "Choose an active group.")
				}
			}
			for _, a := range p.Allergens {
				if _, err := s.allergens.Get(tx, a); err != nil {
					return fault.Invalid("", "Choose allergens from the list.")
				}
			}
			if old == nil {
				return nil
			}
			open := s.orders.Count(tx, func(o Order) bool {
				return o.ProductID == p.ID && (o.State == StateWaiting || o.State == StatePlanned || o.State == StateRunning)
			})
			if !p.Active && open > 0 {
				return fault.Invalid("active", "There are open orders for this product (%d).", open)
			}
			if !same(old.Unit, p.Unit) && s.orders.Count(tx, func(o Order) bool { return o.ProductID == p.ID }) > 0 {
				return fault.Invalid("unit", "There are orders in %s. Add a new product for the other unit.", old.Unit)
			}
			return nil
		})
}

// SetRate says how fast a line makes a product. 0 takes it off the line.
func (s *Service) SetRate(actor string, r Rate) error {
	return s.db.Update(func(tx *store.Tx) error {
		p, err := s.products.Get(tx, r.ProductID)
		if err != nil {
			return err
		}
		l, err := s.lines.Get(tx, r.LineID)
		if err != nil {
			return fault.Invalid("line_id", "Choose a line.")
		}
		old, found := s.rates.First(tx, func(x Rate) bool { return x.LineID == l.ID && x.ProductID == p.ID })
		switch {
		case r.PerHour == 0 && !found:
			return fault.Invalid("per_hour", "%s does not run on %s.", p.Code, l.Code)
		case r.PerHour == 0:
			if o, ok := s.orders.First(tx, func(o Order) bool {
				return o.ProductID == p.ID && o.LineID == l.ID && (o.State == StatePlanned || o.State == StateRunning)
			}); ok {
				return fault.Invalid("per_hour", "Order %s is planned on %s.", o.Number, l.Code)
			}
			err = s.rates.Delete(tx, old.ID)
		case found:
			r.Meta = old.Meta
			err = s.rates.Update(tx, &r)
		default:
			err = s.rates.Insert(tx, &r)
		}
		if err != nil {
			return err
		}
		return s.log.Add(tx, actor, "set speed", "product", p.ID, fmt.Sprintf("%s: %s %s per hour", l.Label(), num(r.PerHour), p.Unit))
	})
}

// AddPair adds an exception to the rules.
func (s *Service) AddPair(actor string, p Pair) error {
	return s.db.Update(func(tx *store.Tx) error {
		m, err := s.model(tx)
		if err != nil {
			return err
		}
		if p.FromProduct != 0 {
			p.FromGroup = 0
		}
		if p.ToProduct != 0 {
			p.ToGroup = 0
		}
		if p.FromProduct+p.FromGroup+p.ToProduct+p.ToGroup == 0 {
			return fault.Invalid("", "Choose at least one product or group.")
		}
		for _, id := range []int64{p.FromProduct, p.ToProduct} {
			if _, ok := m.Products[id]; id != 0 && !ok {
				return fault.Invalid("", "Choose products from the list.")
			}
		}
		if p.FromProduct != 0 && p.FromProduct == p.ToProduct {
			return fault.Invalid("", "The same product after itself needs no cleaning.")
		}
		if p.Forbidden {
			p.LevelID = 0
		} else if l := m.level(p.LevelID); p.LevelID != 0 && (l == nil || !l.Active) {
			return fault.Invalid("level_id", "Choose an active cleaning.")
		}
		if _, dup := s.pairs.First(tx, func(x Pair) bool {
			return x.FromProduct == p.FromProduct && x.FromGroup == p.FromGroup && x.ToProduct == p.ToProduct && x.ToGroup == p.ToGroup
		}); dup {
			return fault.Invalid("", "There is already an exception for this change. Remove it first.")
		}
		p.By = actor
		if err := s.pairs.Insert(tx, &p); err != nil {
			return err
		}
		text, err := s.pairText(tx, p)
		if err != nil {
			return err
		}
		return s.log.Add(tx, actor, "added exception", "rules", 1, text)
	})
}

// RemovePair deletes an exception.
func (s *Service) RemovePair(actor string, id int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		p, err := s.pairs.Get(tx, id)
		if err != nil {
			return err
		}
		text, err := s.pairText(tx, p)
		if err != nil {
			return err
		}
		if err := s.pairs.Delete(tx, id); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "removed exception", "rules", 1, text)
	})
}

func (s *Service) side(tx *store.Tx, product, group int64) (string, error) {
	if product != 0 {
		p, err := s.products.Get(tx, product)
		return p.Label(), err
	}
	if group != 0 {
		g, err := s.groups.Get(tx, group)
		return "group " + g.Label(), err
	}
	return "anything", nil
}

func (s *Service) pairText(tx *store.Tx, p Pair) (string, error) {
	from, err := s.side(tx, p.FromProduct, p.FromGroup)
	if err != nil {
		return "", err
	}
	to, err := s.side(tx, p.ToProduct, p.ToGroup)
	if err != nil {
		return "", err
	}
	what := "no cleaning"
	if p.Forbidden {
		what = "not allowed"
	} else if p.LevelID != 0 {
		l, err := s.levels.Get(tx, p.LevelID)
		if err != nil {
			return "", err
		}
		what = l.Label()
	}
	return fmt.Sprintf("%s to %s: %s. %s", from, to, what, p.Reason), nil
}

// SaveLine adds or changes a line. Its state is not touched.
func (s *Service) SaveLine(actor string, l Line) (int64, error) {
	return save(s, actor, "line", l.Code, fmt.Sprintf("%s, days %s, %s to %s, cleaning at %s%%, limit %s h, %s", l.Label(), l.Days, HourText(l.From), HourText(l.To), num(l.Factor), num(l.MaxHours), state(l.Active)), s.lines, &l, func(x Line) string { return x.Code },
		func(tx *store.Tx, old *Line) error {
			if l.Days == "" {
				return fault.Invalid("days", "Choose at least one working day.")
			}
			if l.MaxHours > 0 {
				if x, err := s.levels.Get(tx, l.LimitLevel); err != nil || !x.Active {
					return fault.Invalid("limit_level", "Choose the cleaning that is due after %s hours.", num(l.MaxHours))
				}
			} else {
				l.LimitLevel = 0
			}
			if old == nil {
				return nil
			}
			l.LastProduct, l.Since, l.Runs, l.Running = old.LastProduct, old.Since, old.Runs, old.Running
			if n := s.orders.Count(tx, func(o Order) bool { return o.LineID == l.ID && (o.State == StatePlanned || o.State == StateRunning) }); !l.Active && n > 0 {
				return fault.Invalid("active", "There are orders on this line (%d). Move them first.", n)
			}
			return nil
		})
}

// HourText shows minutes after midnight as a time.
func HourText(m int) string { return fmt.Sprintf("%02d:%02d", m/60, m%60) }

// AddClosure closes a line for some time.
func (s *Service) AddClosure(actor string, c Closure) error {
	return s.db.Update(func(tx *store.Tx) error {
		l, err := s.lines.Get(tx, c.LineID)
		if err != nil {
			return err
		}
		if !c.To.After(c.From) {
			return fault.Invalid("to", "The end must be after the start.")
		}
		if c.To.Before(now()) {
			return fault.Invalid("to", "This time is already over.")
		}
		if c.To.Sub(c.From) > 90*24*time.Hour {
			return fault.Invalid("to", "A closure can last 90 days. Set the line inactive instead.")
		}
		if err := s.closures.Insert(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "closed", "line", l.ID, fmt.Sprintf("%s to %s, %s", clock(c.From), clock(c.To), c.Reason))
	})
}

// RemoveClosure opens the line again.
func (s *Service) RemoveClosure(actor string, id int64) (int64, error) {
	var line int64
	err := s.db.Update(func(tx *store.Tx) error {
		c, err := s.closures.Get(tx, id)
		if err != nil {
			return err
		}
		line = c.LineID
		if err := s.closures.Delete(tx, id); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "removed closure", "line", line, fmt.Sprintf("%s to %s, %s", clock(c.From), clock(c.To), c.Reason))
	})
	return line, err
}

func list[T any, P store.Row[T]](s *Service, t *store.Table[T, P], keep func(T) bool, key func(T) string) ([]T, error) {
	var out []T
	err := s.db.View(func(tx *store.Tx) error { out = t.List(tx, keep); return nil })
	sortBy(out, func(a, b T) bool { return key(a) < key(b) })
	return out, err
}

func one[T any, P store.Row[T]](s *Service, t *store.Table[T, P], id int64) (T, error) {
	var v T
	err := s.db.View(func(tx *store.Tx) (err error) { v, err = t.Get(tx, id); return })
	return v, err
}

// Products lists products by code.
func (s *Service) Products(active bool) ([]Product, error) {
	return list(s, s.products, func(p Product) bool { return p.Active || !active }, func(p Product) string { return p.Code })
}

// Lines lists lines by code.
func (s *Service) Lines(active bool) ([]Line, error) {
	return list(s, s.lines, func(p Line) bool { return p.Active || !active }, func(p Line) string { return p.Code })
}

// Levels lists the kinds of cleaning, the lightest first.
func (s *Service) Levels(active bool) ([]Level, error) {
	return list(s, s.levels, func(p Level) bool { return p.Active || !active }, func(p Level) string { return fmt.Sprintf("%06d", p.Rank) })
}

// Allergens lists allergens by code.
func (s *Service) Allergens(active bool) ([]Allergen, error) {
	return list(s, s.allergens, func(p Allergen) bool { return p.Active || !active }, func(p Allergen) string { return p.Code })
}

// Groups lists groups by code.
func (s *Service) Groups(active bool) ([]Group, error) {
	return list(s, s.groups, func(p Group) bool { return p.Active || !active }, func(p Group) string { return p.Code })
}

// Product returns one product.
func (s *Service) Product(id int64) (Product, error) { return one(s, s.products, id) }

// Line returns one line.
func (s *Service) Line(id int64) (Line, error) { return one(s, s.lines, id) }

// Level returns one kind of cleaning.
func (s *Service) Level(id int64) (Level, error) { return one(s, s.levels, id) }

// Allergen returns one allergen.
func (s *Service) Allergen(id int64) (Allergen, error) { return one(s, s.allergens, id) }

// Group returns one group.
func (s *Service) Group(id int64) (Group, error) { return one(s, s.groups, id) }

func (s *Service) model(tx *store.Tx) (*Model, error) {
	m := &Model{Rules: s.currentRules(tx), Levels: map[int64]Level{}, Products: map[int64]Product{}, Allergens: map[int64]Allergen{}, Pairs: s.pairs.List(tx, nil)}
	for _, l := range s.levels.List(tx, nil) {
		m.Levels[l.ID] = l
	}
	for _, p := range s.products.List(tx, nil) {
		m.Products[p.ID] = p
	}
	for _, a := range s.allergens.List(tx, nil) {
		m.Allergens[a.ID] = a
	}
	return m, nil
}

// ProductView is the page of a product.
type ProductView struct {
	Product
	Group     Group
	Contains  []Allergen
	Rates     []RateRow
	Orders    []OrderRow
	Worst     []Change // changes to other products that need the most cleaning
	History   []audit.Entry
	RunsReal  int
	SpeedReal float64 // mean speed of finished runs, units per hour of working time
}

// RateRow is a speed with its line.
type RateRow struct {
	Rate
	Line Line
}

// Change is one change of product.
type Change struct {
	From, To Product
	Need     Need
}

// ProductDetail returns one product with speeds, orders and changes.
func (s *Service) ProductDetail(id int64) (ProductView, error) {
	var v ProductView
	err := s.db.View(func(tx *store.Tx) (err error) {
		if v.Product, err = s.products.Get(tx, id); err != nil {
			return err
		}
		if v.GroupID != 0 {
			if v.Group, err = s.groups.Get(tx, v.GroupID); err != nil {
				return err
			}
		}
		m, err := s.model(tx)
		if err != nil {
			return err
		}
		for _, a := range v.Allergens {
			v.Contains = append(v.Contains, m.Allergens[a])
		}
		for _, r := range s.rates.List(tx, func(r Rate) bool { return r.ProductID == id }) {
			l, err := s.lines.Get(tx, r.LineID)
			if err != nil {
				return err
			}
			v.Rates = append(v.Rates, RateRow{r, l})
		}
		if v.Orders, err = s.orderRows(tx, m, func(o Order) bool { return o.ProductID == id }); err != nil {
			return err
		}
		made, hours := 0.0, 0.0
		for _, o := range v.Orders {
			if o.State == StateDone && o.Made > 0 {
				v.RunsReal++
				made += o.Made
				hours += s.worked(tx, o.Line, o.StartedAt, o.EndedAt) / 60
			}
		}
		v.SpeedReal = ratio(made, hours)
		for _, p := range m.Products {
			if p.Active && p.ID != id {
				v.Worst = append(v.Worst, Change{v.Product, p, m.Need(id, p.ID)})
			}
		}
		sortBy(v.Worst, func(a, b Change) bool {
			if a.Need.Forbidden != b.Need.Forbidden {
				return a.Need.Forbidden
			}
			x, y := rank(a.Need.Level), rank(b.Need.Level)
			return x > y || x == y && a.To.Code < b.To.Code
		})
		v.History = s.log.For(tx, "product", id)
		return nil
	})
	return v, err
}

// worked is the working time of a line between two moments, in minutes. Time
// outside the calendar counts too when the whole run was outside of it.
func (s *Service) worked(tx *store.Tx, l Line, from, to time.Time) float64 {
	total := 0.0
	for _, x := range NewCalendar(l, s.closures.List(tx, func(c Closure) bool { return c.LineID == l.ID }), from) {
		if !x.from.Before(to) {
			break
		}
		end := x.to
		if end.After(to) {
			end = to
		}
		total += end.Sub(x.from).Minutes()
	}
	if total == 0 {
		return to.Sub(from).Minutes()
	}
	return total
}

// PairRow is an exception with its text.
type PairRow struct {
	Pair
	Text string
}

// RulesView is the page of the cleaning rules.
type RulesView struct {
	Rules     Rules
	Levels    []Level
	Allergens []Allergen
	Groups    []Group
	Pairs     []PairRow
	History   []audit.Entry
}

// RulesDetail returns everything about cleaning.
func (s *Service) RulesDetail() (RulesView, error) {
	var v RulesView
	var err error
	if v.Levels, err = s.Levels(false); err != nil {
		return v, err
	}
	if v.Allergens, err = s.Allergens(false); err != nil {
		return v, err
	}
	if v.Groups, err = s.Groups(false); err != nil {
		return v, err
	}
	err = s.db.View(func(tx *store.Tx) error {
		v.Rules = s.currentRules(tx)
		for _, p := range s.pairs.List(tx, nil) {
			text, err := s.pairText(tx, p)
			if err != nil {
				return err
			}
			v.Pairs = append(v.Pairs, PairRow{p, text})
		}
		v.History = s.log.For(tx, "rules", 1)
		return nil
	})
	return v, err
}

// Matrix is the cleaning between all products.
type Matrix struct {
	Products []Product
	Rows     [][]Need
}

// MatrixFor lists the cleaning from every product to every other one. A line
// limits it to the products that run there.
func (s *Service) MatrixFor(line int64) (Matrix, error) {
	var v Matrix
	err := s.db.View(func(tx *store.Tx) error {
		m, err := s.model(tx)
		if err != nil {
			return err
		}
		v.Products = s.products.List(tx, func(p Product) bool {
			if !p.Active || line == 0 {
				return p.Active
			}
			_, ok := s.rates.First(tx, func(r Rate) bool { return r.LineID == line && r.ProductID == p.ID })
			return ok
		})
		// Light products first, so that a good direction is easy to see.
		sortBy(v.Products, func(a, b Product) bool { return a.Shade < b.Shade || a.Shade == b.Shade && a.Code < b.Code })
		for _, a := range v.Products {
			var row []Need
			for _, b := range v.Products {
				row = append(row, m.Need(a.ID, b.ID))
			}
			v.Rows = append(v.Rows, row)
		}
		return nil
	})
	return v, err
}
