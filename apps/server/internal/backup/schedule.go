package backup

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Schedule is a cron expression (minute hour day-of-month month
// day-of-week, or @hourly, @daily, @weekly, @monthly, @yearly) in a time
// zone. As in cron, when both day fields are restricted a day matching
// either is run.
type Schedule struct {
	minute, hour, dom, month, dow uint64
	domAny, dowAny                bool
	loc                           *time.Location
}

var macros = map[string]string{
	"@yearly":   "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
	"@monthly":  "0 0 1 * *",
	"@weekly":   "0 0 * * 0",
	"@daily":    "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@hourly":   "0 * * * *",
}

var (
	monthNames = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
	dayNames   = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}
)

// ParseSchedule reads a cron expression for the time zone loc.
func ParseSchedule(expr string, loc *time.Location) (*Schedule, error) {
	spec := strings.TrimSpace(expr)
	if m, ok := macros[strings.ToLower(spec)]; ok {
		spec = m
	}
	fields := strings.Fields(spec)
	if len(fields) != 5 {
		return nil, fmt.Errorf("BACKUP_SCHEDULE %q: want 5 fields (minute hour day-of-month month day-of-week)", expr)
	}
	s := &Schedule{loc: loc}
	var err error
	parsers := []struct {
		field    string
		min, max int
		names    []string
		names0   int // the number of names[0]
		to       *uint64
	}{
		{fields[0], 0, 59, nil, 0, &s.minute},
		{fields[1], 0, 23, nil, 0, &s.hour},
		{fields[2], 1, 31, nil, 0, &s.dom},
		{fields[3], 1, 12, monthNames, 1, &s.month},
		{fields[4], 0, 7, dayNames, 0, &s.dow},
	}
	for _, p := range parsers {
		if *p.to, err = parseField(p.field, p.min, p.max, p.names, p.names0); err != nil {
			return nil, fmt.Errorf("BACKUP_SCHEDULE %q: %w", expr, err)
		}
	}
	// 7 is Sunday too.
	if s.dow&(1<<7) != 0 {
		s.dow |= 1
	}
	s.domAny, s.dowAny = fields[2] == "*" || strings.HasPrefix(fields[2], "*/"), fields[4] == "*" || strings.HasPrefix(fields[4], "*/")
	return s, nil
}

func parseField(field string, lo, hi int, names []string, names0 int) (uint64, error) {
	var bits uint64
	number := func(s string) (int, error) {
		for i, name := range names {
			if strings.EqualFold(s, name) {
				return names0 + i, nil
			}
		}
		n, err := strconv.Atoi(s)
		if err != nil || n < lo || n > hi {
			return 0, fmt.Errorf("%q is not a number from %d to %d", s, lo, hi)
		}
		return n, nil
	}
	for _, part := range strings.Split(field, ",") {
		rng, stepText, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepText)
			if err != nil || n < 1 {
				return 0, fmt.Errorf("%q is not a step", stepText)
			}
			step = n
		}
		from, to := lo, hi
		switch {
		case rng == "*":
		case strings.Contains(rng, "-"):
			a, b, _ := strings.Cut(rng, "-")
			var err error
			if from, err = number(a); err != nil {
				return 0, err
			}
			if to, err = number(b); err != nil {
				return 0, err
			}
			if from > to {
				return 0, fmt.Errorf("%q is an empty range", rng)
			}
		default:
			n, err := number(rng)
			if err != nil {
				return 0, err
			}
			from = n
			if !hasStep {
				to = n
			}
		}
		for i := from; i <= to; i += step {
			bits |= 1 << i
		}
	}
	return bits, nil
}

func (s *Schedule) dayMatches(t time.Time) bool {
	dom, dow := s.dom&(1<<t.Day()) != 0, s.dow&(1<<int(t.Weekday())) != 0
	if s.domAny || s.dowAny {
		return dom && dow
	}
	return dom || dow
}

// Next is the first time after t the schedule runs, the zero time when it
// never does (e.g. February 30).
func (s *Schedule) Next(t time.Time) time.Time {
	t = t.In(s.loc).Truncate(time.Minute).Add(time.Minute)
	limit := t.Year() + 5
	for t.Year() <= limit {
		y, m, d := t.Date()
		var next time.Time
		switch {
		case s.month&(1<<int(m)) == 0:
			next = time.Date(y, m+1, 1, 0, 0, 0, 0, s.loc)
		case !s.dayMatches(t):
			next = time.Date(y, m, d+1, 0, 0, 0, 0, s.loc)
		case s.hour&(1<<t.Hour()) == 0:
			next = time.Date(y, m, d, t.Hour()+1, 0, 0, 0, s.loc)
		case s.minute&(1<<t.Minute()) == 0:
			next = t.Add(time.Minute)
		default:
			return t
		}
		// Clocks set back can make a wall-clock step land earlier.
		if !next.After(t) {
			next = t.Add(time.Minute)
		}
		t = next
	}
	return time.Time{}
}

// concurrency is how many users a nightly run backs up at a time.
const concurrency = 2

// schedule runs the nightly backups until ctx ends.
func (s *Service) schedule(ctx context.Context) {
	for {
		next := s.sched.Next(time.Now())
		if next.IsZero() {
			slog.Warn("BACKUP_SCHEDULE never runs")
			return
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		s.runScheduled(ctx, next)
	}
}

// runScheduled backs up every connected user, a few at a time.
func (s *Service) runScheduled(ctx context.Context, at time.Time) {
	users, err := s.connectedUsers(ctx)
	if err != nil {
		slog.Error("nightly backup: could not list users", "error", err)
		return
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range concurrency {
		wg.Go(func() {
			for userID := range jobs {
				// errAlreadyRunning: a run started by hand, or on another replica.
				if err := s.runUser(ctx, userID, triggerSchedule, &at); err != nil && err != errAlreadyRunning && ctx.Err() == nil {
					slog.Error("nightly backup", "userId", userID, "error", err)
				}
			}
		})
	}
	for _, userID := range users {
		select {
		case jobs <- userID:
		case <-ctx.Done():
		}
	}
	close(jobs)
	wg.Wait()
}
