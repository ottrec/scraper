package main

import (
	"cmp"
	"fmt"
	"iter"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ottrec/scraper/cachelink"
	"github.com/ottrec/scraper/schema"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"
)

// parseScheduleGroup parses a schedule group.
func parseScheduleGroup(loc ref, page facilityPage, facilityName string, section facilityPageSection) (msg *schema.ScheduleGroup, xerrs []string) {
	if loc != (ref{Path: loc.Path}) {
		panic("wtf")
	}
	loc.Section, loc.Label = section.Index, section.Label
	for _, xerr := range section.Errors {
		xerrs = append(xerrs, loc.section(xerr))
	}

	var group schema.ScheduleGroup_builder
	group.Label = section.Label
	group.XTitle = extractScheduleGroupTitle(section.Label)
	group.ScheduleChangesHtml = section.ChangesHTML

	// reservation links are the buttons labelled as such, or linking to the
	// reservation system
	for _, btn := range section.Buttons {
		label := normalizeText(btn.Label, false, false)

		switch {
		case strings.Contains(strings.ToLower(label), "reserve a spot"):
		case strings.Contains(strings.ToLower(btn.Href), "reservation.frontdesksuite.ca"):
		default:
			continue
		}

		var burl string
		if btn.Href == "" {
			xerrs = append(xerrs, loc.section(fmt.Sprintf("parse reservation button for schedule group %q: href is empty", group.Label)))
		} else if u, err := resolveHref(page.URL, page.BaseHref, btn.Href); err != nil {
			xerrs = append(xerrs, loc.section(fmt.Sprintf("parse reservation button for schedule group %q: failed to parse href: %v", group.Label, err)))
		} else {
			burl = u.String()
		}

		var link schema.ReservationLink_builder
		link.Label = label
		link.Url = burl
		group.ReservationLinks = append(group.ReservationLinks, link.Build())
	}

	// reservations not required text is only trusted before the first
	// schedule (between two schedules, it's ambiguous)
	for _, p := range section.Lead {
		if req, ok := parseReservationRequirement(p); ok {
			if req {
				// only if we have schedules
				if len(group.ReservationLinks) == 0 && len(section.Tables) != 0 {
					slog.Warn("unexpected top-level reservation required text without reservation links")
					xerrs = append(xerrs, loc.section("unexpected top-level reservation required text without reservation links"))
				}
				continue
			}
			if group.XNoresv {
				slog.Warn("multiple top-level reservation not required text")
			}
			group.XNoresv = true
		}
	}

	for i, table := range section.Tables {
		loc.Table = i
		schedule, xerrs1 := parseSchedule(loc, table, facilityName)
		if schedule != nil {
			group.Schedules = append(group.Schedules, schedule)
		}
		for _, xerr := range xerrs1 {
			xerrs = append(xerrs, fmt.Sprintf("group %q: %s", group.Label, xerr))
		}
	}
	return group.Build(), xerrs
}

var monthNameRe = regexp.MustCompile(`(?i)\b(january|february|march|april|may|june|july|august|september|october|november|december)\b`)

// scheduleCaption gets the caption for a schedule table. Some pages put it in a
// paragraph before the table instead of a caption element, so fall back to that
// if it looks like a caption rather than unrelated text, i.e., it has a month
// name, or the facility name and no sentence punctuation (after normalization).
//
// This was first seen on 2026-08-21, affecting 6/54 of the added fall
// schedules. Interestingly, there was also a bunch of MS Office HTML junk on
// those too. This was confirmed to be a mistake on 2026-08-26, but I'm keeping
// the edge case handling here since it's simple and unlikely to result in false
// positives (and I don't trust the city staff not to do it again).
func scheduleCaption(table facilityPageScheduleTable, facilityName string) string {
	if caption := normalizeText(oneLine(table.Caption), false, false); caption != "" {
		return caption
	}
	slog.Warn("missing or empty table <caption> element", "facility", facilityName)
	caption := normalizeText(oneLine(table.Before), false, false)
	if caption == "" {
		return ""
	}
	if monthNameRe.MatchString(caption) {
		slog.Warn("using previous <p> as caption since it has a month")
		return caption
	}
	if facilityName != "" && !strings.Contains(caption, ".") && strings.Contains(strings.ToLower(caption), strings.ToLower(facilityName)) {
		slog.Warn("using previous <p> as caption since it has the facility name and looks like one")
		return caption
	}
	return ""
}

// oneLine replaces the line separators in the text of a
// [facilityPageScheduleTable] with spaces.
func oneLine(s string) string {
	return strings.ReplaceAll(s, string(splitTimesSeqLineSep), " ")
}

var playFreeRe = regexp.MustCompile(`(?i)\*?\(?\s*Play\s+Free\s*\)?`)

// note: add more using "|" (explicitly listed to avoid dropping meaningful ones accidentally)
// note: only used for times, and is preserved in thw raw text for the dataset
var timeAnnotationRe = regexp.MustCompile(`(?i)\*?\(?\s*(?:no\s+instructor)\s*\)?`)

// parseSchedule parses a schedule table, returning nil on failure, and
// returning a slice of warnings/errors from parsing the schedule.
func parseSchedule(loc ref, table facilityPageScheduleTable, facilityName string) (msg *schema.Schedule, xerrs []string) {
	var schedule schema.Schedule_builder
	schedule.Caption = scheduleCaption(table, facilityName)

	// date range suffix
	name, date, ok := cutDateRange(schedule.Caption)
	if ok {
		schedule.XDate = date
		if r, ok := parseDateRange(date); ok {
			schedule.XFrom = new(int32(r.From))
			schedule.XTo = new(int32(r.To))
		} else {
			xerrs = append(xerrs, loc.table(fmt.Sprintf("schedule %q: failed to parse date range %q", schedule.Caption, date), table))
		}
	} else if monthNameRe.MatchString(schedule.Caption) || monthDayRe.MatchString(schedule.Caption) {
		xerrs = append(xerrs, loc.table(fmt.Sprintf("schedule %q: caption has a month name, but no date range was found", schedule.Caption), table))
	}
	// " schedule" suffix
	name = strings.TrimSpace(strings.TrimSuffix(strings.ToLower(name), " schedule"))
	// facility name prefix
	if x, ok := strings.CutPrefix(name, strings.ToLower(facilityName)); ok {
		name = x
	} else if x, y, ok := strings.Cut(name, "-"); ok && strings.HasPrefix(strings.ToLower(facilityName), x) {
		name = strings.TrimSpace(y) // e.g., "Jack Purcell Community Centre" with "Jack Purcell - swim and aquafit - January 6 to April 6"
		// note: we shouldn't try to parse the date range
		// (Month DD[, YYYY] to [Month ]DD[, YYYY] OR
		// until|starting Month DD[, YYYY]) since it's
		// manually written and the year isn't automatically
		// added when the year changes, so it's hard to know
		// if we parsed it correctly
	}
	name = strings.TrimLeft(name, " -")
	schedule.XName = strings.TrimLeft(name, " -")

	// header is first row with more than one cell
	header := slices.IndexFunc(table.Rows, func(cells []string) bool {
		return len(cells) > 1
	})
	if header == -1 {
		xerrs = append(xerrs, loc.table(fmt.Sprintf("failed to parse schedule %q: invalid table layout", schedule.Caption), table))
		return nil, xerrs
	}

	// header row (ignored, then one column per day)
	var wkdays []time.Weekday
	for i, cell := range table.Rows[header][1:] {
		hdr := strings.Join(strings.Fields(oneLine(cell)), " ")
		schedule.Days = append(schedule.Days, hdr)

		v, ok := parseLooseDate(hdr)
		if !ok {
			if y := strings.TrimSpace(playFreeRe.ReplaceAllString(hdr, "")); y != hdr {
				v, ok = parseLooseDate(y)
			}
		}
		if !ok {
			v = 0
			xerrs = append(xerrs, loc.cell(fmt.Sprintf("warning: failed to parse date from header %q", hdr), table, header, 1+i))
		}
		schedule.XDaydates = append(schedule.XDaydates, int32(v))

		wkday := time.Weekday(-1)
		for wd := range 7 {
			if strings.Contains(strings.ToLower(hdr), strings.ToLower(time.Weekday(wd).String())[:3]) {
				if wkday == -1 {
					wkday = time.Weekday(wd)
				} else {
					slog.Warn("multiple weekday matches for header, ignoring", "schedule", schedule.Caption, "header", hdr)
					wkday = -1 // multiple matches
					break
				}
			}
		}
		wkdays = append(wkdays, wkday)
	}

	// activity rows (label, then times for each day)
	for row, cells := range table.Rows[header+1:] {
		row += header + 1 // index in table.Rows
		if len(cells) != len(schedule.Days)+1 {
			xerrs = append(xerrs, loc.row(fmt.Sprintf("failed to parse schedule %q: row size mismatch", schedule.Caption), table, row))
			return nil, xerrs
		}

		var activity schema.Schedule_Activity_builder
		activity.Label = normalizeText(oneLine(cells[0]), false, false)
		activity.XName = cleanActivityName(oneLine(cells[0]))
		if _, resv, ok := cutReservationRequirement(activity.Label); ok {
			activity.XResv = new(resv)
		}

		for i, timesStr := range cells[1:] {
			wkday := wkdays[i]
			if wkday == -1 {
				xerrs = append(xerrs, loc.cell(fmt.Sprintf("warning: failed to parse weekday from header %q", schedule.Days[i]), table, header, 1+i))
			}

			timesStr = playFreeRe.ReplaceAllString(timesStr, "")
			if strings.Trim(strings.ToLower(strings.TrimSpace(oneLine(timesStr))), ".") == "closed" {
				timesStr = ""
			}

			times := []*schema.TimeRange{}
			for t := range splitTimesSeq(timesStr) {
				if strings.Map(func(r rune) rune {
					if unicode.IsSpace(r) {
						return -1
					}
					return r
				}, normalizeText(t, false, true)) == "n/a" {
					continue
				}
				var trange schema.TimeRange_builder
				trange.Label = strings.TrimSpace(normalizeText(t, false, false))
				if wkday != -1 {
					trange.XWkday = new(schema.Weekday(wkday))
				}
				r, ok := parseClockRange(t)
				if !ok {
					if u := timeAnnotationRe.ReplaceAllString(t, ""); u != t {
						if r, ok = parseClockRange(u); ok {
							slog.Warn("note: time range annotation ignored", "raw", t, "parsed", r)
						}
						// note: keep the original raw text
					}
				}
				if ok {
					trange.XStart = new(int32(r.Start))
					trange.XEnd = new(int32(r.End))
					if r.Start > 24*60 || r.End > 24*60 {
						slog.Warn("note: time range goes into the next day", "raw", t, "parsed", r)
					}
				} else if strings.Trim(t, "\u00a0") == "" {
					slog.Warn("failed to parse time range consisting of nbsps (probably a benign typo)", "range", t)
					xerrs = append(xerrs, loc.cell(fmt.Sprintf("warning: failed to parse blank time range %q (this is probably a typo)", t), table, row, 1+i))
				} else {
					slog.Warn("failed to parse time range", "range", t)
					xerrs = append(xerrs, loc.cell(fmt.Sprintf("warning: failed to parse time range %q", t), table, row, 1+i))
				}
				times = append(times, trange.Build())
			}
			activity.Days = append(activity.Days, schema.Schedule_ActivityDay_builder{
				Times: times,
			}.Build())
		}
		schedule.Activities = append(schedule.Activities, activity.Build())
	}
	if len(schedule.Activities) == 0 {
		xerrs = append(xerrs, loc.table(fmt.Sprintf("failed to parse schedule %q: invalid table layout", schedule.Caption), table))
		return nil, xerrs
	}
	return schedule.Build(), xerrs
}

const splitTimesSeqLineSep = '\x1e'

// splitTimesSeq yields time ranges from a schedule table cell, separated by
// commas, lines/block-elements (see [splitTimesSeqLineSep]), or both.
//
// A line only starts a new time range if the text on both sides of it has a
// dash (i.e., so "7 -<br>8 pm" doesn't get split incorrectly, and so typos
// aren't split unnecessarily making errors confusing).
//
// Blank ranges are skipped, except ones explicitly delimited with a comma, or
// where the whole cell itself is empty (so they still show as parse errors).
func splitTimesSeq(s string) iter.Seq[string] {
	type segment struct {
		str        string
		prev, next rune // delimiter, or zero for start/end
	}
	var (
		segments []segment
		prev     rune
		start    int
	)
	for i, r := range s {
		if r == ',' || r == splitTimesSeqLineSep {
			segments = append(segments, segment{s[start:i], prev, r})
			prev, start = r, i+utf8.RuneLen(r)
		}
	}
	segments = append(segments, segment{s[start:], prev, 0})

	empty := !slices.ContainsFunc(segments, func(sg segment) bool {
		return strings.TrimSpace(sg.str) != ""
	})

	hasDash := func(s string) bool {
		return strings.ContainsFunc(s, func(r rune) bool {
			return unicode.Is(unicode.Pd, r)
		})
	}

	return func(yield func(string) bool) {
		var (
			cur  string
			have bool
		)
		flush := func() bool {
			if !have {
				return true
			}
			t := cur
			cur, have = "", false
			return yield(t)
		}
		for _, sg := range segments {
			if sg.str == "" {
				continue
			}
			if strings.TrimSpace(sg.str) == "" {
				switch {
				case empty: // entire cell empty
				case sg.prev == ',' && sg.next == ',': // surrounded by commas
				case sg.prev == ',' && sg.next == 0: // trailing comma
				case sg.next == ',' && sg.prev == 0: // leading comma
				default:
					continue // skip
				}
				if !flush() {
					return
				}
				if !yield(sg.str) {
					return
				}
				continue
			}
			if have && sg.prev == splitTimesSeqLineSep && !(hasDash(cur) && hasDash(sg.str)) {
				cur += " " + sg.str // merge range with newline in it
				continue
			}
			if !flush() {
				return
			}
			cur, have = sg.str, true
		}
		flush()
	}
}

// normalizeText performs various transformations on s:
//   - remove invisible characters
//   - collapse some kinds of consecutive whitespace (excluding newlines unless requested, but including nbsp)
//   - replace all kinds of dashes with "-"
//   - perform unicode NFKC normalization
//   - optionally lowercase the string
//   - remove leading and trailing whitespace
func normalizeText(s string, newlines, lower bool) string {
	// normalize the string
	s = norm.NFKC.String(s)

	// transform characters
	s = strings.Map(func(r rune) rune {

		// remove zero-width spaces
		switch r {
		case '\u200b', '\ufeff', '\u200d', '\u200c':
			return -1
		}

		// replace some whitespace for collapsing later
		switch r {
		case '\n':
			if newlines {
				return r
			}
			fallthrough
		case ' ', '\t', '\v', '\f', '\u00a0':
			return ' '
		}
		if unicode.Is(unicode.Zs, r) {
			return ' '
		}

		// replace smart punctuation
		switch r {
		case '“', '”', '‟':
			return '"'
		case '\u2018', '\u2019', '\u201b':
			return '\''
		case '\u2039':
			return '<'
		case '\u203a':
			return '>'
		}

		// normalize all kinds of dashes
		if unicode.Is(unicode.Pd, r) {
			return '-'
		}

		// remove invisible characters
		if !unicode.IsGraphic(r) {
			return -1
		}

		// lowercase (or not)
		if lower {
			return unicode.ToLower(r)
		}
		return r
	}, s)

	// collapse consecutive whitespace
	s = string(slices.CompactFunc([]rune(s), func(a, b rune) bool {
		return a == ' ' && a == b
	}))

	// remove leading/trailing whitespace
	return strings.TrimSpace(s)
}

// extractScheduleGroupTitle extracts the title of the schedule group from a
// section title.
func extractScheduleGroupTitle(s string) (title string) {
	title = normalizeText(s, false, true)
	title = strings.TrimPrefix(title, "drop-in schedule")
	title = strings.TrimPrefix(title, "s ")
	title = strings.Trim(title, "- ")
	title = cases.Title(language.English).String(title)
	return
}

// ageRangeRe matches things like "12+", "(18+)", "(50 +)", and "(18+ years)",
// also capturing the surrounding dashes/whitespace and trailing "years)".
var ageRangeRe = regexp.MustCompile(`(^|[\s-]+)\(?(?:ages\s+)?([0-9]+)(?:\s*\+)(?:\s*(?:years?|yrs?)(?:\s+old)?)?\)?([\s(-]+|$)`)

// capture: pre-sep age post-sep

// cutAgeMin removes the age minimum from activity, returning it as an int.
func cutAgeMin(activity string) (string, int, bool) {
	if ms := ageRangeRe.FindAllStringSubmatch(activity, -1); len(ms) == 1 {
		var (
			whole   = ms[0][0]
			preSep  = ms[0][1]
			ageStr  = ms[0][2]
			postSep = ms[0][3]
		)
		if age, err := strconv.ParseInt(ageStr, 0, 10); err == nil && age > 0 && age < 150 {
			sep := cmp.Or(preSep, postSep)
			if sep != "" && strings.TrimSpace(sep) == "" {
				if strings.TrimSpace(postSep) == "" {
					sep = " " // collapse if all whitespace
				} else {
					sep = postSep // pre is all whitespace, but post isn't
				}
			}
			return strings.TrimSpace(strings.ReplaceAll(activity, whole, sep)), int(age), true
		}
	}
	return activity, -1, false
}

// cutReservationRequirement removes the reservations (not) required text
// (prefixed by an asterisk or a dash) from activity (dashes first seen on
// 2026-12 on purcell, macquarrie).
func cutReservationRequirement(activity string) (string, bool, bool) {
	for _, sep := range []string{"*", "-"} {
		if before, after, ok := strings.CutLast(activity, sep); ok {
			if req, ok := parseReservationRequirement(after); ok {
				return strings.TrimSpace(before), req, true
			}
		}
	}
	return activity, false, false
}

// parseReservationRequirement parses a single reservation requirement string.
func parseReservationRequirement(s string) (bool, bool) {
	switch strings.Trim(normalizeText(s, false, true), "*. ()") {
	case "reservations not required", "reservation not required", "reservation is not required", "reservations are not required":
		return false, true
	case "reservations required", "reservation required", "requires reservations", "requires reservation", "reservation is required", "reservations are required":
		return true, true
	}
	return false, false
}

// reducedCapacityRe matches "reduced" or "reduced capacity" at the beginning or
// end of a string, optionally with spaces/dashes joining it to the rest of the
// string.
var reducedCapacityRe = regexp.MustCompile(`(?i)(?:^reduced(?:\s* capacity)?[\s-]*|[\s-]*reduced(?:\s* capacity)?$)`)

// cutReducedCapacity removes the reduced capacity text from activity. The
// activity name should have already been normalized and lowercased.
func cutReducedCapacity(activity string) (string, bool) {
	x := reducedCapacityRe.ReplaceAllLiteralString(activity, "")
	return x, x != activity
}

// activityReplacer normalizes word tenses and punctuation in activity names.
// The string should have already been normalized and lowercased.
var activityReplacer = strings.NewReplacer(
	"swimming", "swim",
	"aqualite", "aqua lite",
	"skating", "skate",
	"pick up ", "pick-up ",
	"pickup ", "pick-up ",
	"sport ", "sports ",
	" - courts", " court",
	" - court", " court",
	"®", "",
)

// cleanActivityName cleans up activity names.
func cleanActivityName(activity string) string {
	activity = normalizeText(activity, false, true)
	activity, _, _ = cutReservationRequirement(activity)
	activity, age, hasAge := cutAgeMin(activity)
	activity, reduced := cutReducedCapacity(activity)
	activity = activityReplacer.Replace(activity)
	if hasAge {
		activity = strings.TrimRight(activity, "- ") + " " + strconv.Itoa(age) + "+"
	}
	if reduced {
		activity += " - reduced capacity"
	}
	activity = normalizeText(activity, false, false)
	activity = strings.Trim(activity, "*- ")
	return activity
}

// parseClockRange parses a time range for an activity.
func parseClockRange(s string) (r schema.ClockRange, ok bool) {
	strict := false

	s = strings.ReplaceAll(normalizeText(s, false, true), " ", "")
	s = strings.TrimRight(s, ".") // the source sometimes ends a line with a period rather than a comma

	// TODO: rewrite this all now that I've decided how the edge cases should behave

	parseSeparator := func(s string) (s1, s2 string, ok bool) {
		return stringsCutFirst(s, "-", "to")
	}

	parsePart := func(s string, mdef byte) (t schema.ClockTime, m byte, special, ok bool) {
		switch s {
		case "midnight":
			return schema.MakeClockTime(0, 0), 'a', true, true // midnight implies am
		case "noon":
			return schema.MakeClockTime(12, 0), 'p', true, true // noon implies pm
		}
		sh, sm, ok := strings.Cut(s, "h") // french time
		if !ok {
			if len(s) == 4 && strings.TrimFunc(s, func(r rune) bool { return r >= '0' && r <= '9' }) == "" {
				sh, sm, m = s[:2], s[2:], 0 // military time
			} else {
				if s, ok = strings.CutSuffix(s, "pm"); ok {
					if !strict {
						for {
							x, ok := strings.CutSuffix(strings.TrimRight(s, " "), "pm")
							if !ok {
								break
							}
							s = x // be lenient about duplicate pm suffixes
						}
					}
					m = 'p' // 12h pm
				} else if s, ok = strings.CutSuffix(s, "am"); ok {
					if !strict {
						for {
							x, ok := strings.CutSuffix(strings.TrimRight(s, " "), "am")
							if !ok {
								break
							}
							s = x // be lenient about duplicate am suffixes
						}
					}
					m = 'a' // 12h am
				} else {
					m = mdef // 24h or assumed am/pm
				}
				sh, sm, ok = strings.Cut(s, ":")
				if !ok {
					sm = "00" // no minute
				}
			}
		}
		if len(sh) > 2 || len(sm) > 2 {
			return 0, 0, false, false // invalid hour/minute length
		}
		hh, err := strconv.ParseInt(sh, 10, 0)
		if err != nil {
			return 0, 0, false, false // invalid hour
		}
		if m != 0 {
			if hh < 1 || hh > 12 {
				return 0, 0, false, false // invalid 12h hour
			}
			switch m {
			case 'p':
				if hh < 12 {
					hh += 12
				}
			case 'a':
				if hh == 12 {
					hh = 0
				}
			}
		} else {
			if hh < 0 || hh > 23 {
				return 0, 0, false, false // invalid 24h hour
			}
		}
		mm, err := strconv.ParseInt(sm, 10, 0)
		if err != nil {
			return 0, 0, false, false // invalid minute
		}
		if mm < 0 || mm > 59 {
			return 0, 0, false, false // invalid 24h minute
		}
		return schema.MakeClockTime(int(hh), int(mm)), m, false, true
	}

	if s == "" {
		return r, false // empty
	}
	s1, s2, ok := parseSeparator(s)
	if !ok {
		return r, false // single time
	}
	if !strict {
		for {
			s2a, s2b, ok := parseSeparator(s2)
			if !ok {
				break // no extraneous separators
			}
			if strings.TrimSpace(s2a) != "" || strings.TrimSpace(s2b) == "" {
				break // junk on the left side, or nothing on the right side
			}
			s2 = s2b // be lenient about extraneous separators with nothing in between (it's a frequent typo)
		}
	}
	if s1 == "" || s2 == "" {
		return r, false // open range
	}
	t1, m1, sp1, ok := parsePart(s1, 0)
	if !ok {
		return r, false // invalid lhs
	}
	t2, m2, sp2, ok := parsePart(s2, 0)
	if !ok {
		return r, false // invalid rhs
	}
	if sp1 && (t1 == 0 || t1 == 12*60) && !sp2 && m2 == 0 && (t2%(12*60) < 3*60) {
		// LHS is noon/midnight and RHS is XX:XX where it's less than 3h after if parsed with corresponding AM/PM
		t2, m2, sp2 = t2%(12*60), m1, false
		if m2 == 'p' {
			t2 += 12 * 60
		}
	}
	if m1 != 0 && m2 == 0 {
		return r, false // ambiguous lhs 12h and rhs 24h
	}
	if m1 == 0 && t1 >= 13*60 && m2 != 0 {
		return r, false // ambiguous lhs 24h and rhs 12h
	}
	if m1 == 0 && m2 == 'a' && t2 < 60 && t1 >= 12*60 && t1 < 13*60 {
		t1 -= 12 * 60 // RHS is 12:XX AM and LHS is 12:XX
	}
	if m1 == 0 && m2 != 0 {
		// only if lhs is before rhs AND the difference is greater than 12h
		if t1 < t2 && t2-t1 >= 12*60 {
			t1, m1, sp1, ok = parsePart(s1, m2) // reparse lhs with 12h rhs am/pm
			if !ok {
				return r, false // lhs hour is now invalid
			}
			_ = m1
			_ = sp1
		}
	}
	if t1 == t2 {
		return r, false // zero range
	}
	if t1 > t2 {
		t2 += 24 * 60 // next day
	}
	return schema.ClockRange{Start: t1, End: t2}, true
}

func makeCutDateRangeRe(alt, nosep bool) *regexp.Regexp {
	var b strings.Builder
	b.WriteString(`(?i)`) // case-insensitive
	b.WriteString(`^`)    // anchor
	b.WriteString(`\s*`)  // trim whitespace
	if alt {
		b.WriteString(`([^0-9,]+)`) // prefix (greedy, but exclude numbers and commas since they aren't usually in the label, and to ensure we don't accidentally remove a date)
	} else {
		b.WriteString(`(.+?)`) // prefix (non-greedy, won't accidentally cut out part of the date)
	}
	if nosep {
		b.WriteString(`[ -]*`) // separator (optional, last resort attempt if no date range found)
	} else {
		b.WriteString(`[ -]*[-][ -]*`) // separator (spaces/dashes around at least one dash)
	}
	b.WriteString(`((?:(?:[a-z]+|)\s*)?`) // date range modifier
	b.WriteString(`(?:`)                  // start of date range:
	b.WriteString(`(?:`)                  // ... month
	for i := range 12 {
		x := time.Month(1 + i).String()
		if i != 0 {
			b.WriteString(`|`)
		}
		b.WriteString(x[:3]) // first 3
		b.WriteString(`|`)
		b.WriteString(x) // or the whole thing
	}
	b.WriteString(`)(?:$|[ ,])`) // ... ... followed by a space or comma or end
	b.WriteString(`|(?:`)        // ... or weekday
	for i := range 7 {
		x := time.Weekday(i).String()
		if i != 0 {
			b.WriteString(`|`)
		}
		b.WriteString(x[:3]) // first 3
		b.WriteString(`|`)
		b.WriteString(x) // or the whole thing
	}
	b.WriteString(`)(?:$|[ ,])`) // ... ... followed by a space or comma or end
	b.WriteString(`).*)`)        // and the rest
	b.WriteString(`\s*`)         // trim whitespace
	b.WriteString(`$`)           // anchor
	return regexp.MustCompile(b.String())
}

var cutDateRangeRe = makeCutDateRangeRe(false, false)

var cutDateRangeAltRe = makeCutDateRangeRe(true, false)

var cutDateRangeNoSepRe = makeCutDateRangeRe(false, true)

var cutDateRangeNoSepAltRe = makeCutDateRangeRe(true, true)

func makeMonthDayRe(end bool) *regexp.Regexp {
	var b strings.Builder
	b.WriteString(`(?i)`)         // case-insensitive
	b.WriteString(`(?:^|[^a-z])`) // start of word
	b.WriteString(`(?:`)          // month
	for i := range 12 {
		x := time.Month(1 + i).String()
		if i != 0 {
			b.WriteString(`|`)
		}
		b.WriteString(x[:3]) // first 3
		for _, c := range x[3:] {
			b.WriteString(`(?:`) // and any number of the following ones
			b.WriteRune(c)
		}
		b.WriteString(strings.Repeat(`)?`, len(x)-3))
	}
	b.WriteString(`)`)
	b.WriteString(`\s*`)        // optional whitespace
	b.WriteString(`[0-9]{1,2}`) // day
	if end {
		b.WriteString(`(?:,?\s*2[0-9]{3})?`) // optional year
		b.WriteString(`$`)                   // anchor
	} else {
		b.WriteString(`(?:$|[^0-9])`) // end of number
	}
	return regexp.MustCompile(b.String())
}

var monthDayRe = makeMonthDayRe(false)

var monthDayEndRe = makeMonthDayRe(true)

// cutDateRange cuts s around the first match of spacs/dash characters followed
// by a month+space, day+space, or day+comma or day (3 letters) and a
// non-alphanumeric character. For best results, the string should have already
// been normalized.
//
// note: we do it this way so we can be sure we didn't leave part of a date
// behind with parseDateRange.
//
// If a cut date range leaves a month and day (and optionally a year) at the end
// of the prefix, it is rejected (to avoid silently losing half of a date range
// split with a dash instead of the usual "to", e.g., "... Blah January 4 - March
// 14").
func cutDateRange(s string) (prefix, dates string, ok bool) {
	if m := cutDateRangeRe.FindStringSubmatch(s); m != nil && !monthDayEndRe.MatchString(m[1]) {
		if _, dateValid := parseDateRange(m[2]); !dateValid {
			if alt := cutDateRangeAltRe.FindStringSubmatch(s); alt != nil {
				if _, altDateValid := parseDateRange(alt[2]); altDateValid {
					return strings.TrimSpace(alt[1]), alt[2], true
				}
			}
		}
		return m[1], m[2], true
	}
	// fallback if the date range isn't prefixed by a dash, and implying it
	// would result in a open or closed date range (but not a single date for
	// now, since that is more likely to be a truncated date range)
	for _, re := range []*regexp.Regexp{cutDateRangeNoSepRe, cutDateRangeNoSepAltRe} {
		if m := re.FindStringSubmatch(s); m != nil && !monthDayEndRe.MatchString(m[1]) {
			if r, dateValid := parseDateRange(m[2]); dateValid && r.From != r.To {
				return strings.TrimSpace(m[1]), m[2], true
			}
		}
	}
	return s, "", false
}

// parseDateRange parses a schedule date range. If successful, the range will
// always have at least the month and day set on one side.
func parseDateRange(s string) (r schema.DateRange, ok bool) {
	s = normalizeText(s, false, true)

	var starting, until bool
	if s, starting = strings.CutPrefix(s, "starting "); !starting {
		s, until = strings.CutPrefix(s, "until ")
	}

	var and, to bool
	leftStr, rightStr, to := strings.Cut(s, " to ")
	if !to {
		leftStr, rightStr, and = strings.Cut(s, " and ")
	}
	if (and || to) && (starting || until) {
		return r, false // can't both be a range and a one-sided date
	}

	parsePart := func(s string) (schema.Date, bool) {
		d, ok := parseLooseDate(s)
		if !ok {
			return d, false
		}
		if _, hasDay := d.Day(); !hasDay {
			return d, false
		}
		if _, hasMonth := d.Month(); !hasMonth {
			return d, false
		}
		return d, true
	}

	left, ok := parsePart(leftStr)
	if !ok && !to && !and && !starting && !until && strings.Count(s, "-") == 1 && strings.Contains(s, " - ") {
		// fallback for "to" date ranges separated with a dash, but only if
		// there's a space on both sides and it isn't a valid single date
		// (parseLooseDate accepts dashes between the parts of a date)
		leftStr, rightStr, to = strings.Cut(s, " - ")
		left, ok = parsePart(leftStr)
	}
	if !ok {
		return r, false // failed to parse left side or single
	}

	switch {
	case to, and: // ... and/to ...
		var right schema.Date
		if and {
			if _, hasYear := left.Year(); hasYear {
				return r, false // cannot have year for an "and" range
			}
		}
		if day, err := strconv.ParseInt(rightStr, 10, 0); err == nil && day >= 1 && day <= 32 {
			year, hasYear := left.Year()
			if !hasYear {
				year = 0
			}
			month, hasMonth := left.Month()
			if !hasMonth {
				month = 0
			}
			if and {
				leftDay, hasLeftDay := left.Day()
				if !hasLeftDay {
					return r, false // must have left day for an "and" range
				}
				if leftDay+1 != int(day) {
					return r, false // right day must be 1 more than the left day for an "and" range
				}
			}
			right, ok = schema.MakeDate(year, month, int(day), -1), true
		} else if and {
			return r, false // must only have day number for an "and" range
		} else {
			right, ok = parsePart(rightStr)
		}
		if !ok {
			return r, false // failed to parse right side
		}
		r.From = left
		r.To = right

	case starting: // starting ...
		r.From = left

	case until: // until ...
		r.To = left

	default: // ...
		r.From = left
		r.To = left
	}
	return r, true
}

// parseLooseDate attempts to loosely parse an incomplete date string. The date
// string must contain only any of the month, day, year, and/or weekday. It
// returns false if there is any unparsed text or ambiguity.
func parseLooseDate(s string) (schema.Date, bool) {
	var (
		yyyy int
		mm   time.Month
		dd   int
		w    time.Weekday = -1
	)
	for seg := range strings.FieldsFuncSeq(normalizeText(s, false, true), func(r rune) bool {
		return r == '.' || r == ',' || r == '-' || unicode.IsSpace(r)
	}) {
		var (
			segMonth time.Month
			segWkday time.Weekday = -1
		)
		switch seg {
		case "sun", "sunday":
			segWkday = time.Sunday
		case "mon", "monday":
			segWkday = time.Monday
		case "tue", "tuesday":
			segWkday = time.Tuesday
		case "wed", "wednesday":
			segWkday = time.Wednesday
		case "thu", "thursday":
			segWkday = time.Thursday
		case "fri", "friday":
			segWkday = time.Friday
		case "sat", "saturday":
			segWkday = time.Saturday
		case "jan", "january":
			segMonth = time.January
		case "feb", "february":
			segMonth = time.February
		case "mar", "march":
			segMonth = time.March
		case "apr", "april":
			segMonth = time.April
		case "may":
			segMonth = time.May
		case "jun", "june":
			segMonth = time.June
		case "jul", "july":
			segMonth = time.July
		case "aug", "august":
			segMonth = time.August
		case "sep", "september":
			segMonth = time.September
		case "oct", "october":
			segMonth = time.October
		case "nov", "november":
			segMonth = time.November
		case "dec", "december":
			segMonth = time.December
		}
		if segMonth != 0 {
			if mm != 0 {
				return 0, false // duplicate month
			}
			mm = segMonth
			continue
		}
		if segWkday != -1 {
			if w != -1 && w != segWkday {
				return 0, false // conflicting weekday
			}
			// tolerate duplicate weekday typo, e.g., "Tuesday, Tuesday, June
			// 23" (plant, 2026-06-23)
			w = segWkday
			continue
		}
		if len(seg) == 4 && seg[0] == '2' {
			if n, err := strconv.ParseInt(seg, 10, 0); err == nil {
				if n < 2000 || n >= 3000 {
					return 0, false // year out of range
				}
				if yyyy != 0 {
					return 0, false // duplicate year
				}
				yyyy = int(n)
				continue
			}
		}
		if len(seg) == 2 || len(seg) == 1 {
			if n, err := strconv.ParseInt(seg, 10, 0); err == nil {
				if n < 1 || n > 31 {
					return 0, false // day out of range
				}
				if dd != 0 {
					return 0, false // duplicate day
				}
				dd = int(n)
				continue
			}
		}
		return 0, false // unparsed segment
	}
	d := schema.MakeDate(yyyy, mm, dd, w)
	return d, d.IsValid() // checks that it's nonzero, that the weekday/day is valid for the month/year if specified
}

// stringsCutFirst is like [strings.Cut], but selects the earliest of multiple
// possible separators.
func stringsCutFirst(s string, sep ...string) (before, after string, ok bool) {
	sn, si := 0, -1
	for _, sep := range sep {
		if i := strings.Index(s, sep); i >= 0 {
			if si < 0 || i < si {
				sn, si = len(sep), i
			}
		}
	}
	if si >= 0 {
		return s[:si], s[si+sn:], true
	}
	return s, "", false
}

// ref creates permalinks for error suffixes.
type ref struct {
	Path    string // escaped path of the page URL
	Section int    // facilityPageSection.Index
	Label   string // facilityPageSection.Label
	Table   int    // index in facilityPageSection.Tables
}

func (l ref) page(msg string) string {
	return l.suffix(msg, cachelink.LevelPage, facilityPageScheduleTable{}, 0, 0)
}

func (l ref) section(msg string) string {
	return l.suffix(msg, cachelink.LevelSection, facilityPageScheduleTable{}, 0, 0)
}

func (l ref) table(msg string, t facilityPageScheduleTable) string {
	return l.suffix(msg, cachelink.LevelTable, t, 0, 0)
}

func (l ref) row(msg string, t facilityPageScheduleTable, row int) string {
	return l.suffix(msg, cachelink.LevelRow, t, row, 0)
}

func (l ref) cell(msg string, t facilityPageScheduleTable, row, cell int) string {
	return l.suffix(msg, cachelink.LevelCell, t, row, cell)
}

func (l ref) suffix(msg string, level int, t facilityPageScheduleTable, row, cell int) string {
	text := func(r, c int) string {
		if r < len(t.Rows) && c < len(t.Rows[r]) {
			return t.Rows[r][c]
		}
		return ""
	}
	// one content field per level
	fields := []string{l.Path, l.Label, t.Caption, text(row, 0), text(0, cell)}
	return cachelink.AppendSuffix(msg, cachelink.Tail{
		Level:   level,
		Section: l.Section,
		Table:   l.Table,
		Row:     row,
		Cell:    cell,
	}, cachelink.Content(fields[:level+1]...))
}
