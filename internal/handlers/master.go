package handlers

import (
	"strconv"
	"strings"

	"zenvosoft.com/batch-sequencing-planner/internal/domain"
	"zenvosoft.com/batch-sequencing-planner/internal/platform/web"
)

// Products.

func (h *handler) productList(c *web.Ctx) error {
	list, err := h.svc.Products(false)
	if err != nil {
		return err
	}
	groups, err := h.svc.Groups(false)
	if err != nil {
		return err
	}
	allergens, err := h.svc.Allergens(false)
	if err != nil {
		return err
	}
	q := strings.ToLower(c.Query("q"))
	type row struct {
		domain.Product
		Group, Contains string
	}
	var rows []row
	for _, p := range list {
		if q != "" && !strings.Contains(strings.ToLower(p.Label()), q) {
			continue
		}
		r := row{Product: p}
		for _, g := range groups {
			if g.ID == p.GroupID {
				r.Group = g.Label()
			}
		}
		var names []string
		for _, a := range allergens {
			if p.Has(a.ID) {
				names = append(names, a.Name)
			}
		}
		r.Contains = strings.Join(names, ", ")
		rows = append(rows, r)
	}
	d := struct {
		F     *web.Form
		Rows  []row
		Pager web.Pager
	}{F: web.NewForm(map[string]string{"q": c.Query("q")})}
	d.Rows, d.Pager = web.Paginate(c, rows, 40)
	return c.Render("products", "Products", d)
}

type productForm struct {
	F         *web.Form
	New       bool
	Back      string
	Groups    []web.Option
	Allergens []domain.Allergen
}

// Field names the checkbox of an allergen.
func (productForm) Field(id int64) string { return path("a%d", id) }

func (h *handler) productForm(f *web.Form, id int64) (productForm, error) {
	d := productForm{F: f, New: id == 0, Back: backTo("/products", id)}
	groups, err := h.svc.Groups(true)
	if d.Groups, err = options(groups, err, func(g domain.Group) int64 { return g.ID }, domain.Group.Label); err != nil {
		return d, err
	}
	d.Allergens, err = h.svc.Allergens(true)
	return d, err
}

func (h *handler) productNew(c *web.Ctx) error {
	d, err := h.productForm(web.NewForm(map[string]string{"unit": "kg"}), 0)
	if err != nil {
		return err
	}
	return c.Render("product_form", "Add product", d)
}

func (h *handler) productEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	p, err := h.svc.Product(id)
	if err != nil {
		return err
	}
	f := web.NewForm(map[string]string{"code": p.Code, "name": p.Name, "unit": p.Unit, "shade": web.FormatFloat(p.Shade), "active": web.Checked(p.Active)})
	if p.GroupID != 0 {
		f.Values.Set("group_id", web.IDString(p.GroupID))
	}
	for _, a := range p.Allergens {
		f.Values.Set(productForm{}.Field(a), "on")
	}
	d, err := h.productForm(f, id)
	if err != nil {
		return err
	}
	return c.Render("product_form", "Edit product", d)
}

func (h *handler) productSave(c *web.Ctx) error {
	id, err := editID(c)
	if err != nil {
		return err
	}
	f := c.Form()
	d, err := h.productForm(f, id)
	if err != nil {
		return err
	}
	p := domain.Product{Code: f.Text("code", "Code", 30, true), Name: f.Text("name", "Name", 80, true), Unit: f.Text("unit", "Unit", 15, true), GroupID: f.ID("group_id", "Group", false), Shade: f.Float("shade", "Shade", 0, 100, false), Active: id == 0 || f.Bool("active")}
	p.ID = id
	for _, a := range d.Allergens {
		if f.Bool(d.Field(a.ID)) {
			p.Allergens = append(p.Allergens, a.ID)
		}
	}
	return saved(c, f, "product_form", title(id, "product"), d, func(id int64) string { return path("/products/%d", id) }, func() (int64, error) { return h.svc.SaveProduct(c.Actor(), p) })
}

func (h *handler) productShow(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.ProductDetail(id)
	if err != nil {
		return err
	}
	lines, err := h.lineOptions(true)
	if err != nil {
		return err
	}
	v.Orders = v.Orders[:min(15, len(v.Orders))]
	return c.Render("product", "Product "+v.Code, struct {
		domain.ProductView
		F     *web.Form
		Lines []web.Option
	}{v, web.NewForm(nil), lines})
}

func (h *handler) rateSet(c *web.Ctx) error {
	return change(c, "/products/%d", "Speed saved.", func(id int64, f *web.Form) error {
		r := domain.Rate{ProductID: id, LineID: f.ID("line_id", "Line", true), PerHour: f.Float("per_hour", "Speed", 0, 1e9, true)}
		if !f.OK() {
			return formFault(f)
		}
		return h.svc.SetRate(c.Actor(), r)
	})
}

// Cleaning rules.

type rulesPage struct {
	show
	domain.RulesView
	F                          *web.Form
	P                          *web.Form
	Options, Products, GroupsO []web.Option
}

func (h *handler) rulesData(f *web.Form) (rulesPage, error) {
	d := rulesPage{F: f, P: web.NewForm(nil)}
	var err error
	if d.RulesView, err = h.svc.RulesDetail(); err != nil {
		return d, err
	}
	if f == nil {
		r := d.Rules
		d.F = web.NewForm(map[string]string{"site": r.Site, "currency": r.Currency, "shade_step": web.FormatFloat(r.ShadeStep), "late_weight": web.FormatFloat(r.LateWeight)})
		for k, id := range map[string]int64{"allergen": r.Allergen, "group": r.Group, "lighter": r.Lighter, "darker": r.Darker, "product": r.Product} {
			if id != 0 {
				d.F.Values.Set(k, web.IDString(id))
			}
		}
	}
	if d.Options, err = h.levelOptions(); err != nil {
		return d, err
	}
	if d.Products, err = h.productOptions(true); err != nil {
		return d, err
	}
	groups, err := h.svc.Groups(true)
	d.GroupsO, err = options(groups, err, func(g domain.Group) int64 { return g.ID }, domain.Group.Label)
	return d, err
}

func (h *handler) rules(c *web.Ctx) error {
	d, err := h.rulesData(nil)
	if err != nil {
		return err
	}
	return c.Render("rules", "Cleaning rules", d)
}

func (h *handler) rulesSave(c *web.Ctx) error {
	f := c.Form()
	r := domain.Rules{Site: f.Text("site", "Site", 100, true), Currency: f.Text("currency", "Currency", 5, true), Allergen: f.ID("allergen", "Allergen", false), Group: f.ID("group", "Group", false), Lighter: f.ID("lighter", "Lighter", false),
		Darker: f.ID("darker", "Darker", false), Product: f.ID("product", "Other product", false), ShadeStep: f.Float("shade_step", "Shade step", 0, 100, false), LateWeight: f.Float("late_weight", "Delay", 0, 10000, true)}
	d, err := h.rulesData(f)
	if err != nil {
		return err
	}
	return saved(c, f, "rules", "Cleaning rules", d, func(int64) string { return "/rules" }, func() (int64, error) { return 0, h.svc.SaveRules(c.Actor(), r) })
}

func (h *handler) pairAdd(c *web.Ctx) error {
	f := c.Form()
	p := domain.Pair{FromProduct: f.ID("from_product", "From product", false), FromGroup: f.ID("from_group", "From group", false), ToProduct: f.ID("to_product", "To product", false), ToGroup: f.ID("to_group", "To group", false),
		LevelID: f.ID("level_id", "Cleaning", false), Forbidden: f.Bool("forbidden"), Reason: f.Text("reason", "Reason", 200, true)}
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.AddPair(c.Actor(), p); err != nil {
		return err
	}
	return c.Redirect("/rules#exceptions", "ok", "Exception saved.")
}

func (h *handler) pairRemove(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := h.svc.RemovePair(c.Actor(), id); err != nil {
		return err
	}
	return c.Redirect("/rules", "ok", "Exception removed.")
}

func (h *handler) levelNew(c *web.Ctx) error {
	return c.Render("level_form", "Add cleaning", recordForm{F: web.NewForm(nil), New: true, Back: "/rules"})
}

func (h *handler) levelEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	l, err := h.svc.Level(id)
	if err != nil {
		return err
	}
	return c.Render("level_form", "Edit cleaning", recordForm{F: web.NewForm(map[string]string{"code": l.Code, "name": l.Name, "rank": strconv.Itoa(l.Rank), "minutes": web.FormatFloat(l.Minutes), "cost": optional(l.Cost), "verify": web.Checked(l.Verify), "steps": l.Steps, "active": web.Checked(l.Active)}), Back: "/rules"})
}

func (h *handler) levelSave(c *web.Ctx) error {
	id, err := editID(c)
	if err != nil {
		return err
	}
	f := c.Form()
	l := domain.Level{Code: f.Text("code", "Code", 30, true), Name: f.Text("name", "Name", 80, true), Rank: int(f.Int("rank", "Rank", 1, 99, true)), Minutes: f.Float("minutes", "Minutes", 0.5, 4320, true), Cost: f.Float("cost", "Cost", 0, 1e7, false), Verify: f.Bool("verify"), Steps: f.Text("steps", "Steps", 2000, false), Active: id == 0 || f.Bool("active")}
	l.ID = id
	return saved(c, f, "level_form", title(id, "cleaning"), recordForm{F: f, New: id == 0, Back: "/rules"}, func(int64) string { return "/rules" }, func() (int64, error) { return h.svc.SaveLevel(c.Actor(), l) })
}

// Allergens and groups have the same small form.

func (h *handler) nameForm(c *web.Ctx, what string, get func(id int64) (code, name string, active bool, err error)) error {
	id, err := editID(c)
	if err != nil {
		return err
	}
	f := web.NewForm(nil)
	if id != 0 {
		code, name, active, err := get(id)
		if err != nil {
			return err
		}
		f = web.NewForm(map[string]string{"code": code, "name": name, "active": web.Checked(active)})
	}
	return c.Render("name_form", title(id, what), recordForm{F: f, New: id == 0, Back: "/rules", What: what})
}

func nameSave(c *web.Ctx, what string, save func(id int64, code, name string, active bool) (int64, error)) error {
	id, err := editID(c)
	if err != nil {
		return err
	}
	f := c.Form()
	code, name, active := f.Text("code", "Code", 30, true), f.Text("name", "Name", 80, true), id == 0 || f.Bool("active")
	return saved(c, f, "name_form", title(id, what), recordForm{F: f, New: id == 0, Back: "/rules", What: what}, func(int64) string { return "/rules" }, func() (int64, error) { return save(id, code, name, active) })
}

func (h *handler) allergenForm(c *web.Ctx) error {
	return h.nameForm(c, "allergen", func(id int64) (string, string, bool, error) {
		a, err := h.svc.Allergen(id)
		return a.Code, a.Name, a.Active, err
	})
}

func (h *handler) allergenSave(c *web.Ctx) error {
	return nameSave(c, "allergen", func(id int64, code, name string, active bool) (int64, error) {
		a := domain.Allergen{Code: code, Name: name, Active: active}
		a.ID = id
		return h.svc.SaveAllergen(c.Actor(), a)
	})
}

func (h *handler) groupForm(c *web.Ctx) error {
	return h.nameForm(c, "group", func(id int64) (string, string, bool, error) {
		a, err := h.svc.Group(id)
		return a.Code, a.Name, a.Active, err
	})
}

func (h *handler) groupSave(c *web.Ctx) error {
	return nameSave(c, "group", func(id int64, code, name string, active bool) (int64, error) {
		a := domain.Group{Code: code, Name: name, Active: active}
		a.ID = id
		return h.svc.SaveGroup(c.Actor(), a)
	})
}

type matrixPage struct {
	show
	F      *web.Form
	Lines  []web.Option
	Levels []domain.Level
	M      domain.Matrix
}

// Deep is the strength of the colour of a cleaning, in percent.
func (d matrixPage) Deep(l *domain.Level) int {
	n := 0
	for _, x := range d.Levels {
		if x.Rank <= l.Rank {
			n++
		}
	}
	return 60 * n / max(1, len(d.Levels))
}

func (h *handler) matrix(c *web.Ctx) error {
	d := matrixPage{F: web.NewForm(map[string]string{"line": c.Query("line")})}
	var err error
	if d.Lines, err = h.lineOptions(false); err != nil {
		return err
	}
	line := d.F.ID("line", "Line", false)
	if !d.F.OK() {
		return formFault(d.F)
	}
	if d.Levels, err = h.svc.Levels(true); err != nil {
		return err
	}
	if d.M, err = h.svc.MatrixFor(line); err != nil {
		return err
	}
	return c.Render("matrix", "From-to matrix", d)
}
