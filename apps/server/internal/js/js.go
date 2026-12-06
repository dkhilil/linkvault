// Package js copies the JavaScript conversions the Next.js API relied on, so
// the Go handlers read input and write dates exactly like it did.
package js

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// Number is JavaScript's Number(s) for a string: white space around it is
// ignored, "" is 0, hex/octal/binary literals and Infinity are read, and
// anything else that isn't a decimal number is NaN.
func Number(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	lower := strings.ToLower(s)
	if base, ok := map[string]int{"0x": 16, "0o": 8, "0b": 2}[lower[:min(2, len(lower))]]; ok {
		i, err := strconv.ParseUint(lower[2:], base, 64)
		if err != nil {
			return math.NaN()
		}
		return float64(i)
	}
	switch s {
	case "Infinity", "+Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	f, err := strconv.ParseFloat(s, 64)
	// ParseFloat also accepts forms JavaScript doesn't, like "inf", "nan",
	// "1_000" and hex floats like "-0x1p4".
	if err != nil || strings.ContainsAny(s, "_iInNxXpP") {
		return math.NaN()
	}
	return f
}

// Time is a DateTime column as Prisma returns it: JSON like JavaScript's
// Date.toJSON, in UTC with milliseconds. Use *Time for nullable columns.
type Time struct{ time.Time }

func (t Time) MarshalJSON() ([]byte, error) {
	return []byte(`"` + t.UTC().Format("2006-01-02T15:04:05.000Z") + `"`), nil
}

func (t *Time) UnmarshalJSON(b []byte) error {
	s, err := strconv.Unquote(string(b))
	if err != nil {
		return fmt.Errorf("js.Time: %w", err)
	}
	parsed, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return err
	}
	t.Time = parsed
	return nil
}

// ScanTimestamp reads a timestamp column. Prisma stores DateTime as UTC
// timestamps without a time zone.
func (t *Time) ScanTimestamp(v pgtype.Timestamp) error {
	if !v.Valid {
		return fmt.Errorf("js.Time: NULL timestamp, scan into *js.Time")
	}
	t.Time = time.Date(v.Time.Year(), v.Time.Month(), v.Time.Day(), v.Time.Hour(), v.Time.Minute(), v.Time.Second(), v.Time.Nanosecond(), time.UTC)
	return nil
}

// TimestampValue writes a timestamp column in UTC, as Prisma does.
func (t Time) TimestampValue() (pgtype.Timestamp, error) {
	return pgtype.Timestamp{Time: t.UTC(), Valid: true}, nil
}
