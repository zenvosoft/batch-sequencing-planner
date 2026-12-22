package handlers

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/batch-sequencing-planner/internal/domain"
	"zenvosoft.com/batch-sequencing-planner/internal/platform/fault"
	"zenvosoft.com/batch-sequencing-planner/internal/platform/web"
)

// bar is one piece of a timetable drawn on a strip.
type bar struct {
	Left, Width string // percent
	Kind, Text  string
	Title       string
}

type tick struct{ Left, Text string }

type strip struct {
	domain.LineView
	Bars []bar
}

type boardPage struct {
	show
	domain.Board
	Strips []strip
	Ticks  []tick
	Until  time.Time
}

// draw places runs and cleanings on a strip between two moments.
func draw(v domain.LineView, from, to time.Time) []bar {
	var out []bar
	whole := to.Sub(from).Seconds()
	add := func(a, b time.Time, kind, text, title string) {
		if a.Before(from) {
			a = from
		}
		if b.After(to) {
			b = to
		}
		if !b.After(a) {
			return
		}
		out = append(out, bar{fmt.Sprintf("%.2f", a.Sub(from).Seconds()/whole*100), fmt.Sprintf("%.2f", b.Sub(a).Seconds()/whole*100), kind, text, title})
	}
	at := func(t time.Time) string { return t.Local().Format("Mon 15:04") }
	if v.Running != nil {
		end := v.RunEnd
		if end.Before(from) {
			end = from.Add(time.Duration(whole/100) * time.Second) // overdue: still visible
		}
		add(v.Running.StartedAt, end, "now", v.Running.Product.Code, v.Running.Number+" is running until about "+at(v.RunEnd))
	}
	for _, s := range v.Plan.Steps {
		if s.Clean > 0 {
			add(s.CleanStart, s.CleanEnd, "clean", "", s.Need.Level.Name+", "+domain.Span(s.Clean)+", from "+at(s.CleanStart))
		}
		kind := "run"
		if s.Late > 0 {
			kind = "late"
		}
		p := v.Product(s.Order.ProductID)
		add(s.Start, s.End, kind, p.Code, s.Order.Number+", "+p.Label()+", "+at(s.Start)+" to "+at(s.End))
	}
	return out
}

func (h *handler) board(c *web.Ctx) error {
	b, err := h.svc.Board()
	if err != nil {
		return err
	}
	from := time.Now()
	d := boardPage{Board: b, Until: from.Add(24 * time.Hour)}
	for _, l := range b.Lines {
		if l.Plan.End.After(d.Until) {
			d.Until = l.Plan.End
		}
	}
	if limit := from.AddDate(0, 0, 7); d.Until.After(limit) {
		d.Until = limit
	}
	for _, l := range b.Lines {
		d.Strips = append(d.Strips, strip{l, draw(l, from, d.Until)})
	}
	y, m, day := from.Date()
	step := 24
	if d.Until.Sub(from) < 50*time.Hour {
		step = 6
	}
	for i := step; ; i += step {
		t := time.Date(y, m, day, i, 0, 0, 0, time.Local)
		if t.After(d.Until) {
			break
		}
		if t.Before(from) {
			continue
		}
		text := t.Format("Mon 2")
		if step == 6 && t.Hour() != 0 {
			text = t.Format("15:04")
		}
		left := t.Sub(from).Seconds() / d.Until.Sub(from).Seconds() * 100
		if left < 97 {
			d.Ticks = append(d.Ticks, tick{fmt.Sprintf("%.2f", left), text})
		}
	}
	return c.Render("board", "Board", d)
}

var weekdays = []web.Option{{Value: "1", Label: "Monday"}, {Value: "2", Label: "Tuesday"}, {Value: "3", Label: "Wednesday"}, {Value: "4", Label: "Thursday"}, {Value: "5", Label: "Friday"}, {Value: "6", Label: "Saturday"}, {Value: "7", Label: "Sunday"}}

func (h *handler) lineList(c *web.Ctx) error {
	list, err := h.svc.Lines(false)
	if err != nil {
		return err
	}
	return c.Render("lines", "Lines", list)
}

func (h *handler) lineForm(f *web.Form, id int64) (recordForm, error) {
	d := recordForm{F: f, New: id == 0, Back: backTo("/lines", id), Days: weekdays}
	var err error
	d.Options, err = h.levelOptions()
	return d, err
}

func (h *handler) lineNew(c *web.Ctx) error {
	d, err := h.lineForm(web.NewForm(map[string]string{"from": "06:00", "to": "22:00", "factor": "100", "d1": "on", "d2": "on", "d3": "on", "d4": "on", "d5": "on"}), 0)
	if err != nil {
		return err
	}
	return c.Render("line_form", "Add line", d)
}

func (h *handler) lineEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	l, err := h.svc.Line(id)
	if err != nil {
		return err
	}
	f := web.NewForm(map[string]string{"code": l.Code, "name": l.Name, "from": domain.HourText(l.From), "to": domain.HourText(l.To), "factor": web.FormatFloat(l.Factor), "max_hours": optional(l.MaxHours), "active": web.Checked(l.Active)})
	for _, d := range l.Days {
		f.Values.Set("d"+string(d), "on")
	}
	if l.LimitLevel != 0 {
		f.Values.Set("limit_level", web.IDString(l.LimitLevel))
	}
	d, err := h.lineForm(f, id)
	if err != nil {
		return err
	}
	return c.Render("line_form", "Edit line", d)
}

// clockField reads a time of the day as minutes after midnight.
func clockField(f *web.Form, name, label string) int {
	t, err := time.Parse("15:04", f.Get(name))
	if err != nil {
		f.Fail(name, label+" must be a time, such as 06:00.")
		return 0
	}
	return t.Hour()*60 + t.Minute()
}

func (h *handler) lineSave(c *web.Ctx) error {
	id, err := editID(c)
	if err != nil {
		return err
	}
	f := c.Form()
	l := domain.Line{Code: f.Text("code", "Code", 30, true), Name: f.Text("name", "Name", 80, true), From: clockField(f, "from", "Start of work"), To: clockField(f, "to", "End of work"), Factor: f.Float("factor", "Cleaning time", 1, 1000, true),
		MaxHours: f.Float("max_hours", "Time limit", 0.1, 10000, false), LimitLevel: f.ID("limit_level", "Cleaning at the limit", false), Active: id == 0 || f.Bool("active")}
	l.ID = id
	for _, d := range weekdays {
		if f.Bool("d" + d.Value) {
			l.Days += d.Value
		}
	}
	d, err := h.lineForm(f, id)
	if err != nil {
		return err
	}
	return saved(c, f, "line_form", title(id, "line"), d, func(id int64) string { return path("/lines/%d", id) }, func() (int64, error) { return h.svc.SaveLine(c.Actor(), l) })
}

type linePage struct {
	show
	domain.LineView
	Clean    *web.Form
	Start    *web.Form
	Close    *web.Form
	Levels   []web.Option
	Products []web.Option
	Can      bool // the cleaning before the first run is done and released
	Wait     bool // it is done but not released
	User     string
}

func (h *handler) lineShow(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.LineDetail(id)
	if err != nil {
		return err
	}
	at := web.FormatDateTime(time.Now())
	d := linePage{LineView: v, Clean: web.NewForm(map[string]string{"end": at}), Start: web.NewForm(map[string]string{"at": at}), Close: web.NewForm(nil), User: c.Actor()}
	if d.Levels, err = h.levelOptions(); err != nil {
		return err
	}
	if d.Products, err = h.productOptions(true); err != nil {
		return err
	}
	if len(v.Plan.Steps) > 0 {
		n := v.Plan.Steps[0].Need
		d.Can = n.Level == nil && !n.Forbidden
		if n.Level != nil {
			d.Clean.Values.Set("level_id", web.IDString(n.Level.ID))
			for _, x := range v.Cleaned {
				if x.Level.Rank >= n.Level.Rank && x.Check != domain.CheckFailed {
					d.Can = d.Can || x.Check != domain.CheckOpen && !n.Forbidden
					d.Wait = d.Wait || x.Check == domain.CheckOpen
				}
			}
		}
	}
	if v.Running != nil {
		d.Start.Values.Set("made", web.FormatFloat(v.Running.Qty))
	}
	return c.Render("line", "Line "+v.Line.Code, d)
}

func (h *handler) lineCSV(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.LineDetail(id)
	if err != nil {
		return err
	}
	stamp := func(t time.Time) string { return t.Local().Format("2006-01-02 15:04") }
	rows := [][]string{}
	for i, s := range v.Plan.Steps {
		p := v.Product(s.Order.ProductID)
		row := []string{strconv.Itoa(i + 1), s.Order.Number, p.Code, p.Name, web.FormatFloat(s.Order.Qty), p.Unit, "", "", s.Need.Why, stamp(s.Start), stamp(s.End), stamp(s.Order.Due), strconv.Itoa(int(s.Late))}
		if s.Clean > 0 {
			row[6], row[7] = s.Need.Level.Name, web.FormatFloat(s.Clean)
		}
		rows = append(rows, row)
	}
	return c.CSV("plan-"+web.IDString(id)+".csv", []string{"Place", "Order", "Product", "Name", "Quantity", "Unit", "Cleaning before", "Cleaning min", "Why", "Start", "End", "Due", "Late min"}, rows)
}

func (h *handler) best(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := web.NewForm(map[string]string{"weight": c.Query("weight")})
	weight := -1.0
	if f.Get("weight") != "" {
		weight = f.Float("weight", "Delay", 0, 10000, true)
	}
	if !f.OK() {
		return formFault(f)
	}
	v, variants, err := h.svc.Variants(id, weight)
	if err != nil {
		return err
	}
	if weight < 0 {
		f.Values.Set("weight", web.FormatFloat(v.Rules.LateWeight))
	}
	d := struct {
		show
		domain.LineView
		F        *web.Form
		Variants []domain.Variant
		Now      domain.Plan
		Free     int
	}{LineView: v, F: f, Variants: variants, Now: v.Plan, Free: len(v.Plan.Steps) - v.Frozen}
	return c.Render("best", "Find a better order", d)
}

func (h *handler) apply(c *web.Ctx) error {
	return change(c, "/lines/%d", "The new order is in the plan.", func(id int64, f *web.Form) error {
		var ids []int64
		for _, x := range strings.Split(f.Get("ids"), ",") {
			n, err := strconv.ParseInt(x, 10, 64)
			if err != nil {
				return fault.Invalid("", "The list of orders cannot be read.")
			}
			ids = append(ids, n)
		}
		return h.svc.Apply(c.Actor(), id, f.Text("variant", "Order", 20, true), ids)
	})
}

func (h *handler) freeze(c *web.Ctx) error {
	return change(c, "/lines/%d", "Saved.", func(id int64, f *web.Form) error {
		n := f.Int("up_to", "Place", 0, 10000, true)
		if !f.OK() {
			return formFault(f)
		}
		return h.svc.Freeze(c.Actor(), id, int(n))
	})
}

func (h *handler) cleaningAdd(c *web.Ctx) error {
	return change(c, "/lines/%d", "Cleaning saved.", func(id int64, f *web.Form) error {
		x := domain.Cleaning{LineID: id, LevelID: f.ID("level_id", "Cleaning", true), Start: f.DateTime("start", "Start", true), End: f.DateTime("end", "End", true), Note: f.Text("note", "Note", 200, false)}
		if !f.OK() {
			return formFault(f)
		}
		return h.svc.AddCleaning(c.Actor(), x)
	})
}

func (h *handler) cleaningCheck(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	remark := f.Text("remark", "Result", 200, false)
	passed := f.Get("result") == "passed"
	if !passed && f.Get("result") != "failed" {
		return fault.Invalid("", "Choose whether the line is clean.")
	}
	if !f.OK() {
		return formFault(f)
	}
	line, err := h.svc.CheckCleaning(c.Actor(), id, passed, remark)
	if err != nil {
		return err
	}
	if passed {
		return c.Redirect(path("/lines/%d", line), "ok", "The line is released.")
	}
	return c.Redirect(path("/lines/%d", line), "warn", "The cleaning must be done again.")
}

func (h *handler) closureAdd(c *web.Ctx) error {
	return change(c, "/lines/%d", "Closed time saved.", func(id int64, f *web.Form) error {
		x := domain.Closure{LineID: id, From: f.DateTime("from", "From", true), To: f.DateTime("to", "To", true), Reason: f.Text("reason", "Reason", 200, true)}
		if !f.OK() {
			return formFault(f)
		}
		return h.svc.AddClosure(c.Actor(), x)
	})
}

func (h *handler) closureRemove(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	line, err := h.svc.RemoveClosure(c.Actor(), id)
	if err != nil {
		return err
	}
	return c.Redirect(path("/lines/%d", line), "ok", "Closed time removed.")
}

func (h *handler) stateSet(c *web.Ctx) error {
	return change(c, "/lines/%d", "State of the line saved.", func(id int64, f *web.Form) error {
		product, hours, reason := f.ID("product_id", "Last product", false), f.Float("hours", "Hours", 0, 10000, false), f.Text("reason", "Reason", 200, true)
		if !f.OK() {
			return formFault(f)
		}
		return h.svc.SetState(c.Actor(), id, product, hours, reason)
	})
}

func (h *handler) report(c *web.Ctx) error {
	d, err := h.readReport(c)
	if err != nil {
		return err
	}
	if !d.F.OK() {
		return c.RenderInvalid("report", "Cleaning report", d)
	}
	d.Rows, d.Pager = web.Paginate(c, d.Cleanings, 25)
	return c.Render("report", "Cleaning report", d)
}

type reportPage struct {
	show
	filter
	domain.Report
	Rows  []domain.CleaningRow
	Pager web.Pager
	Money string
}

func (h *handler) readReport(c *web.Ctx) (reportPage, error) {
	d := reportPage{filter: readFilter(c, "/report.csv", "line")}
	if d.From.IsZero() && d.F.Get("from") == "" {
		y, m, day := time.Now().AddDate(0, 0, -29).Date()
		d.From = time.Date(y, m, day, 0, 0, 0, 0, time.Local)
		d.F.Values.Set("from", web.FormatDate(d.From))
	}
	var err error
	if d.Lines, err = h.lineOptions(false); err != nil {
		return d, err
	}
	line := d.F.ID("line", "Line", false)
	v, err := h.svc.RulesDetail()
	if err != nil || !d.F.OK() {
		return d, err
	}
	d.Money = v.Rules.Currency
	d.Report, err = h.svc.Report(line, d.From, d.To)
	return d, err
}

func (h *handler) reportCSV(c *web.Ctx) error {
	d, err := h.readReport(c)
	if err != nil {
		return err
	}
	if !d.F.OK() {
		return formFault(d.F)
	}
	rows := [][]string{}
	for _, x := range d.Cleanings {
		rows = append(rows, []string{x.Line.Code, x.Level.Code, x.Start.Local().Format("2006-01-02 15:04"), x.End.Local().Format("2006-01-02 15:04"), web.FormatFloat(x.Minutes()), web.FormatFloat(x.Standard), web.FormatFloat(x.Cost), x.By, x.Check, x.CheckBy, x.CheckFor, x.Note})
	}
	return c.CSV("cleanings.csv", []string{"Line", "Cleaning", "Start", "End", "Minutes", "Planned minutes", "Cost", "Cleaned by", "Release", "Released by", "Result", "Note"}, rows)
}
