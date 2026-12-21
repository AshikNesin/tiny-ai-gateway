package jobs

import (
	"testing"
	"time"
)

func TestNextCronRun(t *testing.T) {
	utc := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	// 2026-01-01 is a Thursday.
	cases := []struct {
		cron, tz, from, want string
	}{
		{"*/15 * * * *", "UTC", "2026-01-01T10:07:30Z", "2026-01-01T10:15:00Z"},
		{"0 3 * * *", "UTC", "2026-01-01T03:00:00Z", "2026-01-02T03:00:00Z"}, // strictly after from
		{"0 9 * * MON-FRI", "UTC", "2026-01-02T09:00:00Z", "2026-01-05T09:00:00Z"},
		{"0 9 * * 7", "UTC", "2026-01-01T00:00:00Z", "2026-01-04T09:00:00Z"}, // 7 is Sunday
		{"0 0 1 JAN *", "UTC", "2026-03-01T00:00:00Z", "2027-01-01T00:00:00Z"},
		{"0 0 L * *", "UTC", "2026-02-10T00:00:00Z", "2026-02-28T00:00:00Z"},
		{"0 0 * * 5#2", "UTC", "2026-01-01T00:00:00Z", "2026-01-09T00:00:00Z"},
		{"0 0 * * 5L", "UTC", "2026-01-01T00:00:00Z", "2026-01-30T00:00:00Z"},
		{"0 0 13 * 5", "UTC", "2026-01-01T00:00:00Z", "2026-01-02T00:00:00Z"}, // day-of-month OR day-of-week
		{"0 0 13 * *", "UTC", "2026-01-01T00:00:00Z", "2026-01-13T00:00:00Z"},
		{"10-20/5 8 * * *", "UTC", "2026-01-01T08:12:00Z", "2026-01-01T08:15:00Z"},
		{"0 0,12 * * *", "UTC", "2026-01-01T01:00:00Z", "2026-01-01T12:00:00Z"},
		{"30 * * * * *", "UTC", "2026-01-01T10:00:00Z", "2026-01-01T10:00:30Z"},
		{"@hourly", "UTC", "2026-01-01T10:07:00Z", "2026-01-01T11:00:00Z"},
		{"@weekly", "UTC", "2026-01-01T00:00:00Z", "2026-01-04T00:00:00Z"},
		// 03:00 in India (UTC+05:30) is 21:30 UTC the day before.
		{"0 3 * * *", "Asia/Kolkata", "2026-01-01T00:00:00Z", "2026-01-01T21:30:00Z"},
		// New York springs forward on 2026-03-08; 09:00 that day is EDT (UTC-4).
		{"0 9 * * *", "America/New_York", "2026-03-08T00:00:00Z", "2026-03-08T13:00:00Z"},
	}
	for _, c := range cases {
		got, ok, err := NextCronRun(c.cron, utc(c.from), c.tz)
		if err != nil || !ok {
			t.Errorf("%q from %s: ok=%v err=%v", c.cron, c.from, ok, err)
			continue
		}
		if !got.Equal(utc(c.want)) {
			t.Errorf("%q (%s) from %s = %s, want %s", c.cron, c.tz, c.from, got.UTC().Format(time.RFC3339), c.want)
		}
	}
}

func TestCronThatNeverFires(t *testing.T) {
	_, ok, err := NextCronRun("0 0 30 2 *", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), "UTC")
	if err != nil || ok {
		t.Fatalf("February 30th: ok=%v err=%v, want never", ok, err)
	}
}

func TestParseCronRefuses(t *testing.T) {
	for expr, want := range map[string]string{
		"* * * *":         `"* * * *" has 4 fields; five or six space-separated fields are required`,
		"61 * * * *":      "minute: 61 is out of range 0-59",
		"a * * * *":       `minute: "a" is not a number`,
		"* * * 13 *":      "month: 13 is out of range 1-12",
		"*/0 * * * *":     `minute: step "0" must be a positive number`,
		"5-1 * * * *":     `minute: range "5-1" runs backwards`,
		"0 0 * * 1#6":     `day-of-week "1#6": the number after # must be 1 to 5`,
		"0 0 * * * * * *": `"0 0 * * * * * *" has 8 fields; five or six space-separated fields are required`,
	} {
		_, err := ParseCron(expr)
		if err == nil || err.Error() != want {
			t.Errorf("ParseCron(%q) = %v, want %q", expr, err, want)
		}
	}
}

func TestRetryDelayFor(t *testing.T) {
	cases := []struct {
		delay, count int
		want         time.Duration
	}{
		{60, 0, time.Minute},
		{60, 1, 2 * time.Minute},
		{60, 3, 8 * time.Minute},
		{3600, 5, 24 * time.Hour}, // 32h capped
		{1, 99, 24 * time.Hour},   // no overflow
		{0, 4, 0},
	}
	for _, c := range cases {
		if got := RetryDelayFor(c.delay, c.count); got != c.want {
			t.Errorf("RetryDelayFor(%d, %d) = %s, want %s", c.delay, c.count, got, c.want)
		}
	}
}

func TestLifecycleRules(t *testing.T) {
	got := AllowedActions(StateFailed)
	want := []Action{ActionRetry, ActionRerun, ActionDelete}
	if len(got) != len(want) {
		t.Fatalf("AllowedActions(failed) = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("AllowedActions(failed) = %v, want %v", got, want)
		}
	}
	if CanApply(ActionCancel, StateCompleted) || !CanApply(ActionResume, StateCancelled) {
		t.Fatal("cancel must refuse completed and resume must take cancelled")
	}
	if !ValidState("active") || ValidState("running") {
		t.Fatal("ValidState")
	}
}
