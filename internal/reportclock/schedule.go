// Package reportclock isolates calendar parsing from configuration and durable scheduling.
package reportclock

import (
	"strings"
	"time"

	"github.com/go-co-op/gocron/v2"

	"github.com/inode64/fsledger/internal/fault"
)

// Schedule uses five-field cron expressions in an explicit IANA timezone.
type Schedule struct {
	// calendar runs on UTC, whose days all start at midnight: where a clock change skips midnight, it would skip
	// that whole day.
	calendar gocron.Cron
	location *time.Location
}

// Parse excludes seconds, embedded timezone overrides, duration-based schedules and calendars that never occur.
func Parse(expression, zone string) (*Schedule, error) {
	// The cron parser assumes a literal space after a timezone assignment and can panic on tabs.
	if strings.Contains(expression, "=") {
		return nil, fault.New("set the timezone separately from the cron schedule")
	}

	fields := strings.Fields(expression)
	if len(fields) != 5 || zone == "" || strings.ContainsAny(zone, " \t\n\r") {
		return nil, fault.New("a five-field cron schedule and an explicit timezone are required")
	}

	for _, field := range fields {
		err := validateField(field)
		if err != nil {
			return nil, err
		}
	}

	location, err := time.LoadLocation(zone)
	if err != nil {
		return nil, fault.Wrap("schedule timezone", err)
	}

	// Validate once, then use only Next: durable scheduling remains owned by the caller.
	calendar := gocron.NewDefaultCron(false)

	err = calendar.IsValid(expression, time.UTC, time.Now())
	if err != nil {
		return nil, fault.Wrap("cron schedule", err)
	}

	return &Schedule{calendar: calendar, location: location}, nil
}

// The cron parser drops empty list items and treats a range like *-5 as the entire field.
func validateField(field string) error {
	for item := range strings.SplitSeq(field, ",") {
		if item == "" {
			return fault.New("cron lists cannot contain empty items")
		}

		if strings.HasPrefix(item, "*-") || strings.HasPrefix(item, "?-") {
			return fault.New("a cron range cannot start with a wildcard")
		}
	}

	return nil
}

// Next returns the next absolute instant; nonexistent local times are skipped, and repeated ones occur twice. It
// searches each period between two clock changes as if its offset from UTC lasted forever.
func (schedule *Schedule) Next(after time.Time) time.Time {
	from, period := after, after.In(schedule.location)

	for {
		_, seconds := period.Zone()
		offset := time.Duration(seconds) * time.Second

		next := schedule.calendar.Next(from.UTC().Add(offset))
		if next.IsZero() {
			return next
		}

		next = next.Add(-offset)

		_, end := period.ZoneBounds()
		if end.IsZero() || next.Before(end) {
			return next.In(after.Location())
		}

		// The calendar only looks past the instant it is given, and the change itself may be a scheduled one.
		from, period = end.Add(-time.Second), end
	}
}
