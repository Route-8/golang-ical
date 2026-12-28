package ics

//go:generate go run gen_windowszones.go

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

// vtimezoneToLocation resolves a VTIMEZONE component to a *time.Location,
// returning its TZID and the location (nil if it cannot be resolved).
func vtimezoneToLocation(vtz *VTimezone) (string, *time.Location) {
	prop := vtz.GetProperty(ComponentProperty(PropertyTzid))
	if prop == nil || prop.Value == "" {
		return "", nil
	}
	return prop.Value, resolveVTimezone(prop.Value, vtz, time.Now())
}

// resolveVTimezone finds the location for a VTIMEZONE named tzid. In order it tries:
//
//  1. tzid as an IANA zone name ("America/Chicago").
//  2. tzid as a Windows zone ID ("Central Standard Time"), using the CLDR table.
//  3. The first IANA zone, in ianaCandidateZones order, whose offsets match the
//     VTIMEZONE's rules on every day of the year of now and the year after.
//     Transitions may differ by up to a day.
//  4. A fixed-offset zone, if the VTIMEZONE has no daylight saving in that window.
//  5. The first IANA zone, in the same order, that uses the same set of offsets
//     in that window, even though its transition dates differ.
//
// Every step is deterministic: the same input always gives the same zone.
func resolveVTimezone(tzid string, vtz *VTimezone, now time.Time) *time.Location {
	if loc := loadIANALocation(tzid); loc != nil {
		return loc
	}
	if loc := windowsLocation(tzid); loc != nil {
		return loc
	}

	transitions := vtimezoneTransitions(vtz, now.Year()-1, now.Year()+1)
	if len(transitions) == 0 {
		return nil
	}
	from := time.Date(now.Year(), time.January, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(2, 0, 0)
	want := sampleExpectedOffsets(transitions, from, to)
	if len(want) == 0 {
		return nil
	}

	var sameOffsets *time.Location
	for _, name := range ianaCandidateZones {
		loc := loadIANALocation(name)
		if loc == nil {
			continue
		}
		exact, offsets := compareOffsets(loc, want)
		if exact {
			return loc
		}
		if offsets && sameOffsets == nil {
			sameOffsets = loc
		}
	}

	if distinct := distinctOffsets(want); len(distinct) == 1 {
		for offset := range distinct {
			return time.FixedZone(tzid, offset)
		}
	}
	return sameOffsets
}

// loadIANALocation loads name from the IANA database, or returns nil.
// "Local" is rejected so a TZID never resolves to the host's own zone.
func loadIANALocation(name string) *time.Location {
	if name == "" || name == "Local" {
		return nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil
	}
	return loc
}

// windowsLocation loads the IANA zone CLDR maps a Windows zone ID to, or returns nil.
func windowsLocation(windowsID string) *time.Location {
	iana, ok := windowsToIANA[windowsID]
	if !ok {
		return nil
	}
	return loadIANALocation(iana)
}

// tzTransition is a change of UTC offset, with offsets in seconds east of UTC.
type tzTransition struct {
	at         time.Time
	offsetFrom int
	offsetTo   int
}

// tzObservance is one STANDARD or DAYLIGHT sub-component of a VTIMEZONE.
type tzObservance struct {
	start      time.Time // DTSTART as a wall-clock time, held in time.UTC
	offsetFrom int
	offsetTo   int
	rule       *yearlyRule // nil when the observance does not recur
}

// yearlyRule is the subset of RRULE used by VTIMEZONE observances:
// FREQ=YEARLY with BYMONTH and either an ordinal BYDAY ("2SU", "-1SU") or
// a plain BYDAY with BYMONTHDAY ("BYDAY=SU;BYMONTHDAY=8,9,10,11,12,13,14").
type yearlyRule struct {
	month     time.Month
	week      int // 1..5 from the start of the month, -1..-5 from the end, 0 to use monthDays
	weekday   time.Weekday
	monthDays []int
	until     time.Time // zero when unbounded
	lastYear  int       // from COUNT; 0 when unbounded
}

// vtimezoneTransitions returns the VTIMEZONE's transitions from fromYear to
// toYear inclusive, plus any non-recurring transitions, sorted by time.
func vtimezoneTransitions(vtz *VTimezone, fromYear, toYear int) []tzTransition {
	var transitions []tzTransition
	for _, obs := range vtimezoneObservances(vtz) {
		if obs.rule == nil {
			transitions = append(transitions, tzTransition{
				at:         obs.start.Add(-time.Duration(obs.offsetFrom) * time.Second),
				offsetFrom: obs.offsetFrom,
				offsetTo:   obs.offsetTo,
			})
			continue
		}
		first := fromYear
		if obs.start.Year() > first {
			first = obs.start.Year()
		}
		for year := first; year <= toYear; year++ {
			if obs.rule.lastYear != 0 && year > obs.rule.lastYear {
				break
			}
			day, ok := obs.rule.day(year)
			if !ok {
				continue
			}
			wall := time.Date(year, obs.rule.month, day, obs.start.Hour(), obs.start.Minute(), obs.start.Second(), 0, time.UTC)
			if wall.Before(obs.start) {
				continue
			}
			at := wall.Add(-time.Duration(obs.offsetFrom) * time.Second)
			if !obs.rule.until.IsZero() && at.After(obs.rule.until) {
				break
			}
			transitions = append(transitions, tzTransition{at: at, offsetFrom: obs.offsetFrom, offsetTo: obs.offsetTo})
		}
	}
	sort.Slice(transitions, func(i, j int) bool { return transitions[i].at.Before(transitions[j].at) })
	return transitions
}

func vtimezoneObservances(vtz *VTimezone) []tzObservance {
	var observances []tzObservance
	for _, sc := range vtz.SubComponents() {
		var cb *ComponentBase
		switch sc := sc.(type) {
		case *Standard:
			cb = &sc.ComponentBase
		case *Daylight:
			cb = &sc.ComponentBase
		default:
			continue
		}

		to, ok := parseUTCOffset(propertyValue(cb, PropertyTzoffsetto))
		if !ok {
			continue
		}
		from, ok := parseUTCOffset(propertyValue(cb, PropertyTzoffsetfrom))
		if !ok {
			from = to
		}
		start, ok := parseICalDateTime(propertyValue(cb, PropertyDtstart))
		if !ok {
			start = time.Date(1, time.January, 1, 0, 0, 0, 0, time.UTC)
		}
		obs := tzObservance{start: start, offsetFrom: from, offsetTo: to}
		if rrule := propertyValue(cb, PropertyRrule); rrule != "" {
			obs.rule = parseYearlyRule(rrule, start)
		}
		observances = append(observances, obs)
	}
	return observances
}

func propertyValue(cb *ComponentBase, p Property) string {
	prop := cb.GetProperty(ComponentProperty(p))
	if prop == nil {
		return ""
	}
	return strings.TrimSpace(prop.Value)
}

// parseUTCOffset parses a UTC-OFFSET value ("-0500", "+0530", "+013045")
// into seconds east of UTC.
func parseUTCOffset(v string) (int, bool) {
	if len(v) != 5 && len(v) != 7 {
		return 0, false
	}
	sign := 1
	switch v[0] {
	case '+':
	case '-':
		sign = -1
	default:
		return 0, false
	}
	digits := v[1:]
	for _, r := range digits {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	hours, _ := strconv.Atoi(digits[0:2])
	minutes, _ := strconv.Atoi(digits[2:4])
	seconds := 0
	if len(digits) == 6 {
		seconds, _ = strconv.Atoi(digits[4:6])
	}
	return sign * (hours*3600 + minutes*60 + seconds), true
}

// parseICalDateTime parses a DATE or DATE-TIME value. A trailing Z is
// accepted; the result is always held in time.UTC.
func parseICalDateTime(v string) (time.Time, bool) {
	v = strings.TrimSuffix(v, "Z")
	for _, layout := range []string{"20060102T150405", "20060102"} {
		if t, err := time.ParseInLocation(layout, v, time.UTC); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

var icalWeekdays = map[string]time.Weekday{
	"SU": time.Sunday, "MO": time.Monday, "TU": time.Tuesday, "WE": time.Wednesday,
	"TH": time.Thursday, "FR": time.Friday, "SA": time.Saturday,
}

// parseYearlyRule parses an observance RRULE, returning nil for rules
// outside the supported subset.
func parseYearlyRule(v string, start time.Time) *yearlyRule {
	r := &yearlyRule{}
	var yearly bool
	var byDay string
	for _, part := range strings.Split(v, ";") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		key, val := strings.ToUpper(strings.TrimSpace(kv[0])), strings.ToUpper(strings.TrimSpace(kv[1]))
		switch key {
		case "FREQ":
			yearly = val == "YEARLY"
		case "INTERVAL":
			if val != "1" {
				return nil
			}
		case "BYMONTH":
			m, err := strconv.Atoi(val)
			if err != nil || m < 1 || m > 12 {
				return nil
			}
			r.month = time.Month(m)
		case "BYDAY":
			byDay = val
		case "BYMONTHDAY":
			for _, d := range strings.Split(val, ",") {
				n, err := strconv.Atoi(d)
				if err != nil || n == 0 || n < -31 || n > 31 {
					return nil
				}
				r.monthDays = append(r.monthDays, n)
			}
		case "UNTIL":
			until, ok := parseICalDateTime(val)
			if !ok {
				return nil
			}
			r.until = until
		case "COUNT":
			n, err := strconv.Atoi(val)
			if err != nil || n < 1 {
				return nil
			}
			r.lastYear = start.Year() + n - 1
		}
	}
	if !yearly || r.month == 0 || len(byDay) < 2 || strings.Contains(byDay, ",") {
		return nil
	}

	weekday, ok := icalWeekdays[byDay[len(byDay)-2:]]
	if !ok {
		return nil
	}
	r.weekday = weekday
	if ordinal := byDay[:len(byDay)-2]; ordinal != "" {
		n, err := strconv.Atoi(strings.TrimPrefix(ordinal, "+"))
		if err != nil || n == 0 || n < -5 || n > 5 || len(r.monthDays) > 0 {
			return nil
		}
		r.week = n
	} else if len(r.monthDays) == 0 {
		return nil
	}
	return r
}

// day returns the day of the month the rule falls on in year.
func (r *yearlyRule) day(year int) (int, bool) {
	first := time.Date(year, r.month, 1, 0, 0, 0, 0, time.UTC)
	daysInMonth := first.AddDate(0, 1, -1).Day()

	switch {
	case r.week > 0:
		d := 1 + (int(r.weekday)-int(first.Weekday())+7)%7 + (r.week-1)*7
		return d, d <= daysInMonth
	case r.week < 0:
		last := time.Date(year, r.month, daysInMonth, 0, 0, 0, 0, time.UTC)
		d := daysInMonth - (int(last.Weekday())-int(r.weekday)+7)%7 + (r.week+1)*7
		return d, d >= 1
	}

	best := 0
	for _, md := range r.monthDays {
		d := md
		if d < 0 {
			d = daysInMonth + 1 + d
		}
		if d < 1 || d > daysInMonth {
			continue
		}
		if time.Date(year, r.month, d, 0, 0, 0, 0, time.UTC).Weekday() == r.weekday && (best == 0 || d < best) {
			best = d
		}
	}
	return best, best != 0
}

// expectedOffset is the VTIMEZONE's UTC offset at a sample instant.
type expectedOffset struct {
	at     time.Time
	offset int
}

// transitionTolerance is how far a candidate zone's transitions may be from
// the VTIMEZONE's and still count as matching.
const transitionTolerance = 24 * time.Hour

// sampleExpectedOffsets samples the VTIMEZONE's offset once a day over
// [from, to), skipping instants within transitionTolerance of a transition.
func sampleExpectedOffsets(transitions []tzTransition, from, to time.Time) []expectedOffset {
	var samples []expectedOffset
	next := 0
	offset := transitions[0].offsetFrom
	for t := from; t.Before(to); t = t.Add(24 * time.Hour) {
		for next < len(transitions) && !transitions[next].at.After(t) {
			offset = transitions[next].offsetTo
			next++
		}
		if nearTransition(transitions, t) {
			continue
		}
		samples = append(samples, expectedOffset{at: t, offset: offset})
	}
	return samples
}

func nearTransition(transitions []tzTransition, t time.Time) bool {
	for _, tr := range transitions {
		d := tr.at.Sub(t)
		if d < 0 {
			d = -d
		}
		if d < transitionTolerance {
			return true
		}
	}
	return false
}

// compareOffsets reports whether loc has the expected offset at every sample
// (exact), and whether it uses exactly the same set of offsets (offsets).
func compareOffsets(loc *time.Location, want []expectedOffset) (exact, offsets bool) {
	exact = true
	got := map[int]bool{}
	for _, s := range want {
		_, offset := s.at.In(loc).Zone()
		got[offset] = true
		if offset != s.offset {
			exact = false
		}
	}
	wantSet := distinctOffsets(want)
	if len(got) != len(wantSet) {
		return exact, false
	}
	for o := range wantSet {
		if !got[o] {
			return exact, false
		}
	}
	return exact, true
}

func distinctOffsets(samples []expectedOffset) map[int]bool {
	set := map[int]bool{}
	for _, s := range samples {
		set[s.offset] = true
	}
	return set
}
