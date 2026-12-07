package migration

import (
	"math"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/js"
)

// newDate is the time `new Date(v)` holds, in milliseconds since 1970, NaN
// for an invalid date. A date-time without an offset is in the server's
// time zone.
func newDate(v any) float64 {
	var s string
	switch v := v.(type) {
	case string:
		s = v
	case []any, object:
		s = jsString(v)
	default:
		return js.TimeClip(toNumber(v))
	}
	t, ok := js.ParseDate(s, time.Local)
	if !ok {
		return math.NaN()
	}
	return float64(t.UnixMilli())
}

// The dates the database stores: years 0 to 9999 (oldestFirst.ts).
const (
	earliestDate = -62167219200000 // 0000-01-01T00:00:00.000Z
	latestDate   = 253402300799999 // 9999-12-31T23:59:59.999Z
)

// storable is isStorableDate.
func storable(ms float64) bool { return ms >= earliestDate && ms <= latestDate }

func msTime(ms float64) time.Time { return time.UnixMilli(int64(ms)).UTC() }
