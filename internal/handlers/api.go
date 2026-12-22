package handlers

import (
	"net/http"
	"strings"
	"time"

	"zenvosoft.com/batch-sequencing-planner/internal/domain"
	"zenvosoft.com/batch-sequencing-planner/internal/platform/auth"
	"zenvosoft.com/batch-sequencing-planner/internal/platform/fault"
	"zenvosoft.com/batch-sequencing-planner/internal/platform/web"
)

func (h *handler) registerAPI(app *web.App) {
	app.API("POST /api/v1/orders", auth.Supervisor, h.apiOrder)
	app.API("GET /api/v1/orders/{number}", auth.Viewer, h.apiOrderShow)
	app.API("POST /api/v1/orders/{number}/start", auth.Operator, h.apiStart)
	app.API("POST /api/v1/orders/{number}/finish", auth.Operator, h.apiFinish)
	app.API("GET /api/v1/lines/{code}/plan", auth.Viewer, h.apiPlan)
}

func (h *handler) apiOrder(c *web.Ctx) error {
	var in struct {
		Number   string    `json:"number"`
		Product  string    `json:"product"`
		Quantity float64   `json:"quantity"`
		Due      time.Time `json:"due"`
		Ready    time.Time `json:"ready"`
		Note     string    `json:"note"`
		Plan     bool      `json:"plan"` // put it on the best line at once
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	in.Number = strings.TrimSpace(in.Number)
	if in.Number == "" || len([]rune(in.Number)) > 40 || len([]rune(in.Note)) > 200 || in.Quantity > 1e12 {
		return fault.Invalid("number", "The order number needs 1 to 40 characters, the note at most 200, and the quantity at most 1e12.")
	}
	o := domain.Order{Number: in.Number, Qty: in.Quantity, Due: in.Due, Ready: in.Ready, Note: in.Note}
	products, err := h.svc.Products(true)
	if err != nil {
		return err
	}
	for _, p := range products {
		if strings.EqualFold(p.Code, in.Product) {
			o.ProductID = p.ID
		}
	}
	if o.ProductID == 0 {
		return fault.Invalid("product", "There is no active product %q.", in.Product)
	}
	id, err := h.svc.SaveOrder(c.Actor(), o)
	if err != nil {
		return err
	}
	if in.Plan {
		if _, err := h.svc.Assign(c.Actor(), id, 0); err != nil {
			f, ok := fault.As(err)
			if !ok {
				return err
			}
			return fault.Invalid("plan", "Order %s is saved but not planned. %s", o.Number, f.Message)
		}
	}
	return h.orderJSON(c, http.StatusCreated, id)
}

func (h *handler) orderJSON(c *web.Ctx, status int, id int64) error {
	v, err := h.svc.OrderDetail(id)
	if err != nil {
		return err
	}
	out := map[string]any{"number": v.Number, "product": v.Product.Code, "quantity": v.Qty, "unit": v.Product.Unit, "due": v.Due, "state": v.State}
	if v.LineID != 0 {
		out["line"] = v.Line.Code
	}
	if v.Step != nil {
		out["place"], out["planned_start"], out["planned_end"], out["late_minutes"] = v.Position, v.Step.Start, v.Step.End, v.Step.Late
	}
	if !v.StartedAt.IsZero() {
		out["started_at"] = v.StartedAt
	}
	if !v.EndedAt.IsZero() {
		out["ended_at"], out["made"] = v.EndedAt, v.Made
	}
	return c.JSON(status, out)
}

func (h *handler) apiOrderShow(c *web.Ctx) error {
	id, err := h.svc.OrderID(c.R.PathValue("number"))
	if err != nil {
		return err
	}
	return h.orderJSON(c, http.StatusOK, id)
}

func orNow(t time.Time) time.Time {
	if t.IsZero() {
		return time.Now()
	}
	return t
}

func (h *handler) apiStart(c *web.Ctx) error {
	id, err := h.svc.OrderID(c.R.PathValue("number"))
	if err != nil {
		return err
	}
	var in struct {
		At time.Time `json:"at"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	if _, err := h.svc.Start(c.Actor(), id, orNow(in.At)); err != nil {
		return err
	}
	return h.orderJSON(c, http.StatusOK, id)
}

func (h *handler) apiFinish(c *web.Ctx) error {
	id, err := h.svc.OrderID(c.R.PathValue("number"))
	if err != nil {
		return err
	}
	var in struct {
		At   time.Time `json:"at"`
		Made *float64  `json:"made"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	if in.Made == nil || *in.Made < 0 || *in.Made > 1e12 {
		return fault.Invalid("made", "Send the quantity made.")
	}
	if _, err := h.svc.Finish(c.Actor(), id, orNow(in.At), *in.Made); err != nil {
		return err
	}
	return h.orderJSON(c, http.StatusOK, id)
}

func (h *handler) apiPlan(c *web.Ctx) error {
	lines, err := h.svc.Lines(false)
	if err != nil {
		return err
	}
	for _, l := range lines {
		if !strings.EqualFold(l.Code, c.R.PathValue("code")) {
			continue
		}
		v, err := h.svc.LineDetail(l.ID)
		if err != nil {
			return err
		}
		steps := []map[string]any{}
		for _, s := range v.Plan.Steps {
			x := map[string]any{"order": s.Order.Number, "product": v.Product(s.Order.ProductID).Code, "start": s.Start, "end": s.End, "due": s.Order.Due, "late_minutes": s.Late, "frozen": s.Order.Frozen}
			if s.Clean > 0 {
				x["cleaning"] = map[string]any{"code": s.Need.Level.Code, "minutes": s.Clean, "start": s.CleanStart, "end": s.CleanEnd, "why": s.Need.Why}
			}
			steps = append(steps, x)
		}
		out := map[string]any{"line": l.Code, "last_product": v.Last.Code, "cleaning_minutes": v.Plan.Clean, "late_minutes": v.Plan.Late, "runs": steps}
		if v.Running != nil {
			out["running"] = map[string]any{"order": v.Running.Number, "product": v.Running.Product.Code, "expected_end": v.RunEnd}
		}
		return c.JSON(http.StatusOK, out)
	}
	return c.JSON(http.StatusNotFound, map[string]string{"error": "There is no such line."})
}
