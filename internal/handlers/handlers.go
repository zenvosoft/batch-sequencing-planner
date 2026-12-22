// Package handlers connects HTTP routes to the planning rules.
package handlers

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"zenvosoft.com/batch-sequencing-planner/internal/domain"
	"zenvosoft.com/batch-sequencing-planner/internal/platform/auth"
	"zenvosoft.com/batch-sequencing-planner/internal/platform/fault"
	"zenvosoft.com/batch-sequencing-planner/internal/platform/web"
)

type handler struct{ svc *domain.Service }

// Register adds every route of the application.
func Register(app *web.App, svc *domain.Service) {
	h := &handler{svc: svc}

	app.Page("GET /dashboard", auth.Viewer, h.board)
	app.Page("POST /plan-all", auth.Supervisor, h.assignAll)

	app.Page("GET /orders", auth.Viewer, h.orderList)
	app.Page("GET /orders.csv", auth.Viewer, h.orderCSV)
	app.Page("GET /orders/new", auth.Supervisor, h.orderNew)
	app.Page("POST /orders/new", auth.Supervisor, h.orderSave)
	app.Page("GET /orders/{id}", auth.Viewer, h.orderShow)
	app.Page("GET /orders/{id}/edit", auth.Supervisor, h.orderEdit)
	app.Page("POST /orders/{id}/edit", auth.Supervisor, h.orderSave)
	app.Page("POST /orders/{id}/assign", auth.Supervisor, h.assign)
	app.Page("POST /orders/{id}/unassign", auth.Supervisor, h.unassign)
	app.Page("POST /orders/{id}/move", auth.Supervisor, h.move)
	app.Page("POST /orders/{id}/cancel", auth.Supervisor, h.orderCancel)
	app.Page("POST /orders/{id}/start", auth.Operator, h.start)
	app.Page("POST /orders/{id}/finish", auth.Operator, h.finish)
	app.Page("POST /orders/{id}/take-back", auth.Supervisor, h.takeBack)
	app.Page("GET /import", auth.Supervisor, h.importForm)
	app.Page("POST /import", auth.Supervisor, h.importRun)

	app.Page("GET /lines", auth.Viewer, h.lineList)
	app.Page("GET /lines/new", auth.Supervisor, h.lineNew)
	app.Page("POST /lines/new", auth.Supervisor, h.lineSave)
	app.Page("GET /lines/{id}", auth.Viewer, h.lineShow)
	app.Page("GET /lines/{id}/edit", auth.Supervisor, h.lineEdit)
	app.Page("POST /lines/{id}/edit", auth.Supervisor, h.lineSave)
	app.Page("GET /lines/{id}/plan.csv", auth.Viewer, h.lineCSV)
	app.Page("GET /lines/{id}/best", auth.Supervisor, h.best)
	app.Page("POST /lines/{id}/apply", auth.Supervisor, h.apply)
	app.Page("POST /lines/{id}/freeze", auth.Supervisor, h.freeze)
	app.Page("POST /lines/{id}/state", auth.Supervisor, h.stateSet)
	app.Page("POST /lines/{id}/closures", auth.Supervisor, h.closureAdd)
	app.Page("POST /closures/{id}/remove", auth.Supervisor, h.closureRemove)
	app.Page("POST /lines/{id}/cleanings", auth.Operator, h.cleaningAdd)
	app.Page("POST /cleanings/{id}/check", auth.Operator, h.cleaningCheck)
	app.Page("GET /report", auth.Viewer, h.report)
	app.Page("GET /report.csv", auth.Viewer, h.reportCSV)

	app.Page("GET /products", auth.Viewer, h.productList)
	app.Page("GET /products/new", auth.Supervisor, h.productNew)
	app.Page("POST /products/new", auth.Supervisor, h.productSave)
	app.Page("GET /products/{id}", auth.Viewer, h.productShow)
	app.Page("GET /products/{id}/edit", auth.Supervisor, h.productEdit)
	app.Page("POST /products/{id}/edit", auth.Supervisor, h.productSave)
	app.Page("POST /products/{id}/rates", auth.Supervisor, h.rateSet)
	app.Page("GET /matrix", auth.Viewer, h.matrix)

	app.Page("GET /rules", auth.Viewer, h.rules)
	app.Page("POST /rules", auth.Supervisor, h.rulesSave)
	app.Page("POST /pairs", auth.Supervisor, h.pairAdd)
	app.Page("POST /pairs/{id}/remove", auth.Supervisor, h.pairRemove)
	app.Page("GET /levels/new", auth.Supervisor, h.levelNew)
	app.Page("POST /levels/new", auth.Supervisor, h.levelSave)
	app.Page("GET /levels/{id}/edit", auth.Supervisor, h.levelEdit)
	app.Page("POST /levels/{id}/edit", auth.Supervisor, h.levelSave)
	app.Page("GET /allergens/new", auth.Supervisor, h.allergenForm)
	app.Page("POST /allergens/new", auth.Supervisor, h.allergenSave)
	app.Page("GET /allergens/{id}/edit", auth.Supervisor, h.allergenForm)
	app.Page("POST /allergens/{id}/edit", auth.Supervisor, h.allergenSave)
	app.Page("GET /groups/new", auth.Supervisor, h.groupForm)
	app.Page("POST /groups/new", auth.Supervisor, h.groupSave)
	app.Page("GET /groups/{id}/edit", auth.Supervisor, h.groupForm)
	app.Page("POST /groups/{id}/edit", auth.Supervisor, h.groupSave)
	h.registerAPI(app)
}

// formFault turns the errors of a small form into one message.
func formFault(f *web.Form) error {
	msgs := make([]string, 0, len(f.Errors))
	for _, m := range f.Errors {
		msgs = append(msgs, m)
	}
	sort.Strings(msgs)
	return fault.Invalid("", "%s", strings.Join(msgs, " "))
}

func path(format string, args ...any) string { return fmt.Sprintf(format, args...) }

// change handles a small form on the page of a record: it reads the fields,
// runs one change and returns to that page.
func change(c *web.Ctx, back, done string, do func(id int64, f *web.Form) error) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := do(id, c.Form()); err != nil {
		return err
	}
	return c.Redirect(path(back, id), "ok", done)
}

// because handles a small form that needs a reason.
func because(c *web.Ctx, back, done string, do func(actor string, id int64, reason string) error) error {
	return change(c, back, done, func(id int64, f *web.Form) error {
		reason := f.Text("reason", "Reason", 200, true)
		if !f.OK() {
			return formFault(f)
		}
		return do(c.Actor(), id, reason)
	})
}

// recordForm is the page data of an add or edit form.
type recordForm struct {
	F       *web.Form
	New     bool
	Back    string
	Options []web.Option
	Days    []web.Option // working days of a line
	What    string
}

// saved finishes an add or edit form.
func saved(c *web.Ctx, f *web.Form, page, title string, d any, to func(id int64) string, run func() (int64, error)) error {
	if f.OK() {
		id, err := run()
		if err == nil {
			return c.Redirect(to(id), "ok", "Saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid(page, title, d)
}

// editID is zero on the page for a new record.
func editID(c *web.Ctx) (int64, error) {
	if c.R.PathValue("id") == "" {
		return 0, nil
	}
	return c.PathID()
}

func title(id int64, what string) string {
	if id == 0 {
		return "Add " + what
	}
	return "Edit " + what
}

func backTo(list string, id int64) string {
	if id == 0 {
		return list
	}
	return path("%s/%d", list, id)
}

// optional shows a zero that means "not set" as an empty field.
func optional(v float64) string {
	if v == 0 {
		return ""
	}
	return web.FormatFloat(v)
}

func options[T any](list []T, err error, id func(T) int64, label func(T) string) ([]web.Option, error) {
	out := make([]web.Option, 0, len(list))
	for _, x := range list {
		out = append(out, web.Option{Value: web.IDString(id(x)), Label: label(x)})
	}
	return out, err
}

func (h *handler) lineOptions(active bool) ([]web.Option, error) {
	l, err := h.svc.Lines(active)
	return options(l, err, func(p domain.Line) int64 { return p.ID }, domain.Line.Label)
}

func (h *handler) levelOptions() ([]web.Option, error) {
	l, err := h.svc.Levels(true)
	return options(l, err, func(p domain.Level) int64 { return p.ID }, domain.Level.Label)
}

func (h *handler) productOptions(active bool) ([]web.Option, error) {
	l, err := h.svc.Products(active)
	return options(l, err, func(p domain.Product) int64 { return p.ID }, domain.Product.Label)
}

// show gives the pages a way to write minutes as hours and minutes.
type show struct{}

// Span is domain.Span for the pages.
func (show) Span(minutes float64) string { return domain.Span(minutes) }

// filter reads the fields of a list from the address.
type filter struct {
	F        *web.Form
	States   []web.Option
	Lines    []web.Option
	Products []web.Option
	From, To time.Time // To is the day after the chosen one
	Export   string
}

func readFilter(c *web.Ctx, export string, fields ...string) filter {
	d := filter{F: web.NewForm(nil)}
	q := url.Values{}
	for _, k := range append(fields, "from", "to") {
		if v := c.Query(k); v != "" {
			d.F.Values.Set(k, v)
			q.Set(k, v)
		}
	}
	d.From, d.To = d.F.Date("from", "From", false), d.F.Date("to", "To", false)
	if !d.To.IsZero() {
		if d.To.Before(d.From) {
			d.F.Fail("to", "The end date is before the start date.")
		}
		d.To = d.To.AddDate(0, 0, 1)
	}
	d.Export = export + "?" + q.Encode()
	return d
}
