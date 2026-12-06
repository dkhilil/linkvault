package search

import (
	"strconv"
	"time"
)

// parseDate reads the dates before: and after: take as JavaScript's
// Date.parse read them for Meilisearch: ISO 8601 dates (YYYY, YYYY-MM,
// YYYY-MM-DD, in UTC) and date-times (date, "T" or a space, HH:mm, optional
// :ss and fraction, optional Z or ±HH:mm / ±HHmm offset, local time in loc
// without one). V8 also guesses at free-form text ("March 5, 2024",
// "2024/03/05"); those are ignored here, as invalid dates always were. Like
// V8, a day past the month's end rolls over (2024-02-30 is March 1), 24:00
// is the next midnight, and digits beyond milliseconds are dropped.
func parseDate(s string, loc *time.Location) (time.Time, bool) {
	p := dateParser{s: s}
	year, ok := p.digits(4)
	if !ok {
		return time.Time{}, false
	}
	month, day := 1, 1
	if p.skip('-') {
		if month, ok = p.digits(2); !ok || month < 1 || month > 12 {
			return time.Time{}, false
		}
		if p.skip('-') {
			if day, ok = p.digits(2); !ok || day < 1 || day > 31 {
				return time.Time{}, false
			}
		}
	}
	if p.done() || ((p.skip('Z') || p.skip('z')) && p.done()) {
		return time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC), true
	}
	if !p.skip('T') && !p.skip('t') && !p.skip(' ') {
		return time.Time{}, false
	}

	hour, ok := p.digits(2)
	if !ok || !p.skip(':') {
		return time.Time{}, false
	}
	minute, ok := p.digits(2)
	if !ok {
		return time.Time{}, false
	}
	second, milli := 0, 0
	if p.skip(':') {
		if second, ok = p.digits(2); !ok {
			return time.Time{}, false
		}
		if p.skip('.') {
			if milli, ok = p.fraction(); !ok {
				return time.Time{}, false
			}
		}
	}
	if minute > 59 || second > 59 || hour > 24 || (hour == 24 && (minute != 0 || second != 0 || milli != 0)) {
		return time.Time{}, false
	}

	zone := loc
	switch {
	case p.skip('Z') || p.skip('z'):
		zone = time.UTC
	case p.peek('+') || p.peek('-'):
		sign := 1
		if p.skip('-') {
			sign = -1
		} else {
			p.skip('+')
		}
		offsetHour, ok := p.digits(2)
		if !ok {
			return time.Time{}, false
		}
		p.skip(':')
		offsetMinute, ok := p.digits(2)
		if !ok || offsetHour > 23 || offsetMinute > 59 {
			return time.Time{}, false
		}
		zone = time.FixedZone("", sign*(offsetHour*3600+offsetMinute*60))
	}
	if !p.done() {
		return time.Time{}, false
	}
	return time.Date(year, time.Month(month), day, hour, minute, second, milli*int(time.Millisecond), zone), true
}

type dateParser struct {
	s string
	i int
}

func (p *dateParser) done() bool { return p.i == len(p.s) }

func (p *dateParser) peek(c byte) bool { return p.i < len(p.s) && p.s[p.i] == c }

func (p *dateParser) skip(c byte) bool {
	if p.peek(c) {
		p.i++
		return true
	}
	return false
}

// digits reads exactly n decimal digits.
func (p *dateParser) digits(n int) (int, bool) {
	if p.i+n > len(p.s) {
		return 0, false
	}
	for _, c := range []byte(p.s[p.i : p.i+n]) {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	v, _ := strconv.Atoi(p.s[p.i : p.i+n])
	p.i += n
	return v, true
}

// fraction reads one or more digits of a second as milliseconds.
func (p *dateParser) fraction() (int, bool) {
	start := p.i
	milli := 0
	for p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9' {
		if p.i-start < 3 {
			milli = milli*10 + int(p.s[p.i]-'0')
		}
		p.i++
	}
	for n := p.i - start; n < 3; n++ {
		milli *= 10
	}
	return milli, p.i > start
}
