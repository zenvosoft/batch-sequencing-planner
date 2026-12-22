package domain

import (
	"sort"
	"strings"
	"time"
)

// Horizon is how many days ahead the calendar of a line reaches.
const Horizon = 200

type span struct{ from, to time.Time }

// Calendar is the working time of a line.
type Calendar []span

// NewCalendar lists the working time from a moment on, without the closures.
func NewCalendar(l Line, closed []Closure, start time.Time) Calendar {
	var c Calendar
	y, m, d := start.Local().Date()
	length := l.To
	if l.To <= l.From {
		length += 24 * 60
	}
	for i := -1; i < Horizon; i++ {
		midnight := time.Date(y, m, d+i, 0, 0, 0, 0, time.Local)
		if !strings.Contains(l.Days, string(rune('0'+(int(midnight.Weekday())+6)%7+1))) {
			continue
		}
		from := time.Date(y, m, d+i, 0, l.From, 0, 0, time.Local)
		to := time.Date(y, m, d+i, 0, length, 0, 0, time.Local)
		if from.Before(start) {
			from = start
		}
		if !to.After(from) {
			continue
		}
		if n := len(c); n > 0 && !c[n-1].to.Before(from) {
			c[n-1].to = to // work goes on without a break
			continue
		}
		c = append(c, span{from, to})
	}
	for _, x := range closed {
		c = c.without(x.From, x.To)
	}
	return c
}

func (c Calendar) without(from, to time.Time) Calendar {
	var out Calendar
	for _, s := range c {
		if !s.to.After(from) || !s.from.Before(to) {
			out = append(out, s)
			continue
		}
		if s.from.Before(from) {
			out = append(out, span{s.from, from})
		}
		if s.to.After(to) {
			out = append(out, span{to, s.to})
		}
	}
	return out
}

// Work finds start and end of a job. It begins in working time and pauses
// while the line is closed. It is false when the calendar is too short.
func (c Calendar) Work(at time.Time, length time.Duration) (start, end time.Time, ok bool) {
	i := sort.Search(len(c), func(i int) bool { return c[i].to.After(at) })
	for ; i < len(c); i++ {
		from := c[i].from
		if from.Before(at) {
			from = at
		}
		if start.IsZero() {
			start = from
		}
		if have := c[i].to.Sub(from); length <= have {
			return start, from.Add(length), true
		} else {
			length -= have
		}
	}
	return start, at, false
}
