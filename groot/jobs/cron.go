package jobs

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Cron is a parsed cron expression, the subset of croner's syntax groot's
// schedules use:
//
//	[second] minute hour day-of-month month day-of-week
//
// Five fields (seconds fire at 0) or six (seconds first). Each field takes
// `*`, `?`, numbers, ranges `a-b`, steps `*/n`, `a/n`, `a-b/n` and lists
// `a,b`. Months take JAN–DEC and weekdays SUN–SAT (0 or 7 is Sunday).
// Day-of-month takes `L` (the last day); day-of-week takes `5L` (the last
// Friday) and `5#2` (the second Friday). @yearly, @annually, @monthly,
// @weekly, @daily, @midnight and @hourly are aliases. When both the
// day-of-month and day-of-week are restricted a day matches either (the
// classic Vixie cron rule, croner's default); otherwise it must match both.
type Cron struct {
	expr                         string
	sec, min, hour, dom, mon     uint64 // bit n set: value n matches
	dow                          uint8  // bit 0 = Sunday
	lastDOM                      bool   // `L` in day-of-month
	nthDOW                       [7]uint8
	domRestricted, dowRestricted bool
}

// nthDOW bits: bit k (1..5) = the k-th weekday of the month; bit 6 = the last.
const lastWeekday = 6

var cronAliases = map[string]string{
	"@yearly":   "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
	"@monthly":  "0 0 1 * *",
	"@weekly":   "0 0 * * 0",
	"@daily":    "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@hourly":   "0 * * * *",
}

var monthNames = map[string]int{
	"JAN": 1, "FEB": 2, "MAR": 3, "APR": 4, "MAY": 5, "JUN": 6,
	"JUL": 7, "AUG": 8, "SEP": 9, "OCT": 10, "NOV": 11, "DEC": 12,
}

var dayNames = map[string]int{"SUN": 0, "MON": 1, "TUE": 2, "WED": 3, "THU": 4, "FRI": 5, "SAT": 6}

// ParseCron parses a cron expression.
func ParseCron(expr string) (*Cron, error) {
	src := strings.TrimSpace(expr)
	if alias, ok := cronAliases[strings.ToLower(src)]; ok {
		src = alias
	}
	fields := strings.Fields(src)
	switch len(fields) {
	case 5:
		fields = append([]string{"0"}, fields...)
	case 6:
	default:
		return nil, fmt.Errorf("%q has %d fields; five or six space-separated fields are required", expr, len(fields))
	}
	c := &Cron{expr: expr}
	var err error
	if c.sec, err = parseField(fields[0], "second", 0, 59, nil); err != nil {
		return nil, err
	}
	if c.min, err = parseField(fields[1], "minute", 0, 59, nil); err != nil {
		return nil, err
	}
	if c.hour, err = parseField(fields[2], "hour", 0, 23, nil); err != nil {
		return nil, err
	}
	if err = c.parseDOM(fields[3]); err != nil {
		return nil, err
	}
	if c.mon, err = parseField(fields[4], "month", 1, 12, monthNames); err != nil {
		return nil, err
	}
	if err = c.parseDOW(fields[5]); err != nil {
		return nil, err
	}
	return c, nil
}

// String returns the expression as it was given.
func (c *Cron) String() string { return c.expr }

func isWildcard(f string) bool { return f == "*" || f == "?" }

func (c *Cron) parseDOM(f string) error {
	c.domRestricted = !isWildcard(f)
	var rest []string
	for _, part := range strings.Split(f, ",") {
		if strings.EqualFold(part, "L") {
			c.lastDOM = true
			continue
		}
		rest = append(rest, part)
	}
	if len(rest) == 0 {
		return nil
	}
	bits, err := parseField(strings.Join(rest, ","), "day-of-month", 1, 31, nil)
	c.dom = bits
	return err
}

func (c *Cron) parseDOW(f string) error {
	c.dowRestricted = !isWildcard(f)
	var rest []string
	for _, part := range strings.Split(f, ",") {
		upper := strings.ToUpper(part)
		switch {
		case strings.Contains(upper, "#"):
			day, nth, _ := strings.Cut(upper, "#")
			d, err := fieldValue(day, "day-of-week", 0, 7, dayNames)
			if err != nil {
				return err
			}
			n, err := strconv.Atoi(nth)
			if err != nil || n < 1 || n > 5 {
				return fmt.Errorf("day-of-week %q: the number after # must be 1 to 5", part)
			}
			c.nthDOW[d%7] |= 1 << n
		case len(upper) > 1 && strings.HasSuffix(upper, "L"):
			d, err := fieldValue(strings.TrimSuffix(upper, "L"), "day-of-week", 0, 7, dayNames)
			if err != nil {
				return err
			}
			c.nthDOW[d%7] |= 1 << lastWeekday
		default:
			rest = append(rest, part)
		}
	}
	if len(rest) == 0 {
		return nil
	}
	bits, err := parseField(strings.Join(rest, ","), "day-of-week", 0, 7, dayNames)
	if bits&(1<<7) != 0 {
		bits |= 1 // 7 is Sunday too
	}
	c.dow = uint8(bits & 0x7f)
	return err
}

func fieldValue(s, name string, lo, hi int, names map[string]int) (int, error) {
	if v, ok := names[strings.ToUpper(s)]; ok {
		return v, nil
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("%s: %q is not a number", name, s)
	}
	if v < lo || v > hi {
		return 0, fmt.Errorf("%s: %d is out of range %d-%d", name, v, lo, hi)
	}
	return v, nil
}

// parseField turns one field into a bit set over lo..hi.
func parseField(f, name string, lo, hi int, names map[string]int) (uint64, error) {
	if f == "" {
		return 0, fmt.Errorf("%s: empty field", name)
	}
	var bits uint64
	for _, part := range strings.Split(f, ",") {
		rng, stepStr, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepStr)
			if err != nil || n < 1 {
				return 0, fmt.Errorf("%s: step %q must be a positive number", name, stepStr)
			}
			step = n
		}
		var from, to int
		switch {
		case isWildcard(rng):
			from, to = lo, hi
		case strings.Contains(rng, "-"):
			a, b, _ := strings.Cut(rng, "-")
			var err error
			if from, err = fieldValue(a, name, lo, hi, names); err != nil {
				return 0, err
			}
			if to, err = fieldValue(b, name, lo, hi, names); err != nil {
				return 0, err
			}
			if from > to {
				return 0, fmt.Errorf("%s: range %q runs backwards", name, rng)
			}
		default:
			v, err := fieldValue(rng, name, lo, hi, names)
			if err != nil {
				return 0, err
			}
			from, to = v, v
			if hasStep {
				to = hi
			}
		}
		for v := from; v <= to; v += step {
			bits |= 1 << v
		}
	}
	return bits, nil
}

func has(bits uint64, v int) bool { return bits&(1<<v) != 0 }

func daysIn(y int, m time.Month) int { return time.Date(y, m+1, 0, 0, 0, 0, 0, time.UTC).Day() }

func (c *Cron) dayMatches(y int, m time.Month, d int) bool {
	last := daysIn(y, m)
	domOK := has(c.dom, d) || (c.lastDOM && d == last)
	wd := time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Weekday()
	nth := c.nthDOW[wd]
	dowOK := c.dow&(1<<wd) != 0 ||
		nth&(1<<((d-1)/7+1)) != 0 ||
		(nth&(1<<lastWeekday) != 0 && d+7 > last)
	switch {
	case c.domRestricted && c.dowRestricted:
		return domOK || dowOK
	case c.domRestricted:
		return domOK
	case c.dowRestricted:
		return dowOK
	}
	return true
}

// cronHorizon bounds the search: a pattern that has not fired in this many
// years (February 30th) never fires.
const cronHorizon = 30

// Next returns the first time after from (strictly) that the expression
// matches, in from's location, and false when it never fires.
func (c *Cron) Next(from time.Time) (time.Time, bool) {
	loc := from.Location()
	t := from.Truncate(time.Second).Add(time.Second)
	limit := from.AddDate(cronHorizon, 0, 0)
	// advance moves to next, or by step when the wall clock did not move
	// forward (a daylight-saving change).
	advance := func(next time.Time, step time.Duration) time.Time {
		if !next.After(t) {
			return t.Add(step)
		}
		return next
	}
	for t.Before(limit) {
		y, mo, d := t.Date()
		h, mi, s := t.Clock()
		switch {
		case !has(c.mon, int(mo)):
			t = advance(time.Date(y, mo+1, 1, 0, 0, 0, 0, loc), 24*time.Hour)
		case !c.dayMatches(y, mo, d):
			t = advance(time.Date(y, mo, d+1, 0, 0, 0, 0, loc), time.Hour)
		case !has(c.hour, h):
			t = advance(time.Date(y, mo, d, h+1, 0, 0, 0, loc), time.Hour)
		case !has(c.min, mi):
			t = advance(time.Date(y, mo, d, h, mi+1, 0, 0, loc), time.Minute)
		case !has(c.sec, s):
			t = advance(time.Date(y, mo, d, h, mi, s+1, 0, loc), time.Second)
		default:
			return t, true
		}
	}
	return time.Time{}, false
}

// NextCronRun is groot's nextCronRun: the next fire of expr after from in
// timezone (an IANA name; "" is the process's local zone).
func NextCronRun(expr string, from time.Time, timezone string) (time.Time, bool, error) {
	c, err := ParseCron(expr)
	if err != nil {
		return time.Time{}, false, err
	}
	loc, err := loadLocation(timezone)
	if err != nil {
		return time.Time{}, false, err
	}
	next, ok := c.Next(from.In(loc))
	return next, ok, nil
}

func loadLocation(name string) (*time.Location, error) {
	if name == "" {
		return time.Local, nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("invalid time zone %q", name)
	}
	return loc, nil
}
