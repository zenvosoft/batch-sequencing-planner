// Package domain holds the records and the rules of the run sequence.
package domain

import (
	"math"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/batch-sequencing-planner/internal/platform/store"
)

// Level is a kind of cleaning. A higher rank is more thorough and includes
// everything that a lower rank achieves.
type Level struct {
	store.Meta
	Code    string  `json:"code"`
	Name    string  `json:"name"`
	Rank    int     `json:"rank"`
	Minutes float64 `json:"minutes"`
	Cost    float64 `json:"cost"`   // water, chemicals and tests for one cleaning
	Verify  bool    `json:"verify"` // a second person must release the line
	Steps   string  `json:"steps"`
	Active  bool    `json:"active"`
}

// Label is code and name.
func (l Level) Label() string { return label(l.Code, l.Name) }

// Rules say what a change of product asks for. A level of 0 means nothing.
type Rules struct {
	store.Meta
	Site       string  `json:"site"`
	Currency   string  `json:"currency"`
	Allergen   int64   `json:"allergen"`    // the old product has an allergen that the new one has not
	Group      int64   `json:"group"`       // the products are of different groups
	Lighter    int64   `json:"lighter"`     // the new product is lighter
	Darker     int64   `json:"darker"`      // the new product is darker
	ShadeStep  float64 `json:"shade_step"`  // smaller differences do not count
	Product    int64   `json:"product"`     // any other change of product
	LateWeight float64 `json:"late_weight"` // minutes of cleaning that one hour of delay is worth
}

// DefaultRules apply until the rules are saved once.
func DefaultRules() Rules { return Rules{Site: "Site", Currency: "EUR", LateWeight: 60} }

// Allergen is something that must not be carried over.
type Allergen struct {
	store.Meta
	Code   string `json:"code"`
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

// Label is code and name.
func (a Allergen) Label() string { return label(a.Code, a.Name) }

// Group is a family of products, such as organic or sugar-free.
type Group struct {
	store.Meta
	Code   string `json:"code"`
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

// Label is code and name.
func (g Group) Label() string { return label(g.Code, g.Name) }

// Product is something that is made in runs.
type Product struct {
	store.Meta
	Code      string  `json:"code"`
	Name      string  `json:"name"`
	Unit      string  `json:"unit"`
	GroupID   int64   `json:"group_id"`
	Shade     float64 `json:"shade"` // 0 is the lightest or mildest, 100 the darkest or strongest
	Allergens []int64 `json:"allergens"`
	Active    bool    `json:"active"`
}

// Label is code and name.
func (p Product) Label() string { return label(p.Code, p.Name) }

// Depth is the shade from 0 to 1, for the coloured dot in the list.
func (p Product) Depth() string { return strconv.FormatFloat(p.Shade/100, 'f', 2, 64) }

// Has tells whether the product contains an allergen.
func (p Product) Has(allergen int64) bool {
	for _, a := range p.Allergens {
		if a == allergen {
			return true
		}
	}
	return false
}

// Pair is an exception for one change. A zero means any product or group.
type Pair struct {
	store.Meta
	FromProduct int64  `json:"from_product"`
	FromGroup   int64  `json:"from_group"`
	ToProduct   int64  `json:"to_product"`
	ToGroup     int64  `json:"to_group"`
	LevelID     int64  `json:"level_id"` // 0 = no cleaning
	Forbidden   bool   `json:"forbidden"`
	Reason      string `json:"reason"`
	By          string `json:"by"`
}

// Line is a machine or a filling line.
type Line struct {
	store.Meta
	Code       string  `json:"code"`
	Name       string  `json:"name"`
	Days       string  `json:"days"`   // working days, 1 = Monday to 7 = Sunday
	From       int     `json:"from"`   // start of work, minutes after midnight
	To         int     `json:"to"`     // end of work; not after From means the next day
	Factor     float64 `json:"factor"` // cleaning time on this line in percent of the standard
	MaxHours   float64 `json:"max_hours"`
	LimitLevel int64   `json:"limit_level"` // cleaning that is due after MaxHours of running
	Active     bool    `json:"active"`

	// State of the line, kept up to date by runs and cleanings.
	LastProduct int64   `json:"last_product"` // 0 = not known
	Since       float64 `json:"since"`        // minutes run since the limit cleaning
	Runs        int     `json:"runs"`         // number of runs started, to tell which cleanings came after the last one
	Running     int64   `json:"running"`      // order that is on the line now
}

// Label is code and name.
func (l Line) Label() string { return label(l.Code, l.Name) }

// Hours is the working time as text.
func (l Line) Hours() string {
	var days []string
	for _, d := range l.Days {
		days = append(days, [...]string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}[d-'1'])
	}
	if l.From == l.To {
		return strings.Join(days, " ") + ", 24 hours from " + HourText(l.From)
	}
	return strings.Join(days, " ") + ", " + HourText(l.From) + " to " + HourText(l.To)
}

// Closure is a time in which a line does not work.
type Closure struct {
	store.Meta
	LineID int64     `json:"line_id"`
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Reason string    `json:"reason"`
}

// Rate is how fast a line makes a product. Without a rate it cannot.
type Rate struct {
	store.Meta
	LineID    int64   `json:"line_id"`
	ProductID int64   `json:"product_id"`
	PerHour   float64 `json:"per_hour"`
}

// States of an order.
const (
	StateWaiting   = "waiting" // not on a line yet
	StatePlanned   = "planned"
	StateRunning   = "running"
	StateDone      = "done"
	StateCancelled = "cancelled"
)

// Order is one run of one product.
type Order struct {
	store.Meta
	Number    string    `json:"number"`
	ProductID int64     `json:"product_id"`
	Qty       float64   `json:"qty"`
	Due       time.Time `json:"due"`
	Ready     time.Time `json:"ready"` // earliest start, zero = at once
	Note      string    `json:"note"`
	State     string    `json:"state"`
	LineID    int64     `json:"line_id"`
	Position  int       `json:"position"`
	Frozen    bool      `json:"frozen"` // keeps its place
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	Made      float64   `json:"made"`
	Before    LineState `json:"before"` // state of the line before the start, to take a start back
	Why       string    `json:"why"`    // reason of a cancellation
}

// LineState is the part of a line that a run changes.
type LineState struct {
	LastProduct int64   `json:"last_product"`
	Since       float64 `json:"since"`
}

// Results of the release after a cleaning.
const (
	CheckNone   = ""       // no second person needed
	CheckOpen   = "open"   // waits for the release
	CheckPassed = "passed" // released
	CheckFailed = "failed" // clean again
)

// Cleaning is one cleaning that was done.
type Cleaning struct {
	store.Meta
	LineID   int64     `json:"line_id"`
	LevelID  int64     `json:"level_id"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	Standard float64   `json:"standard"` // planned minutes on this line
	Cost     float64   `json:"cost"`
	After    int       `json:"after"` // Line.Runs at the time
	Note     string    `json:"note"`
	By       string    `json:"by"`
	Check    string    `json:"check"`
	CheckBy  string    `json:"check_by"`
	CheckAt  time.Time `json:"check_at"`
	CheckFor string    `json:"check_for"` // test result or remark
}

// Minutes is how long the cleaning took.
func (c Cleaning) Minutes() float64 { return c.End.Sub(c.Start).Minutes() }

// Saving notes what a new order of the runs was expected to save.
type Saving struct {
	store.Meta
	LineID        int64   `json:"line_id"`
	Runs          int     `json:"runs"`
	CleanBefore   float64 `json:"clean_before"`
	CleanAfter    float64 `json:"clean_after"`
	LateBefore    float64 `json:"late_before"`
	LateAfter     float64 `json:"late_after"`
	By            string  `json:"by"`
	ChosenVariant string  `json:"chosen_variant"`
}

func label(code, name string) string {
	if same(code, name) {
		return name
	}
	return code + " " + name
}

func num(v float64) string { return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64) }

func same(a, b string) bool { return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b)) }

func now() time.Time { return time.Now().UTC().Truncate(time.Second) }

func clock(t time.Time) string { return t.Local().Format("2 Jan 2006 15:04") }

// Span shows minutes as hours and minutes, and as days from 72 hours on.
func Span(minutes float64) string {
	m := int(math.Round(minutes))
	sign := ""
	if m < 0 {
		sign, m = "-", -m
	}
	if m >= 72*60 {
		h := (m + 30) / 60
		return strings.TrimSuffix(sign+strconv.Itoa(h/24)+" days "+strconv.Itoa(h%24)+" h", " 0 h")
	}
	if m < 60 {
		return sign + strconv.Itoa(m) + " min"
	}
	if m%60 == 0 {
		return sign + strconv.Itoa(m/60) + " h"
	}
	return sign + strconv.Itoa(m/60) + " h " + strconv.Itoa(m%60) + " min"
}

func ratio(a, b float64) float64 {
	if b == 0 {
		return 0
	}
	return a / b
}
