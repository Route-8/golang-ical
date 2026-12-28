package ics

import (
	"strings"
	"testing"
	"time"
)

// Exchange's export of US Central time, with a Windows zone ID as TZID.
const usCentralObservances = `BEGIN:STANDARD
DTSTART:16010101T020000
TZOFFSETFROM:-0500
TZOFFSETTO:-0600
RRULE:FREQ=YEARLY;INTERVAL=1;BYDAY=1SU;BYMONTH=11
END:STANDARD
BEGIN:DAYLIGHT
DTSTART:16010101T020000
TZOFFSETFROM:-0600
TZOFFSETTO:-0500
RRULE:FREQ=YEARLY;INTERVAL=1;BYDAY=2SU;BYMONTH=3
END:DAYLIGHT`

const euCentralObservances = `BEGIN:STANDARD
DTSTART:16011028T030000
TZOFFSETFROM:+0200
TZOFFSETTO:+0100
RRULE:FREQ=YEARLY;BYDAY=-1SU;BYMONTH=10
END:STANDARD
BEGIN:DAYLIGHT
DTSTART:16010325T020000
TZOFFSETFROM:+0100
TZOFFSETTO:+0200
RRULE:FREQ=YEARLY;BYDAY=-1SU;BYMONTH=3
END:DAYLIGHT`

var resolveNow = time.Date(2026, time.December, 28, 12, 0, 0, 0, time.UTC)

func parseTestCalendar(t *testing.T, body string) *Calendar {
	t.Helper()
	ics := "BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:test\n" + body + "\nEND:VCALENDAR\n"
	cal, err := ParseCalendar(strings.NewReader(strings.ReplaceAll(ics, "\n", "\r\n")))
	if err != nil {
		t.Fatalf("parse calendar: %v", err)
	}
	return cal
}

func testVTimezone(t *testing.T, tzid, observances string) *VTimezone {
	t.Helper()
	cal := parseTestCalendar(t, "BEGIN:VTIMEZONE\nTZID:"+tzid+"\n"+observances+"\nEND:VTIMEZONE")
	for _, c := range cal.Components {
		if vtz, ok := c.(*VTimezone); ok {
			return vtz
		}
	}
	t.Fatal("no VTIMEZONE parsed")
	return nil
}

func offsetAt(loc *time.Location, year int, month time.Month, day, hour int) time.Duration {
	_, offset := time.Date(year, month, day, hour, 0, 0, 0, loc).Zone()
	return time.Duration(offset) * time.Second
}

func TestWindowsTZIDResolvesToCLDRPrimaryZone(t *testing.T) {
	tests := []struct {
		tzid        string
		observances string
		want        string
	}{
		{"Central Standard Time", usCentralObservances, "America/Chicago"},
		{"W. Europe Standard Time", euCentralObservances, "Europe/Berlin"},
		{"Central Standard Time (Mexico)", "BEGIN:STANDARD\nDTSTART:16010101T000000\nTZOFFSETFROM:-0600\nTZOFFSETTO:-0600\nEND:STANDARD", "America/Mexico_City"},
	}
	for _, tt := range tests {
		t.Run(tt.tzid, func(t *testing.T) {
			// The old matcher picked a different zone from run to run, so repeat.
			for i := 0; i < 20; i++ {
				cal := parseTestCalendar(t, "BEGIN:VTIMEZONE\nTZID:"+tt.tzid+"\n"+tt.observances+"\nEND:VTIMEZONE")
				loc := cal.Timezones[tt.tzid]
				if loc == nil || loc.String() != tt.want {
					t.Fatalf("run %d: got %v, want %s", i, loc, tt.want)
				}
			}
		})
	}
}

func TestIANATZIDIsUsedDirectly(t *testing.T) {
	vtz := testVTimezone(t, "America/New_York", usCentralObservances)
	if loc := resolveVTimezone("America/New_York", vtz, resolveNow); loc == nil || loc.String() != "America/New_York" {
		t.Fatalf("got %v, want America/New_York", loc)
	}
}

func TestLocalTZIDIsNotTheHostZone(t *testing.T) {
	vtz := testVTimezone(t, "Local", usCentralObservances)
	loc := resolveVTimezone("Local", vtz, resolveNow)
	if loc == time.Local {
		t.Fatal("TZID Local resolved to the host's time zone")
	}
	if got := offsetAt(loc, 2027, time.March, 19, 19); got != -5*time.Hour {
		t.Fatalf("offset after US DST start = %v, want -5h", got)
	}
}

func TestUnknownTZIDMatchesByRules(t *testing.T) {
	t.Run("US Central rules", func(t *testing.T) {
		vtz := testVTimezone(t, "Customized Time Zone", usCentralObservances)
		first := resolveVTimezone("Customized Time Zone", vtz, resolveNow)
		if first == nil {
			t.Fatal("no zone resolved")
		}
		for i := 0; i < 20; i++ {
			if loc := resolveVTimezone("Customized Time Zone", vtz, resolveNow); loc.String() != first.String() {
				t.Fatalf("run %d: got %s, first run got %s", i, loc, first)
			}
		}
		// Zones without DST (such as Mexico's since 2022) must not match.
		cases := []struct {
			month time.Month
			day   int
			want  time.Duration
		}{
			{time.October, 30, -5 * time.Hour},
			{time.November, 6, -6 * time.Hour},
			{time.March, 19, -5 * time.Hour},
		}
		for _, c := range cases {
			year := 2027
			if c.month >= time.October {
				year = 2026
			}
			if got := offsetAt(first, year, c.month, c.day, 19); got != c.want {
				t.Errorf("%s: offset on %d %s = %v, want %v", first, c.day, c.month, got, c.want)
			}
		}
	})

	t.Run("EU Central rules", func(t *testing.T) {
		vtz := testVTimezone(t, "Customized Time Zone", euCentralObservances)
		loc := resolveVTimezone("Customized Time Zone", vtz, resolveNow)
		if loc == nil {
			t.Fatal("no zone resolved")
		}
		// 20 March 2027 is after the US switch but before the EU one (28 March).
		if got := offsetAt(loc, 2027, time.March, 20, 12); got != time.Hour {
			t.Errorf("%s: offset on 20 March = %v, want 1h", loc, got)
		}
		if got := offsetAt(loc, 2027, time.April, 1, 12); got != 2*time.Hour {
			t.Errorf("%s: offset on 1 April = %v, want 2h", loc, got)
		}
	})
}

func TestUnknownTZIDWithoutDSTUsesFixedZone(t *testing.T) {
	// No IANA zone is at -03:30 all year, so this falls through to a fixed zone.
	vtz := testVTimezone(t, "Custom Fixed", "BEGIN:STANDARD\nDTSTART:19700101T000000\nTZOFFSETFROM:-0330\nTZOFFSETTO:-0330\nEND:STANDARD")
	loc := resolveVTimezone("Custom Fixed", vtz, resolveNow)
	if loc == nil || loc.String() != "Custom Fixed" {
		t.Fatalf("got %v, want fixed zone named Custom Fixed", loc)
	}
	if got := offsetAt(loc, 2027, time.July, 1, 12); got != -(3*time.Hour + 30*time.Minute) {
		t.Fatalf("offset = %v, want -3h30m", got)
	}
}

func TestUnknownTZIDWithUnmatchedRulesFallsBackToSameOffsets(t *testing.T) {
	// No real zone switches on the first Sundays of February and August.
	observances := strings.NewReplacer("BYDAY=-1SU;BYMONTH=10", "BYDAY=1SU;BYMONTH=8", "BYDAY=-1SU;BYMONTH=3", "BYDAY=1SU;BYMONTH=2").Replace(euCentralObservances)
	vtz := testVTimezone(t, "Odd Rules", observances)
	loc := resolveVTimezone("Odd Rules", vtz, resolveNow)
	if loc == nil {
		t.Fatal("no zone resolved")
	}
	for i := 0; i < 20; i++ {
		if again := resolveVTimezone("Odd Rules", vtz, resolveNow); again.String() != loc.String() {
			t.Fatalf("run %d: got %s, first run got %s", i, again, loc)
		}
	}
	winter, summer := offsetAt(loc, 2027, time.January, 15, 12), offsetAt(loc, 2027, time.July, 15, 12)
	if winter != time.Hour || summer != 2*time.Hour {
		t.Fatalf("%s: offsets %v / %v, want 1h / 2h", loc, winter, summer)
	}
}

func TestEventWindowsTZIDWithoutVTimezone(t *testing.T) {
	cal := parseTestCalendar(t, "BEGIN:VEVENT\nUID:1\nDTSTART;TZID=Eastern Standard Time:20270115T190000\nEND:VEVENT")
	start, err := cal.Events()[0].GetStartAt()
	if err != nil {
		t.Fatalf("GetStartAt: %v", err)
	}
	ny, _ := time.LoadLocation("America/New_York")
	if want := time.Date(2027, time.January, 15, 19, 0, 0, 0, ny); !start.Equal(want) {
		t.Fatalf("got %v, want %v", start, want)
	}
}

func TestYearlyRuleDay(t *testing.T) {
	start := time.Date(1601, time.January, 1, 2, 0, 0, 0, time.UTC)
	tests := []struct {
		rrule string
		year  int
		want  int
	}{
		{"FREQ=YEARLY;BYDAY=2SU;BYMONTH=3", 2027, 14},
		{"FREQ=YEARLY;BYDAY=1SU;BYMONTH=11", 2026, 1},
		{"FREQ=YEARLY;BYDAY=-1SU;BYMONTH=10", 2027, 31},
		{"FREQ=YEARLY;BYDAY=-1SU;BYMONTH=3", 2027, 28},
		{"FREQ=YEARLY;BYDAY=SU;BYMONTH=3;BYMONTHDAY=8,9,10,11,12,13,14", 2027, 14},
		{"FREQ=YEARLY;BYDAY=SU;BYMONTH=4;BYMONTHDAY=-7,-6,-5,-4,-3,-2,-1", 2027, 25},
	}
	for _, tt := range tests {
		r := parseYearlyRule(tt.rrule, start)
		if r == nil {
			t.Errorf("%s: rule not supported", tt.rrule)
			continue
		}
		if got, ok := r.day(tt.year); !ok || got != tt.want {
			t.Errorf("%s in %d: got %d (ok=%v), want %d", tt.rrule, tt.year, got, ok, tt.want)
		}
	}

	for _, unsupported := range []string{
		"FREQ=MONTHLY;BYDAY=2SU;BYMONTH=3",
		"FREQ=YEARLY;INTERVAL=2;BYDAY=2SU;BYMONTH=3",
		"FREQ=YEARLY;BYDAY=2SU,3SU;BYMONTH=3",
		"FREQ=YEARLY;BYDAY=SU;BYMONTH=3",
	} {
		if r := parseYearlyRule(unsupported, start); r != nil {
			t.Errorf("%s: expected unsupported, got %+v", unsupported, r)
		}
	}
}

func TestParseUTCOffset(t *testing.T) {
	tests := map[string]int{"-0500": -18000, "+0530": 19800, "-0330": -12600, "+013045": 5445, "+0000": 0}
	for in, want := range tests {
		if got, ok := parseUTCOffset(in); !ok || got != want {
			t.Errorf("%s: got %d (ok=%v), want %d", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "0500", "-05:00", "-05", "+05a0"} {
		if _, ok := parseUTCOffset(bad); ok {
			t.Errorf("%q: expected parse failure", bad)
		}
	}
}
