package handlers

import (
	"strings"
	"time"

	"zenvosoft.com/batch-sequencing-planner/internal/domain"
	"zenvosoft.com/batch-sequencing-planner/internal/platform/web"
)

var orderStates = []web.Option{{Value: domain.StateWaiting, Label: "Waiting"}, {Value: domain.StatePlanned, Label: "Planned"}, {Value: domain.StateRunning, Label: "Running"}, {Value: domain.StateDone, Label: "Done"}, {Value: domain.StateCancelled, Label: "Cancelled"}}

func (h *handler) readOrders(c *web.Ctx) (domain.OrderFilter, filter, error) {
	d := readFilter(c, "/orders.csv", "state", "line", "product", "q")
	d.States = orderStates
	var err error
	if d.Lines, err = h.lineOptions(false); err != nil {
		return domain.OrderFilter{}, d, err
	}
	if d.Products, err = h.productOptions(false); err != nil {
		return domain.OrderFilter{}, d, err
	}
	f := d.F
	return domain.OrderFilter{State: f.Choice("state", "State", orderStates, false), Line: f.ID("line", "Line", false), ProductID: f.ID("product", "Product", false), Search: f.Text("q", "Search", 80, false), From: d.From, To: d.To}, d, nil
}

func (h *handler) orderList(c *web.Ctx) error {
	flt, d, err := h.readOrders(c)
	if err != nil {
		return err
	}
	out := struct {
		filter
		Rows    []domain.OrderRow
		Pager   web.Pager
		Waiting int
	}{filter: d}
	if !d.F.OK() {
		return c.RenderInvalid("orders", "Orders", out)
	}
	rows, err := h.svc.Orders(flt)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.State == domain.StateWaiting {
			out.Waiting++
		}
	}
	out.Rows, out.Pager = web.Paginate(c, rows, 40)
	return c.Render("orders", "Orders", out)
}

func (h *handler) orderCSV(c *web.Ctx) error {
	flt, d, err := h.readOrders(c)
	if err != nil {
		return err
	}
	if !d.F.OK() {
		return formFault(d.F)
	}
	list, err := h.svc.Orders(flt)
	if err != nil {
		return err
	}
	stamp := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.Local().Format("2006-01-02 15:04")
	}
	rows := [][]string{}
	for _, o := range list {
		rows = append(rows, []string{o.Number, o.Product.Code, web.FormatFloat(o.Qty), o.Product.Unit, stamp(o.Due), stamp(o.Ready), o.State, o.Line.Code, stamp(o.StartedAt), stamp(o.EndedAt), optional(o.Made), o.Note})
	}
	return c.CSV("orders.csv", []string{"Order", "Product", "Quantity", "Unit", "Due", "Ready", "State", "Line", "Started", "Ended", "Made", "Note"}, rows)
}

func (h *handler) orderForm(f *web.Form, id int64) (recordForm, error) {
	d := recordForm{F: f, New: id == 0, Back: backTo("/orders", id)}
	var err error
	d.Options, err = h.productOptions(true)
	return d, err
}

func (h *handler) orderNew(c *web.Ctx) error {
	d, err := h.orderForm(web.NewForm(map[string]string{"product_id": c.Query("product")}), 0)
	if err != nil {
		return err
	}
	return c.Render("order_form", "Add order", d)
}

func (h *handler) orderEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	o, err := h.svc.OrderDetail(id)
	if err != nil {
		return err
	}
	d, err := h.orderForm(web.NewForm(map[string]string{"number": o.Number, "product_id": web.IDString(o.ProductID), "qty": web.FormatFloat(o.Qty), "due": web.FormatDateTime(o.Due), "ready": web.FormatDateTime(o.Ready), "note": o.Note}), id)
	if err != nil {
		return err
	}
	return c.Render("order_form", "Edit order", d)
}

func (h *handler) orderSave(c *web.Ctx) error {
	id, err := editID(c)
	if err != nil {
		return err
	}
	f := c.Form()
	o := domain.Order{Number: f.Text("number", "Order number", 40, true), ProductID: f.ID("product_id", "Product", true), Qty: f.Float("qty", "Quantity", 0.0001, 1e12, true), Due: f.DateTime("due", "Due", true), Ready: f.DateTime("ready", "Earliest start", false), Note: f.Text("note", "Note", 200, false)}
	o.ID = id
	d, err := h.orderForm(f, id)
	if err != nil {
		return err
	}
	return saved(c, f, "order_form", title(id, "order"), d, func(id int64) string { return path("/orders/%d", id) }, func() (int64, error) { return h.svc.SaveOrder(c.Actor(), o) })
}

func (h *handler) orderShow(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.OrderDetail(id)
	if err != nil {
		return err
	}
	return c.Render("order", "Order "+v.Number, struct {
		show
		domain.OrderView
	}{OrderView: v})
}

func (h *handler) assign(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	line := f.ID("line_id", "Line", false)
	if !f.OK() {
		return formFault(f)
	}
	if line, err = h.svc.Assign(c.Actor(), id, line); err != nil {
		return err
	}
	return c.Redirect(path("/lines/%d", line), "ok", "The order is planned where it costs least.")
}

func (h *handler) assignAll(c *web.Ctx) error {
	n, err := h.svc.AssignAll(c.Actor())
	if err != nil {
		return err
	}
	return c.Redirect("/dashboard", "ok", path("Orders planned: %d. Now look for a better order on each line.", n))
}

func (h *handler) unassign(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	line, err := h.svc.Unassign(c.Actor(), id)
	if err != nil {
		return err
	}
	return c.Redirect(path("/lines/%d", line), "ok", "The order waits again.")
}

func (h *handler) move(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	line, err := h.svc.Move(c.Actor(), id, c.Form().Get("way") == "down")
	if err != nil {
		return err
	}
	return c.Redirect(path("/lines/%d", line), "ok", "Moved.")
}

func (h *handler) orderCancel(c *web.Ctx) error {
	return because(c, "/orders/%d", "Order cancelled.", h.svc.CancelOrder)
}

func (h *handler) start(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	at := f.DateTime("at", "Start", true)
	if !f.OK() {
		return formFault(f)
	}
	line, err := h.svc.Start(c.Actor(), id, at)
	if err != nil {
		return err
	}
	return c.Redirect(path("/lines/%d", line), "ok", "The run is started.")
}

func (h *handler) finish(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	at, made := f.DateTime("at", "End", true), f.Float("made", "Quantity made", 0, 1e12, true)
	if !f.OK() {
		return formFault(f)
	}
	line, err := h.svc.Finish(c.Actor(), id, at, made)
	if err != nil {
		return err
	}
	return c.Redirect(path("/lines/%d", line), "ok", "The run is finished.")
}

func (h *handler) takeBack(c *web.Ctx) error {
	return because(c, "/orders/%d", "The start is taken back.", h.svc.TakeBack)
}

func (h *handler) importForm(c *web.Ctx) error {
	return c.Render("import", "Import orders", web.NewForm(nil))
}

func (h *handler) importRun(c *web.Ctx) error {
	f := c.Form()
	text := f.Get("text")
	if text == "" {
		raw, err := c.Upload("file")
		if err != nil {
			f.Absorb(err)
			return c.RenderInvalid("import", "Import orders", f)
		}
		text = strings.ToValidUTF8(string(raw), "?")
	}
	n, err := h.svc.Import(c.Actor(), text)
	if err == nil {
		return c.Redirect("/orders?state=waiting", "ok", path("Orders imported: %d.", n))
	}
	if !f.Absorb(err) {
		return err
	}
	return c.RenderInvalid("import", "Import orders", f)
}
