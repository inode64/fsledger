package reportclock_test

import (
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/reportclock"
)

func TestCalendarAndDST(t *testing.T) {
	t.Parallel()

	schedule, err := reportclock.Parse("30 2 * * *", "Europe/Madrid")
	if err != nil {
		t.Fatal(err)
	}

	for _, fixture := range []struct{ after, next string }{
		{"2026-03-28T01:30:00Z", "2026-03-30T00:30:00Z"},
		{"2026-10-25T00:00:00Z", "2026-10-25T00:30:00Z"},
		{"2026-10-25T00:30:00Z", "2026-10-25T01:30:00Z"},
	} {
		after, parseErr := time.Parse(time.RFC3339, fixture.after)
		if parseErr != nil {
			t.Fatal(parseErr)
		}

		if next := schedule.Next(after).UTC().Format(time.RFC3339); next != fixture.next {
			t.Fatal(fixture, next)
		}
	}
}

// The local clock decides every minute of a year whether the schedule is due, also around clock changes at midnight
// (Cairo, Beirut, Havana, Santiago), before it (Azores) and of half an hour (Lord Howe).
func TestScheduleFollowsTheLocalClock(t *testing.T) {
	t.Parallel()

	calendars := map[string]func(time.Time) bool{
		"0 8 * * *":      func(local time.Time) bool { return local.Format("15:04") == "08:00" },
		"30 0 * * *":     func(local time.Time) bool { return local.Format("15:04") == "00:30" },
		"0 8 * * 0":      func(local time.Time) bool { return local.Format("Mon 15:04") == "Sun 08:00" },
		"0 8 * * 5":      func(local time.Time) bool { return local.Format("Mon 15:04") == "Fri 08:00" },
		"0 0 1 * *":      func(local time.Time) bool { return local.Format("2 15:04") == "1 00:00" },
		"*/15 1,2 * * *": func(local time.Time) bool { return (local.Hour()+1)/2 == 1 && local.Minute()%15 == 0 },
	}

	for _, zone := range []string{
		"UTC", "Europe/Madrid", "Africa/Cairo", "Asia/Beirut", "America/Havana", "America/Santiago", "Atlantic/Azores",
		"Australia/Lord_Howe",
	} {
		for expression, due := range calendars {
			t.Run(zone+" "+expression, func(t *testing.T) {
				t.Parallel()
				checkSchedule(t, expression, zone, due)
			})
		}
	}
}

func checkSchedule(t *testing.T, expression, zone string, due func(time.Time) bool) {
	t.Helper()

	schedule, err := reportclock.Parse(expression, zone)
	if err != nil {
		t.Fatal(err)
	}

	location, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}

	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	next := schedule.Next(start)

	for minute := start.Add(time.Minute); minute.Before(start.AddDate(1, 0, 0)); minute = minute.Add(time.Minute) {
		local := minute.In(location)
		if due(local) != next.Equal(minute) {
			t.Fatalf("at %s the schedule is due: %t; next is %s", local, due(local), next.In(location))
		}

		if !next.After(minute) {
			next = schedule.Next(minute)
		}
	}
}

func TestInvalidSchedules(t *testing.T) {
	t.Parallel()

	for _, expression := range []string{
		"@daily", "@every 1h", "0 0 8 * * *", "61 * * * *", "0 0 31 2 *",
		"CRON_TZ=UTC 0 8 * * *", "TZ=UTC 0 8 * * *",
		"CRON_TZ=UTC\t0\t8\t*\t*", "TZ=UTC\t0\t8\t*\t*",
	} {
		_, err := reportclock.Parse(expression, "UTC")
		if err == nil {
			t.Fatal("accepted", expression)
		}
	}

	for _, zone := range []string{"", "No/SuchZone", "UTC CRON_TZ=GMT"} {
		_, err := reportclock.Parse("0 8 * * *", zone)
		if err == nil {
			t.Fatal("accepted", zone)
		}
	}
}

func TestCronRangesAndLists(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		expression string
		valid      bool
	}{
		{"*-5 3 * * *", false},
		{"15 3 * * ?-FRI", false},
		{"10,*-5 3 * * *", false},
		{"5,,15 3 * * *", false},
		{"5, 3 * * *", false},
		{"15 3 * * ,MON", false},
		{"0-5 3 * * *", true},
		{"*/5 3 * * *", true},
		{"5,15 3 * * MON-FRI", true},
	} {
		_, err := reportclock.Parse(test.expression, "UTC")
		if (err == nil) != test.valid {
			t.Errorf("schedule %q: valid=%v error=%v", test.expression, test.valid, err)
		}
	}
}

func TestTabSeparatedSchedule(t *testing.T) {
	t.Parallel()

	schedule, err := reportclock.Parse("15\t3\t*\t*\t*", "UTC")
	if err != nil {
		t.Fatal(err)
	}

	want := time.Date(2026, time.March, 1, 3, 15, 0, 0, time.UTC)
	if next := schedule.Next(want.Add(-time.Minute)); !next.Equal(want) {
		t.Fatalf("got %s, want %s", next, want)
	}
}
