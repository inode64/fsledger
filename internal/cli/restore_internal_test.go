package cli

import (
	"testing"
	"time"
)

const apiaZone = "Pacific/Apia"

func TestParseRestoreDateAcrossClockChanges(t *testing.T) {
	t.Parallel()

	location, err := time.LoadLocation("Europe/Madrid")
	if err != nil {
		t.Fatal(err)
	}

	for _, scenario := range []struct {
		value string
		want  string
	}{
		{value: "2026-03-29", want: "2026-03-29T23:59:59+02:00"},
		{value: "2026-10-25", want: "2026-10-25T23:59:59+01:00"},
		{value: "2026-03-29 12:34", want: "2026-03-29T12:34:00+02:00"},
		{value: "2026-03-29 01:59:59", want: "2026-03-29T01:59:59+01:00"},
		{value: "2026-03-29 03:00", want: "2026-03-29T03:00:00+02:00"},
		{value: "2026-03-29T02:30:00+01:00", want: "2026-03-29T02:30:00+01:00"},
		{value: "2026-10-25 12:34:56", want: "2026-10-25T12:34:56+01:00"},
		{value: "2026-03-29T12:34:56Z", want: "2026-03-29T12:34:56Z"},
		{value: "2026-10-25T02:30:00.123+02:00", want: "2026-10-25T02:30:00+02:00"},
		{value: "2026-10-25T02:30:00-00:00", want: "2026-10-25T02:30:00Z"},
		{value: "2026-10-25T02:30:00-23:59", want: "2026-10-25T02:30:00-23:59"},
	} {
		t.Run(scenario.value, func(t *testing.T) {
			t.Parallel()

			when, parseErr := parseRestoreDate(scenario.value, location)
			if parseErr != nil {
				t.Fatal(parseErr)
			}

			if got := when.Format(time.RFC3339); got != scenario.want {
				t.Fatalf("got %s, want %s", got, scenario.want)
			}
		})
	}
}

func TestRestoreRejectsMalformedTimestamps(t *testing.T) {
	t.Parallel()

	for _, value := range []string{
		"2026-10-25T02:30:00+24:00",
		"2026-10-25T02:30:00-01:60",
		"2026-10-25T02:30:00.123+00:60",
		"2026-10-25T2:30:00Z",
		"2026-10-25T02:30:00,123Z",
	} {
		when, err := parseRestoreDate(value, time.UTC)
		if err == nil {
			t.Errorf("accepted %q as %v", value, when)
		}
	}
}

func TestRestoreRejectsSkippedLocalTimes(t *testing.T) {
	t.Parallel()

	for _, test := range []struct{ zone, value string }{
		{"Europe/Madrid", "2026-03-29 02:30"},
		{"America/New_York", "2026-03-08 02:00:00"},
		{"Australia/Lord_Howe", "2026-10-04 02:15"},
		{apiaZone, "2011-12-30 16:00:00"},
	} {
		location, err := time.LoadLocation(test.zone)
		if err != nil {
			t.Fatal(err)
		}

		when, err := parseRestoreDate(test.value, location)
		if err == nil {
			t.Errorf("%s %s did not exist, got %v", test.zone, test.value, when)
		}
	}
}

func TestRestoreDateAtMidnightTransitions(t *testing.T) {
	t.Parallel()

	const santiago = "America/Santiago"

	for _, test := range []struct{ zone, day, want string }{
		{"America/Nuuk", "2026-03-28", "2026-03-28T22:59:59-02:00"},
		{santiago, "2026-09-05", "2026-09-05T23:59:59-04:00"},
		{santiago, "2026-09-06", "2026-09-06T23:59:59-03:00"},
		{santiago, "2026-04-04", "2026-04-04T23:59:59-04:00"},
		{"Africa/Cairo", "2026-04-24", "2026-04-24T23:59:59+03:00"},
		{apiaZone, "2011-12-29", "2011-12-29T23:59:59-10:00"},
		{apiaZone, "2011-12-30", ""},
	} {
		location, err := time.LoadLocation(test.zone)
		if err != nil {
			t.Fatal(err)
		}

		when, err := parseRestoreDate(test.day, location)
		if test.want == "" {
			if err == nil {
				t.Errorf("%s %s did not exist, got %v", test.zone, test.day, when)
			}

			continue
		}

		if got := when.Format(time.RFC3339); err != nil || got != test.want {
			t.Errorf("%s %s got %s, %v, want %s", test.zone, test.day, got, err, test.want)
		}
	}
}
