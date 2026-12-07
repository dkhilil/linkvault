package js

import (
	"math"
	"time"
	"unicode/utf16"
)

// ParseDate is `new Date(s)` in V8 (src/date/dateparser-inl.h and
// builtins-date.cc): the ES date-time format with V8's extensions (any
// number of fraction digits, offsets without a colon, lowercase t and z),
// then V8's legacy parser for the rest ("Mon, 07 Dec 2026 16:38:32 GMT",
// "+0100", "EST", "Dec 7, 2026 10:00 PM", "2026/12/07"...). A date-time
// without a zone is in loc, a date without a time UTC. ok is false for an
// Invalid Date.
func ParseDate(s string, loc *time.Location) (t time.Time, ok bool) {
	ms := dateParse(s, loc)
	if math.IsNaN(ms) {
		return time.Time{}, false
	}
	return time.UnixMilli(int64(ms)).UTC(), true
}

// TimeClip is TimeClip: NaN beyond ±8.64e15 ms, else whole milliseconds.
func TimeClip(ms float64) float64 {
	if math.IsNaN(ms) || math.Abs(ms) > 8.64e15 {
		return math.NaN()
	}
	return math.Trunc(ms) + 0
}

// IsSpace is JavaScript white space or a line terminator: what trim()
// removes and \s matches.
func IsSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xA0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

// dateParse is Date.parse(s): milliseconds since 1970, NaN when invalid.
func dateParse(s string, loc *time.Location) float64 {
	var day dayComposer
	tm := timeComposer{hourOffset: none}
	tz := tzComposer{sign: none, hour: none, minute: none}
	sc := newDateScanner(s)

	next, ok := parseES5(sc, &day, &tm, &tz)
	if !ok {
		return math.NaN()
	}
	hasReadNumber := day.index > 0
	for token := next; token.kind != tokEnd; token = sc.next() {
		switch {
		case token.kind == tokNumber:
			hasReadNumber = true
			n := token.value
			switch {
			case sc.skipSymbol(':'):
				if sc.skipSymbol(':') {
					if tm.index != 0 {
						return math.NaN()
					}
					tm.add(n)
					tm.add(0)
				} else {
					if !tm.add(n) {
						return math.NaN()
					}
					if sc.peek().isSymbol('.') {
						sc.next()
					}
				}
			case sc.skipSymbol('.') && tm.isExpecting(n):
				tm.add(n)
				if sc.peek().kind != tokNumber {
					return math.NaN()
				}
				ms := readMilliseconds(sc.next())
				if ms < 0 {
					return math.NaN()
				}
				tm.addFinal(ms)
			case tz.isExpecting(n):
				tz.minute = n
			case tm.isExpecting(n):
				tm.addFinal(n)
				// Only the end, white space, Z or a sign may follow.
				if p := sc.peek(); p.kind != tokEnd && p.kind != tokSpace && !p.isKeywordZ() && !p.isSign() {
					return math.NaN()
				}
			default:
				if !day.add(n) {
					return math.NaN()
				}
				sc.skipSymbol('-')
			}
		case token.kind == tokKeyword:
			switch {
			case token.keyword == kwAMPM && tm.index != 0:
				tm.hourOffset = token.value
			case token.keyword == kwMonth:
				day.namedMonth = token.value
				sc.skipSymbol('-')
			case token.keyword == kwZone && hasReadNumber:
				tz.set(token.value)
			default:
				// Words are allowed only before the first number, and apart
				// from it.
				if hasReadNumber || sc.peek().kind == tokNumber {
					return math.NaN()
				}
			}
		case token.isSign() && (tz.isUTC() || tm.index != 0):
			// An offset, after UTC or a time.
			tz.sign = 1
			if token.value == '-' {
				tz.sign = -1
			}
			n, length := 0, 0
			if sc.peek().kind == tokNumber {
				t := sc.next()
				n, length = t.value, t.length
			}
			hasReadNumber = true
			switch {
			case sc.peek().isSymbol(':'):
				tz.hour, tz.minute = n, none
			case length == 1 || length == 2:
				tz.hour, tz.minute = n, 0
			case length == 3 || length == 4:
				tz.hour, tz.minute = n/100, n%100
			default:
				return math.NaN()
			}
		case (token.isSign() || token.isSymbol(')')) && hasReadNumber:
			return math.NaN()
		}
	}

	var out [8]float64
	if !day.write(&out) || !tm.write(&out) || !tz.write(&out) {
		return math.NaN()
	}
	date := makeDay(out[outYear], out[outMonth], out[outDay])*msPerDay +
		out[outHour]*3600000 + out[outMinute]*60000 + out[outSecond]*1000 + out[outMillisecond]
	if math.IsNaN(date) {
		return math.NaN()
	}
	if math.IsNaN(out[outUTCOffset]) {
		if date < -maxTimeBeforeUTC || date > maxTimeBeforeUTC {
			return math.NaN()
		}
		date = localToUTC(date, loc)
	} else {
		date -= out[outUTCOffset] * 1000
		if date < -maxTime || date > maxTime {
			return math.NaN()
		}
	}
	return TimeClip(date)
}

const (
	none             = math.MaxInt32
	msPerDay         = 86400000
	maxTime          = 8.64e15
	maxTimeBeforeUTC = maxTime + 864000000
)

const (
	outYear = iota
	outMonth
	outDay
	outHour
	outMinute
	outSecond
	outMillisecond
	outUTCOffset
)

// localToUTC reads a date-time without an offset in loc.
func localToUTC(ms float64, loc *time.Location) float64 {
	wall := time.UnixMilli(int64(ms)).UTC()
	local := time.Date(wall.Year(), wall.Month(), wall.Day(), wall.Hour(), wall.Minute(), wall.Second(), wall.Nanosecond(), loc)
	return float64(local.UnixMilli())
}

// parseES5 reads the ES5 form, [+-yy]yyyy[-MM[-DD]][THH:mm[:ss[.sss]][Z|±hh:mm]].
// It returns the first token it couldn't place, for the legacy parser, or
// ok false for a string that starts out ES5 and then breaks its rules.
func parseES5(sc *dateScanner, day *dayComposer, tm *timeComposer, tz *tzComposer) (dateToken, bool) {
	switch p := sc.peek(); {
	case p.isSign():
		sign := sc.next()
		if !sc.peek().isFixedNumber(6) {
			return sign, true
		}
		year := sc.next().value
		if sign.value == '-' && year == 0 {
			return sign, true
		}
		if sign.value == '-' {
			year = -year
		}
		day.add(year)
	case p.isFixedNumber(4):
		day.add(sc.next().value)
	default:
		return sc.next(), true
	}
	if sc.skipSymbol('-') {
		if p := sc.peek(); !p.isFixedNumber(2) || !isMonth(p.value) {
			return sc.next(), true
		}
		day.add(sc.next().value)
		if sc.skipSymbol('-') {
			if p := sc.peek(); !p.isFixedNumber(2) || !isDay(p.value) {
				return sc.next(), true
			}
			day.add(sc.next().value)
		}
	}
	if p := sc.peek(); p.kind != tokKeyword || p.keyword != kwTimeSeparator {
		if p.kind != tokEnd {
			return sc.next(), true
		}
	} else {
		sc.next()
		p := sc.peek()
		if !p.isFixedNumber(2) || p.value < 0 || p.value > 24 {
			return dateToken{}, false
		}
		hourIs24 := p.value == 24
		tm.add(sc.next().value)
		if !sc.skipSymbol(':') {
			return dateToken{}, false
		}
		if p := sc.peek(); !p.isFixedNumber(2) || !isMinute(p.value) || (hourIs24 && p.value > 0) {
			return dateToken{}, false
		}
		tm.add(sc.next().value)
		if sc.skipSymbol(':') {
			if p := sc.peek(); !p.isFixedNumber(2) || !isMinute(p.value) || (hourIs24 && p.value > 0) {
				return dateToken{}, false
			}
			tm.add(sc.next().value)
			if sc.skipSymbol('.') {
				if p := sc.peek(); p.kind != tokNumber || (hourIs24 && p.value > 0) {
					return dateToken{}, false
				}
				tm.add(readMilliseconds(sc.next()))
			}
		}
		switch p := sc.peek(); {
		case p.isKeywordZ():
			sc.next()
			tz.set(0)
		case p.isSign():
			tz.sign = 1
			if sc.next().value == '-' {
				tz.sign = -1
			}
			if sc.peek().isFixedNumber(4) {
				// hhmm, without a colon
				hourMinute := sc.next().value
				hour, minute := hourMinute/100, hourMinute%100
				if !isHour(hour) || !isMinute(minute) {
					return dateToken{}, false
				}
				tz.hour, tz.minute = hour, minute
			} else {
				if p := sc.peek(); !p.isFixedNumber(2) || !isHour(p.value) {
					return dateToken{}, false
				}
				tz.hour = sc.next().value
				if !sc.skipSymbol(':') {
					return dateToken{}, false
				}
				if p := sc.peek(); !p.isFixedNumber(2) || !isMinute(p.value) {
					return dateToken{}, false
				}
				tz.minute = sc.next().value
			}
		}
		if sc.peek().kind != tokEnd {
			return dateToken{}, false
		}
	}
	// A date without a time is UTC, a date-time without an offset local.
	if tz.hour == none && tm.index == 0 {
		tz.set(0)
	}
	day.isoDate = true
	return dateToken{kind: tokEnd}, true
}

func isMonth(n int) bool  { return n >= 1 && n <= 12 }
func isDay(n int) bool    { return n >= 1 && n <= 31 }
func isHour(n int) bool   { return n >= 0 && n <= 23 }
func isMinute(n int) bool { return n >= 0 && n <= 59 }

// readMilliseconds is the first three significant digits of a fraction.
func readMilliseconds(t dateToken) int {
	number, length := t.value, t.length
	switch {
	case length == 1:
		number *= 100
	case length == 2:
		number *= 10
	case length > 3:
		if length > maxSignificantDigits {
			length = maxSignificantDigits
		}
		factor := 1
		for ; length > 3; length-- {
			factor *= 10
		}
		number /= factor
	}
	return number
}

type dayComposer struct {
	comp       [3]int
	index      int
	namedMonth int
	isoDate    bool
}

func (d *dayComposer) add(n int) bool {
	if d.index == len(d.comp) {
		return false
	}
	d.comp[d.index] = n
	d.index++
	return true
}

func (d *dayComposer) write(out *[8]float64) bool {
	if d.index < 1 {
		return false
	}
	for ; d.index < len(d.comp); d.index++ {
		d.comp[d.index] = 1
	}
	// The index is always 3 here, as in V8.
	year, month, day := 0, none, none
	if d.namedMonth == 0 {
		if d.isoDate || !isDay(d.comp[0]) {
			year, month, day = d.comp[0], d.comp[1], d.comp[2]
		} else {
			month, day, year = d.comp[0], d.comp[1], d.comp[2]
		}
	} else {
		month = d.namedMonth
		if !isDay(d.comp[0]) {
			year, day = d.comp[0], d.comp[1]
		} else {
			day, year = d.comp[0], d.comp[1]
		}
	}
	if !d.isoDate {
		if year >= 0 && year <= 49 {
			year += 2000
		} else if year >= 50 && year <= 99 {
			year += 1900
		}
	}
	if year < -(1<<30) || year > 1<<30-1 || !isMonth(month) || !isDay(day) {
		return false
	}
	out[outYear], out[outMonth], out[outDay] = float64(year), float64(month-1), float64(day)
	return true
}

type timeComposer struct {
	comp       [4]int
	index      int
	hourOffset int
}

func (t *timeComposer) add(n int) bool {
	if t.index == len(t.comp) {
		return false
	}
	t.comp[t.index] = n
	t.index++
	return true
}

func (t *timeComposer) addFinal(n int) bool {
	if !t.add(n) {
		return false
	}
	for ; t.index < len(t.comp); t.index++ {
		t.comp[t.index] = 0
	}
	return true
}

func (t *timeComposer) isExpecting(n int) bool {
	return (t.index == 1 && isMinute(n)) || (t.index == 2 && isMinute(n)) || (t.index == 3 && n >= 0 && n <= 999)
}

func (t *timeComposer) write(out *[8]float64) bool {
	for ; t.index < len(t.comp); t.index++ {
		t.comp[t.index] = 0
	}
	hour, minute, second, ms := t.comp[0], t.comp[1], t.comp[2], t.comp[3]
	if t.hourOffset != none {
		if hour < 0 || hour > 12 {
			return false
		}
		hour = hour%12 + t.hourOffset
	}
	if !isHour(hour) || !isMinute(minute) || !isMinute(second) || ms < 0 || ms > 999 {
		// 24:00 is the next midnight.
		if hour != 24 || minute != 0 || second != 0 || ms != 0 {
			return false
		}
	}
	out[outHour], out[outMinute], out[outSecond], out[outMillisecond] = float64(hour), float64(minute), float64(second), float64(ms)
	return true
}

type tzComposer struct{ sign, hour, minute int }

func (z *tzComposer) set(offsetHours int) {
	z.sign = 1
	if offsetHours < 0 {
		z.sign = -1
	}
	z.hour = offsetHours * z.sign
	z.minute = 0
}

func (z *tzComposer) isExpecting(n int) bool {
	return z.hour != none && z.minute == none && isMinute(n)
}

func (z *tzComposer) isUTC() bool { return z.hour == 0 && z.minute == 0 }

func (z *tzComposer) write(out *[8]float64) bool {
	if z.sign == none {
		out[outUTCOffset] = math.NaN() // local time
		return true
	}
	if z.hour == none {
		z.hour = 0
	}
	if z.minute == none {
		z.minute = 0
	}
	total := uint64(uint32(z.hour))*3600 + uint64(uint32(z.minute))*60
	if total > 1<<30-1 {
		return false
	}
	seconds := float64(total)
	if z.sign < 0 {
		seconds = -seconds
	}
	out[outUTCOffset] = seconds
	return true
}

// makeDay is V8's MakeDay for whole year, month and day numbers.
func makeDay(year, month, date float64) float64 {
	if year < -1000000 || year > 1000000 || month < -10000000 || month > 10000000 {
		return math.NaN()
	}
	y, m := int64(year), int64(month)
	y += m / 12
	m %= 12
	if m < 0 {
		m += 12
		y--
	}
	const yearDelta = 399999
	base := int64(365*(1970+yearDelta) + (1970+yearDelta)/4 - (1970+yearDelta)/100 + (1970+yearDelta)/400)
	dayFromYear := 365*(y+yearDelta) + (y+yearDelta)/4 - (y+yearDelta)/100 + (y+yearDelta)/400 - base
	if y%4 != 0 || (y%100 == 0 && y%400 != 0) {
		dayFromYear += []int64{0, 31, 59, 90, 120, 151, 181, 212, 243, 273, 304, 334}[m]
	} else {
		dayFromYear += []int64{0, 31, 60, 91, 121, 152, 182, 213, 244, 274, 305, 335}[m]
	}
	return float64(dayFromYear-1) + date
}

// The tokens of V8's DateStringTokenizer.
type tokenKind int

const (
	tokEnd tokenKind = iota
	tokNumber
	tokSymbol
	tokSpace
	tokKeyword
	tokUnknown
)

type keywordType int

const (
	kwInvalid keywordType = iota
	kwMonth
	kwZone
	kwTimeSeparator
	kwAMPM
)

type dateToken struct {
	kind    tokenKind
	value   int // number, symbol character or keyword value
	length  int
	keyword keywordType
}

func (t dateToken) isSymbol(c rune) bool     { return t.kind == tokSymbol && t.value == int(c) }
func (t dateToken) isSign() bool             { return t.isSymbol('+') || t.isSymbol('-') }
func (t dateToken) isFixedNumber(n int) bool { return t.kind == tokNumber && t.length == n }
func (t dateToken) isKeywordZ() bool {
	return t.kind == tokKeyword && t.keyword == kwZone && t.length == 1 && t.value == 0
}

var dateKeywords = []struct {
	prefix  [3]rune
	keyword keywordType
	value   int
}{
	{[3]rune{'j', 'a', 'n'}, kwMonth, 1},
	{[3]rune{'f', 'e', 'b'}, kwMonth, 2},
	{[3]rune{'m', 'a', 'r'}, kwMonth, 3},
	{[3]rune{'a', 'p', 'r'}, kwMonth, 4},
	{[3]rune{'m', 'a', 'y'}, kwMonth, 5},
	{[3]rune{'j', 'u', 'n'}, kwMonth, 6},
	{[3]rune{'j', 'u', 'l'}, kwMonth, 7},
	{[3]rune{'a', 'u', 'g'}, kwMonth, 8},
	{[3]rune{'s', 'e', 'p'}, kwMonth, 9},
	{[3]rune{'o', 'c', 't'}, kwMonth, 10},
	{[3]rune{'n', 'o', 'v'}, kwMonth, 11},
	{[3]rune{'d', 'e', 'c'}, kwMonth, 12},
	{[3]rune{'a', 'm', 0}, kwAMPM, 0},
	{[3]rune{'p', 'm', 0}, kwAMPM, 12},
	{[3]rune{'u', 't', 0}, kwZone, 0},
	{[3]rune{'u', 't', 'c'}, kwZone, 0},
	{[3]rune{'z', 0, 0}, kwZone, 0},
	{[3]rune{'g', 'm', 't'}, kwZone, 0},
	{[3]rune{'c', 'd', 't'}, kwZone, -5},
	{[3]rune{'c', 's', 't'}, kwZone, -6},
	{[3]rune{'e', 'd', 't'}, kwZone, -4},
	{[3]rune{'e', 's', 't'}, kwZone, -5},
	{[3]rune{'m', 'd', 't'}, kwZone, -6},
	{[3]rune{'m', 's', 't'}, kwZone, -7},
	{[3]rune{'p', 'd', 't'}, kwZone, -7},
	{[3]rune{'p', 's', 't'}, kwZone, -8},
	{[3]rune{'t', 0, 0}, kwTimeSeparator, 0},
}

const maxSignificantDigits = 9

// dateScanner reads the string as UTF-16 units, as V8 does; a NUL ends it.
type dateScanner struct {
	units []uint16
	i     int
	ahead dateToken
}

func newDateScanner(s string) *dateScanner {
	sc := &dateScanner{units: utf16.Encode([]rune(s))}
	sc.ahead = sc.scan()
	return sc
}

func (sc *dateScanner) ch() rune {
	if sc.i < len(sc.units) {
		return rune(sc.units[sc.i])
	}
	return 0
}

func (sc *dateScanner) peek() dateToken { return sc.ahead }

func (sc *dateScanner) next() dateToken {
	t := sc.ahead
	sc.ahead = sc.scan()
	return t
}

func (sc *dateScanner) skipSymbol(c rune) bool {
	if sc.ahead.isSymbol(c) {
		sc.next()
		return true
	}
	return false
}

func isDateSpace(c rune) bool {
	return IsSpace(c) && c != '\n' && c != '\r' && c != 0x2028 && c != 0x2029
}

func (sc *dateScanner) scan() dateToken {
	start := sc.i
	c := sc.ch()
	switch {
	case c == 0:
		return dateToken{kind: tokEnd}
	case c >= '0' && c <= '9':
		n, digits := 0, 0
		for sc.ch() == '0' {
			sc.i++
		}
		for c := sc.ch(); c >= '0' && c <= '9'; c = sc.ch() {
			if digits < maxSignificantDigits {
				n = n*10 + int(c-'0')
			}
			digits++
			sc.i++
		}
		return dateToken{kind: tokNumber, value: n, length: sc.i - start}
	case c == ':' || c == '-' || c == '+' || c == '.' || c == ')':
		sc.i++
		return dateToken{kind: tokSymbol, value: int(c), length: 1}
	case c >= 'A' && !isDateSpace(c):
		var prefix [3]rune
		length := 0
		for c := sc.ch(); c >= 'A' && !isDateSpace(c); c = sc.ch() {
			if length < len(prefix) {
				prefix[length] = c | 0x20
			}
			length++
			sc.i++
		}
		for _, k := range dateKeywords {
			if k.prefix == prefix && (length <= 3 || k.keyword == kwMonth) {
				return dateToken{kind: tokKeyword, keyword: k.keyword, value: k.value, length: length}
			}
		}
		return dateToken{kind: tokKeyword, keyword: kwInvalid, length: length}
	case IsSpace(c):
		sc.i++
		return dateToken{kind: tokSpace, length: 1}
	case c == '(':
		for balance := 0; ; {
			switch sc.ch() {
			case ')':
				balance--
			case '(':
				balance++
			}
			sc.i++
			if balance <= 0 || sc.ch() == 0 {
				return dateToken{kind: tokUnknown}
			}
		}
	}
	sc.i++
	return dateToken{kind: tokUnknown}
}
