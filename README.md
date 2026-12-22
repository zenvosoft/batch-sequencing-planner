# Batch Sequencing Planner

A web application that puts production runs in an order that needs little cleaning, weighed against the due dates. You describe what each change of product needs: nothing, a rinse, a wash or a full allergen clean. The planner builds a timetable for every line, looks for a better order, and keeps a record of the cleanings that were done and released.

**Status:** compiled with Go 1.27.5 and checked on Windows on 22 December 2026 by an automated run through its pages, forms and API with test data, and by unit tests for the cleaning rules, the working calendar, the timetable and the search. It has not been used in production and was not connected to a machine, an ERP system or a cleaning system. See [Limits](#limits).

## Features

- Cleanings with a rank, standard time, cost, steps for the operator and an optional release by a second person
- Rules by allergen, product group and shade or strength, with exceptions for single products or groups and changes that are not allowed
- From-to matrix of all products, for the plant or for one line
- Lines with working days, shift times, closed times, a cleaning factor and a longest running time without cleaning
- Orders with quantity, due time and earliest start, typed in, imported from CSV or sent through the API
- Planning of an order on the line and at the place where it adds the least cleaning and delay
- Comparison of four orders of the same runs: suggested, plan of today, by due time, and least cleaning
- Moving by hand, and freezing of the first runs
- Start and finish of runs. A run cannot start before the cleaning it needs is done and released
- Board with a timetable of all lines, late runs and possible savings
- Report on cleaning time, share of cleaning, planned against real time, cost and changed orders, with CSV export
- History of every change

<!-- included -->
## Included in the application

- Setup page that creates the first administrator with a one-time code from the console
- Users with four roles, password change and an administrator page to manage them
- API tokens with their own role, which can be revoked at any time
- Audit trail of changes, with who, when and what
- Download of a backup of all records from the browser
- Pages that adapt to phones, tablets and wide screens, and a print layout
- One program file with all pages inside: no database server, no Node.js, no Docker, no third-party packages
<!-- /included -->

## Run

You need Go 1.24 or later. There are no other dependencies.

```
go run .
```

Open http://localhost:8075 and create the first administrator.

| Variable | Meaning | Default |
| --- | --- | --- |
| `ADDR` | Address and port | `:8075` |
| `DATA_DIR` | Folder for the data | `data` |
| `TLS_CERT`, `TLS_KEY` | Certificate and key files for HTTPS | none |
| `COOKIE_SECURE` | Set to `true` behind an HTTPS proxy | `false` |

## Set up

1. Under **Cleaning rules**, add your cleanings from the lightest to the most thorough one. A cleaning must achieve everything that those with a lower rank achieve.
2. Add allergens and product groups, then choose the cleaning for each kind of change.
3. Add **Lines** with their working time.
4. Add **Products** with group, shade and allergens, and enter the speed on each line that can make them.
5. Look at the **From-to matrix** and add exceptions where a rule does not fit.
6. On the page of each line, enter the last product under *Correct the state of the line*. Until then the most thorough cleaning is planned before the first run.
7. Add or import orders, choose **Plan all waiting orders**, then **Find a better order** on each line.

## Rules and formulas

**Cleaning between two products.** All rules that apply are collected, and the cleaning with the highest rank wins:

- the old product has an allergen that the new one does not have
- the products are of different groups
- the new product is lighter, or darker, by more than the shade step
- any other change of product

The same product after itself needs no cleaning. An exception replaces these rules, but it never lowers the cleaning for an allergen. An exception for a product goes before one for a group. A cleaning that was already done counts when its rank is high enough.

**Time limit.** If the running time since the last limit cleaning plus the next run is longer than the limit of the line, the limit cleaning is planned before that run. A run that is longer than the limit on its own is marked but not divided.

**Timetable.**

```
length of a run  = quantity / speed on the line
length of a cleaning = standard time x cleaning factor of the line
delay = end of the run - due time, not below 0
```

Runs and cleanings pause while the line is closed. The plan starts now, or when the current run should end. It reaches 200 days ahead.

**Search.**

```
score = minutes of cleaning + hours of delay x weight
```

The weight says how many minutes of cleaning one hour of delay is worth. You can change it for one search. A change that is not allowed gets a very high score, so it is only planned when there is no other way, and such a run cannot be started. Up to 8 free runs, all orders are considered and the result is the best one. For 9 to 60 runs, good starting orders are improved step by step. That result is usually good, but it is not proven to be the best.

**Report.** Share of cleaning = cleaning / (cleaning + running). Running counts only working time. The saving of a changed order is the difference between two plans, not a measured saving.

## Import file

```
order,product,quantity,due,ready,note
4711,CHOC,1200,2026-05-31 14:00,,Customer 7
```

`product` is the product code. A due day without a time means the end of that day. `ready` and `note` may be empty. Semicolons with decimal commas are accepted. If one line is wrong, nothing is imported.

<!-- pages -->
## Pages

| Page | Address | Lowest role |
|---|---|---|
| Board | `/dashboard` | Viewer |
| Orders | `/orders` | Viewer |
| Lines | `/lines` | Viewer |
| Cleaning report | `/report` | Viewer |
| Import orders | `/import` | Planner |
| Products | `/products` | Viewer |
| Cleaning rules | `/rules` | Viewer |
| From-to matrix | `/matrix` | Viewer |
| Users | `/admin/users` | Administrator |
| API tokens | `/admin/tokens` | Administrator |
| Audit trail | `/admin/audit` | Administrator |
| Download backup | `/admin/backup` | Administrator |
| Public start page | `/` | none |
| Health check | `/healthz` | none |
<!-- /pages -->

## Roles

| Role | Can do |
| --- | --- |
| Viewer | See all plans, records and reports |
| Line operator | Also note and release cleanings, start and finish runs |
| Planner | Also change orders, plans, products, lines and cleaning rules, and take back a start |
| Administrator | Also manage users and API tokens and see the whole history |

Nobody can release a cleaning that they noted themselves.

## API

Create a token as administrator and send it with every request.

```
curl -H "Authorization: Bearer TOKEN" http://localhost:8075/api/v1/lines/L1/plan

curl -X POST -H "Authorization: Bearer TOKEN" -d '{"number":"4711","product":"CHOC","quantity":1200,"due":"2026-05-31T14:00:00Z","plan":true}' http://localhost:8075/api/v1/orders

curl -X POST -H "Authorization: Bearer TOKEN" -d '{}' http://localhost:8075/api/v1/orders/4711/start

curl -X POST -H "Authorization: Bearer TOKEN" -d '{"made":1180}' http://localhost:8075/api/v1/orders/4711/finish
```

`GET /api/v1/orders/{number}` returns one order. Without `at`, start and finish use the current time.

<!-- endpoints -->
### All API endpoints

| Method | Address | Lowest role |
|---|---|---|
| POST | `/api/v1/orders` | Planner |
| GET | `/api/v1/orders/{number}` | Viewer |
| POST | `/api/v1/orders/{number}/start` | Line operator |
| POST | `/api/v1/orders/{number}/finish` | Line operator |
| GET | `/api/v1/lines/{code}/plan` | Viewer |
<!-- /endpoints -->

## Limits

- This is a planning tool. It does not validate a cleaning, does not prove that a product is free of allergens, and is not a safety function. Take the cleaning rules from your own hazard study and cleaning tests, and check them against the food, pharmaceutical or other law that applies to you.
- It does not control machines or cleaning systems. Nothing stops a line that is started without the application.
- Lines are planned one by one. Shared cleaning crews, shared tanks, staff and stock are not considered, and orders are not divided between lines. The search changes the order on one line and does not move runs to another line.
- Shade is one number for each product. Products that differ in several properties need groups or exceptions.
- Working time is the same on all chosen days. Other shifts and holidays must be entered as closed times.
- All times use the time zone of the server.

<!-- zenvosoft -->
## Data and security

- Data is stored in the data folder. Every change is written to disk before it is confirmed, and replayed after a crash.
- Passwords are stored as salted PBKDF2-SHA256 hashes with 600,000 rounds. API tokens are stored as hashes only.
- Sign-in is blocked for a few minutes after repeated wrong passwords, and sessions end after 12 hours.
- Forms are protected against cross-site requests, and pages are sent with a content security policy.
- The server listens on this computer only until you change `ADDR`. Turn on HTTPS before you use it over a network.
- To restore the records, save the backup as `snapshot.json` in an empty data folder and start the application. Files that the application keeps outside its records, where it has any, must be copied separately.

## Project layout

    main.go                 settings and start
    internal/domain/        records, business rules and calculations
    internal/handlers/      pages, forms, CSV exports and JSON API
    internal/platform/      storage, sign-in, audit trail and web server
    ui/templates/           HTML pages
    ui/static/              styles

Build one program file with `go build -trimpath -o bin/ .`

## About Zenvosoft

[Zenvosoft](https://www.zenvosoft.com) provides engineering and technology services for small and medium
businesses, with 20+ years of experience in software, automation and IT projects. We start with the work
your team does today, agree on a measurable result, and hand over code and documentation your team can maintain.

**What we do**

- [AI engineering](https://www.zenvosoft.com/services/ai-solutions)
- [Factory automation](https://www.zenvosoft.com/services/factory-automation)
- [Custom software](https://www.zenvosoft.com/services/custom-software-development)
- [Business automation](https://www.zenvosoft.com/services/business-process-automation)
- [Cloud and DevOps](https://www.zenvosoft.com/services/cloud-devops)
- [Data and analytics](https://www.zenvosoft.com/services/data-engineering-analytics)
- [Managed IT and security](https://www.zenvosoft.com/services/managed-it-cybersecurity)
- [Digital platforms](https://www.zenvosoft.com/services/commerce-digital-platforms)
- [SEO, technical SEO and AEO](https://www.zenvosoft.com/services/seo-technical-seo-aeo)

## Contact

Do you want this application adapted to your site, connected to your machines or ERP, or installed for you?

- Contact page: https://www.zenvosoft.com/contact
- Email: [hello@zenvosoft.com](mailto:hello@zenvosoft.com)
- Website: https://www.zenvosoft.com

## Contributors

Designed, written and maintained by **Zenvosoft**.

Copyright 2026 Zenvosoft.
<!-- /zenvosoft -->
