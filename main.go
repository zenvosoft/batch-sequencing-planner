// Command batch-sequencing-planner puts production runs in an order that
// needs little cleaning, weighed against the due dates.
package main

import (
	"log"

	"zenvosoft.com/batch-sequencing-planner/internal/domain"
	"zenvosoft.com/batch-sequencing-planner/internal/handlers"
	"zenvosoft.com/batch-sequencing-planner/internal/platform/auth"
	"zenvosoft.com/batch-sequencing-planner/internal/platform/web"
	"zenvosoft.com/batch-sequencing-planner/ui"
)

func main() {
	app, err := web.New(web.Config{
		Name:    "Batch Sequencing",
		Tagline: "Order runs to cut cleaning time",
		Accent:  "#1f6f54",
		Port:    8075,
		RoleNames: map[string]string{
			auth.Viewer:     "Viewer",
			auth.Operator:   "Line operator",
			auth.Supervisor: "Planner",
		},
		Nav: []web.NavItem{
			{Label: "Board", Path: "/dashboard", Role: auth.Viewer},
			{Label: "Orders", Path: "/orders", Role: auth.Viewer},
			{Label: "Lines", Path: "/lines", Role: auth.Viewer},
			{Label: "Cleaning report", Path: "/report", Role: auth.Viewer},
			{Label: "Import orders", Path: "/import", Role: auth.Supervisor},
			{Label: "Products", Path: "/products", Role: auth.Viewer},
			{Label: "Cleaning rules", Path: "/rules", Role: auth.Viewer},
			{Label: "From-to matrix", Path: "/matrix", Role: auth.Viewer},
		},
		Templates: ui.Templates,
		Static:    ui.Static,
	})
	if err != nil {
		log.Fatal(err)
	}
	svc := domain.New(app.DB, app.Audit)
	handlers.Register(app, svc)
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
