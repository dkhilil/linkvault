package api

import (
	"math"
	"net/http"

	"github.com/hankeybannister/linkvault/apps/server/internal/js"
)

// QueryNumber is Number(req.query[key]): NaN when the parameter is missing
// or repeated (Next.js then hands on undefined or an array).
func QueryNumber(r *http.Request, key string) float64 {
	values := r.URL.Query()[key]
	if len(values) != 1 {
		return math.NaN()
	}
	return js.Number(values[0])
}

// QueryString is req.query[key] when it is a single string.
func QueryString(r *http.Request, key string) (string, bool) {
	values := r.URL.Query()[key]
	if len(values) != 1 {
		return "", false
	}
	return values[0], true
}

// PrismaInt reports whether n fits Prisma's Int (a 32-bit integer).
func PrismaInt(n float64) bool {
	return n == math.Trunc(n) && PrismaRange(n)
}

// PrismaRange reports whether Prisma takes n for an Int filter: it rejects
// NaN and numbers beyond 32 bits, so the Next.js routes failed with a 500,
// and lets a fraction through, matching nothing.
func PrismaRange(n float64) bool {
	return n >= math.MinInt32 && n <= math.MaxInt32
}
