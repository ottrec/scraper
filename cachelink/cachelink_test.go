package cachelink

import (
	"errors"
	"hash/crc32"
	"slices"
	"strings"
	"testing"
	"time"
)

// sample: blank Indoor Cycling for Dec 19 on the Ray Friel Recreation Complex
// page on 2026-12-13 23:05
var (
	refTime   = time.Date(2026, 12, 14, 4, 5, 22, 0, time.UTC)
	refHead   = Head{Time: refTime, Page: 46}
	refTail   = Tail{Level: LevelCell, Section: 1, Table: 0, Row: 11, Cell: 1}
	refFields = []string{
		"/en/recreation-and-parks/facilities/place-listing/ray-friel-recreation-complex",
		"Drop-in schedule - Winter Break",
		"Ray Friel Recreation Complex - all drop-ins - December 19 to 25",
		"Indoor Cycling",
		"Saturday, December 19",
	}
	refCanonical = []string{
		"enrecreationandparksfacilitiesplacelistingrayfrielrecreationcomplex",
		"dropinschedulewinterbreak",
		"rayfrielrecreationcomplexalldropinsdecember19to25",
		"indoorcycling",
		"saturdaydecember19",
	}
)

const refLink = "c1cdq21ek10b1j"

func TestReference(t *testing.T) {
	for i, f := range refFields {
		if got := string(appendNormalizedASCII(nil, f)); got != refCanonical[i] {
			t.Errorf("canonical field %d = %q, want %q", i, got, refCanonical[i])
		}
	}
	if got := crc32.ChecksumIEEE([]byte(strings.Join(refCanonical, "\x00"))); got != 0xa6615cc9 {
		t.Errorf("crc = %08x, want a6615cc9", got)
	}
	content := Content(refFields...)
	if content != 9 {
		t.Errorf("Content = %d, want 9", content)
	}
	if got := Content(refCanonical...); got != 9 {
		t.Errorf("Content of canonical fields = %d, want 9", got)
	}
	if got := b32enc(refHead.values()); got != "c1cdq21e" {
		t.Errorf("head = %q, want c1cdq21e", got)
	}
	if got := refHead.String(); got != "c1cdq21ek" {
		t.Errorf("Head.String = %q, want c1cdq21ek", got)
	}
	if got := refTail.String(); got != "10b1" {
		t.Errorf("Tail.String = %q, want 10b1", got)
	}
	if got := b32[check(refTail.values())]; got != 'v' {
		t.Errorf("check of tail = %q, want v", got)
	}
	if got := b32[refTail.Check(content)]; got != 'j' {
		t.Errorf("k2 = %q, want j", got)
	}
	if got := refTail.Encode(content); got != "10b1j" {
		t.Errorf("Tail.Encode = %q, want 10b1j", got)
	}
	if got := refTail.ID(); got != "!10b1" {
		t.Errorf("Tail.ID = %q, want !10b1", got)
	}
	if got := Encode(refHead, refTail, content); got != refLink {
		t.Errorf("Encode = %q, want %q", got, refLink)
	}
	if got := AppendSuffix("x", refTail, content); got != "x !10b1j" {
		t.Errorf("AppendSuffix = %q, want %q", got, "x !10b1j")
	}

	l, err := Parse(refLink)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if want := time.Date(2026, 12, 13, 23, 4, 0, 0, TZ); !l.Head.Time.Equal(want) || l.Head.Time.Location() != TZ {
		t.Errorf("Head.Time = %v, want %v", l.Head.Time, want)
	}
	if want := time.Date(2026, 12, 13, 23, 6, 0, 0, TZ); !l.Head.NextSlot().Equal(want) {
		t.Errorf("Head.NextSlot = %v, want %v", l.Head.NextSlot(), want)
	}
	if refTime.Before(l.Head.Time) || !refTime.Before(l.Head.NextSlot()) {
		t.Errorf("%v not in slot %v to %v", refTime, l.Head.Time, l.Head.NextSlot())
	}
	if l.Head.Page != 46 {
		t.Errorf("Head.Page = %d, want 46", l.Head.Page)
	}
	if l.Tail != refTail {
		t.Errorf("Tail = %+v, want %+v", l.Tail, refTail)
	}
	if l.Check != 18 {
		t.Errorf("Check = %d, want 18", l.Check)
	}
	if got := l.String(); got != refLink {
		t.Errorf("Link.String = %q, want %q", got, refLink)
	}
	for c := range byte(32) {
		if got, want := l.Verify(c), c == content; got != want {
			t.Errorf("Verify(%d) = %v, want %v", c, got, want)
		}
	}
}

func TestContent(t *testing.T) {
	for _, tc := range []struct {
		a, b []string
		same bool
	}{
		{[]string{"/a/b"}, []string{"AB"}, true},
		{[]string{"a\u00a0b \u2013 cé\n"}, []string{"abc"}, true},
		{[]string{"ab", "c"}, []string{"a", "bc"}, false},
		{[]string{"a"}, []string{"a", ""}, false},
		{[]string{"lane1"}, []string{"laneq"}, false},
	} {
		if got := Content(tc.a...) == Content(tc.b...); got != tc.same {
			t.Errorf("Content(%q) == Content(%q) is %v, want %v", tc.a, tc.b, got, tc.same)
		}
	}
	if got := Content(); got != 0 {
		t.Errorf("Content() = %d, want 0", got)
	}
	if got, want := Content("a", "b"), byte(crc32.ChecksumIEEE([]byte("a\x00b"))&31); got != want {
		t.Errorf("Content(a, b) = %d, want %d", got, want)
	}
}

// from ottrec/data cache commits
var testHeads = []Head{
	refHead,
	{time.Date(2025, 1, 1, 0, 0, 0, 0, TZ), 0},
	{time.Date(2025, 4, 12, 9, 31, 7, 0, TZ), 131},
	{time.Date(2026, 12, 13, 11, 5, 14, 0, TZ), 271},
	{time.Date(2031, 10, 31, 21, 30, 0, 0, TZ), 1000},
	{time.Date(2056, 12, 31, 23, 59, 59, 0, TZ), 1023},
}

func TestHeadCheck(t *testing.T) {
	for _, h := range testHeads {
		word := h.String()
		if len(word) != headLen+1 {
			t.Fatalf("Head.String = %q, want %d characters", word, headLen+1)
		}
		v, err := b32dec(word)
		if err != nil {
			t.Fatal(err)
		}
		if horner(v) != 0 {
			t.Errorf("%s: horner not zero", word)
		}
		link := word + b32[:1]
		if _, err := Parse(link); err != nil {
			t.Errorf("Parse(%q): %v", link, err)
		}
		reject := func(what string, w []byte) {
			t.Helper()
			if horner(w) == 0 {
				t.Errorf("%s: %s %s horner zero", word, what, b32enc(w))
			}
			if _, err := Parse(b32enc(w) + b32[:1]); !errors.Is(err, ErrInvalid) {
				t.Errorf("%s: %s %s: err = %v, want ErrInvalid", word, what, b32enc(w), err)
			}
		}
		for i := range v {
			for d := range byte(32) {
				if d == v[i] {
					continue
				}
				w := slices.Clone(v)
				w[i] = d
				reject("substitution", w)
			}
			for j := i + 1; j < len(v); j++ {
				if v[i] == v[j] {
					continue
				}
				w := slices.Clone(v)
				w[i], w[j] = w[j], w[i]
				reject("transposition", w)
			}
		}
	}
}

func TestRoundTrip(t *testing.T) {
	ords := []int{0, 1, 30, 31, 32, 62, 63}
	var tails []Tail
	tails = append(tails, Tail{})
	for _, s := range ords {
		tails = append(tails, Tail{Level: LevelSection, Section: s})
		for _, tb := range ords {
			tails = append(tails, Tail{Level: LevelTable, Section: s, Table: tb})
			for _, r := range ords {
				tails = append(tails, Tail{Level: LevelRow, Section: s, Table: tb, Row: r})
				for _, c := range ords {
					tails = append(tails, Tail{Level: LevelCell, Section: s, Table: tb, Row: r, Cell: c})
				}
			}
		}
	}
	for i, tail := range tails {
		h := testHeads[i%len(testHeads)]
		if i%2 == 0 {
			h.Page = 1023 * (i / 2 % 2)
		}
		content := byte(i % 32)
		s := Encode(h, tail, content)
		if want := headLen + 1 + len(tail.String()) + 1; len(s) != want {
			t.Fatalf("Encode(%+v, %+v) = %q, want %d characters", h, tail, s, want)
		}
		l, err := Parse(s)
		if err != nil {
			t.Fatalf("Parse(%q): %v", s, err)
		}
		if !l.Head.Time.Equal(Slot(h.Time)) || l.Head.Page != h.Page {
			t.Errorf("Parse(%q).Head = %+v, want %v page %d", s, l.Head, Slot(h.Time), h.Page)
		}
		if l.Tail != tail {
			t.Errorf("Parse(%q).Tail = %+v, want %+v", s, l.Tail, tail)
		}
		if !l.Verify(content) || l.Verify(content^1) {
			t.Errorf("Parse(%q): Verify does not check content %d", s, content)
		}
		if l.String() != s {
			t.Errorf("Parse(%q).String() = %q", s, l.String())
		}

		enc := tail.Encode(content)
		pt, k2, err := ParseTail(enc)
		if err != nil {
			t.Fatalf("ParseTail(%q): %v", enc, err)
		}
		if pt != tail || k2 != tail.Check(content) {
			t.Errorf("ParseTail(%q) = %+v, %d, want %+v, %d", enc, pt, k2, tail, tail.Check(content))
		}
		if s != h.String()+enc {
			t.Errorf("Encode = %q, want head %q and tail %q", s, h.String(), enc)
		}
		if want := "!" + tail.String(); tail.Level != LevelPage && tail.ID() != want {
			t.Errorf("ID = %q, want %q", tail.ID(), want)
		}
	}
}

func TestTailText(t *testing.T) {
	for _, tc := range []struct {
		tail Tail
		want string
	}{
		{Tail{}, ""},
		{Tail{Level: LevelPage, Section: 5, Table: 5}, ""},
		{Tail{Level: LevelSection, Section: 0}, "0"},
		{Tail{Level: LevelSection, Section: 30}, "y"},
		{Tail{Level: LevelSection, Section: 31}, "z0"},
		{Tail{Level: LevelSection, Section: 33, Table: 9}, "z2"},
		{Tail{Level: LevelTable, Section: 61, Table: 62}, "zyzz0"},
		{Tail{Level: LevelRow, Section: 1, Table: 0, Row: 32}, "10z1"},
		{Tail{Level: LevelCell, Section: 1, Table: 0, Row: 11, Cell: 1}, "10b1"},
		{Tail{Level: LevelCell, Section: 31, Table: 31, Row: 31, Cell: 93}, "z0z0z0zzz0"},
	} {
		if got := tc.tail.String(); got != tc.want {
			t.Errorf("%+v: String = %q, want %q", tc.tail, got, tc.want)
		}
		id := ""
		if tc.tail.Level != LevelPage {
			id = "!" + tc.want
		}
		if got := tc.tail.ID(); got != id {
			t.Errorf("%+v: ID = %q, want %q", tc.tail, got, id)
		}
	}
	if got := (Tail{}).Encode(9); got != "9" {
		t.Errorf("page Encode = %q, want 9", got)
	}
}

func TestInvalid(t *testing.T) {
	for _, h := range []Head{
		{},
		{time.Date(2024, 12, 31, 23, 59, 59, 0, TZ), 0},
		{time.Date(2025, 1, 1, 4, 59, 59, 0, time.UTC), 0},
		{time.Date(2057, 1, 1, 0, 0, 0, 0, TZ), 0},
		{refTime, -1},
		{refTime, 1024},
	} {
		if h.Valid() || h.String() != "" || Encode(h, refTail, 0) != "" {
			t.Errorf("head %+v is valid", h)
		}
	}
	for _, tail := range []Tail{
		{Level: -1},
		{Level: 5},
		{Level: LevelSection, Section: -1},
		{Level: LevelCell, Cell: -1},
	} {
		if tail.Valid() || tail.String() != "" || tail.ID() != "" || tail.Encode(0) != "" || Encode(refHead, tail, 0) != "" {
			t.Errorf("tail %+v is valid", tail)
		}
		if got := AppendSuffix("x", tail, 0); got != "x" {
			t.Errorf("AppendSuffix with %+v = %q", tail, got)
		}
		if (Link{refHead, tail, 0}).Verify(0) {
			t.Errorf("Verify with %+v", tail)
		}
	}
	if !(Tail{Level: LevelRow, Cell: -1}).Valid() {
		t.Error("index past level")
	}
}

func cachelink(head [headLen]byte, tail string) string {
	return b32enc(append(head[:], check(head[:]))) + tail
}

func TestParseLenient(t *testing.T) {
	want, err := Parse(refLink)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		"C1CDQ21EK10B1J",
		"c1cdQ21Ek10B1j",
		"cIcdq2Iek1ObIj",
		"cicdq2iekioblj",
		"cLcdq2LekLobLj",
		"clcdq2lekl0b1j",
		"c1cdq21ek1Ob1j",
	} {
		got, err := Parse(s)
		if err != nil {
			t.Errorf("Parse(%q): %v", s, err)
			continue
		}
		if got != want {
			t.Errorf("Parse(%q) = %+v, want %+v", s, got, want)
		}
		if got.String() != refLink {
			t.Errorf("Parse(%q).String() = %q, want %q", s, got.String(), refLink)
		}
	}
	for _, s := range []string{"10B1J", "IObLj", "lob1j"} {
		tail, k2, err := ParseTail(s)
		if err != nil || tail != refTail || k2 != 18 {
			t.Errorf("ParseTail(%q) = %+v, %d, %v", s, tail, k2, err)
		}
	}
}

func TestParseInvalid(t *testing.T) {
	const c = typeCacheLink
	for _, tc := range []struct {
		name, s, err string
	}{
		{"empty", "", "empty"},
		{"letter u", "c1cdq21ek10u1j", "character"},
		{"uppercase u", "c1cdq21ek10U1j", "character"},
		{"hyphen", "c1cdq-21ek10b1j", "character"},
		{"space", "c1cdq21ek 10b1j", "character"},
		{"trailing space", refLink + " ", "character"},
		{"non-ASCII", "c1cdq21ek10b1é", "character"},
		{"type only", "c", "too short"},
		{"head only", "c1cdq21e", "too short"},
		{"head and k1", "c1cdq21ek", "too short"},
		{"wrong k1", "c1cdq21em10b1j", "head check"},
		{"month 0", cachelink([headLen]byte{c, 1, 0, 13, 23, 2, 1, 14}, "0"), "time"},
		{"month 13", cachelink([headLen]byte{c, 1, 13, 13, 23, 2, 1, 14}, "0"), "time"},
		{"day 0", cachelink([headLen]byte{c, 1, 12, 0, 23, 2, 1, 14}, "0"), "time"},
		{"February 30", cachelink([headLen]byte{c, 1, 2, 30, 23, 2, 1, 14}, "0"), "does not exist"},
		{"February 29 2026", cachelink([headLen]byte{c, 1, 2, 29, 23, 2, 1, 14}, "0"), "does not exist"},
		{"April 31", cachelink([headLen]byte{c, 1, 4, 31, 23, 2, 1, 14}, "0"), "does not exist"},
		{"skipped hour", cachelink([headLen]byte{c, 1, 3, 8, 2, 15, 1, 14}, "0"), "does not exist"},
		{"hour 24", cachelink([headLen]byte{c, 1, 12, 13, 24, 2, 1, 14}, "0"), "time"},
		{"hour 31", cachelink([headLen]byte{c, 1, 12, 13, 31, 2, 1, 14}, "0"), "time"},
		{"minute 30", cachelink([headLen]byte{c, 1, 12, 13, 23, 30, 1, 14}, "0"), "time"},
		{"minute 31", cachelink([headLen]byte{c, 1, 12, 13, 23, 31, 1, 14}, "0"), "time"},
		{"type d", cachelink([headLen]byte{13, 1, 12, 13, 23, 2, 1, 14}, "0"), "unknown type"},
		{"type 0", cachelink([headLen]byte{0, 1, 12, 13, 23, 2, 1, 14}, "0"), "unknown type"},
		{"type z", cachelink([headLen]byte{typeMore, 1, 12, 13, 23, 2, 1, 14}, "0"), "unknown type"},
		{"type zc", "z" + refLink, "unknown type"},
		{"dangling z", "c1cdq21ekz0", "incomplete index"},
		{"dangling z after indexes", "c1cdq21ek10zz0", "incomplete index"},
		{"five indexes", "c1cdq21ek10b100", "too many indexes"},
		{"five indexes with z", "c1cdq21ekz1z1z1z1z10", "too many indexes"},
	} {
		l, err := Parse(tc.s)
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: Parse(%q) = %+v, %v, want ErrInvalid", tc.name, tc.s, l, err)
			continue
		}
		if !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%s: Parse(%q): %v, want %q", tc.name, tc.s, err, tc.err)
		}
		if l != (Link{}) {
			t.Errorf("%s: Parse(%q) = %+v with an error", tc.name, tc.s, l)
		}
	}

	// in range
	for _, s := range []string{
		cachelink([headLen]byte{c, 1, 12, 13, 23, 2, 1, 14}, "0"),
		cachelink([headLen]byte{c, 3, 2, 29, 23, 29, 31, 31}, "0"),
		cachelink([headLen]byte{c, 31, 12, 31, 0, 0, 0, 0}, "z"),
		cachelink([headLen]byte{c, 1, 3, 8, 3, 15, 1, 14}, "0"),
		"c1cdq21ekzzzz0zz1z2zy0",
	} {
		if _, err := Parse(s); err != nil {
			t.Errorf("Parse(%q): %v", s, err)
		}
	}

	for _, s := range []string{"", "zz", "1z0", "10b100", "10u1j", "10-1j", " 10b1j"} {
		if tail, k2, err := ParseTail(s); !errors.Is(err, ErrInvalid) {
			t.Errorf("ParseTail(%q) = %+v, %d, %v, want ErrInvalid", s, tail, k2, err)
		}
	}

	// special case
	if tail, k2, err := ParseTail("z"); err != nil || tail != (Tail{}) || k2 != 31 {
		t.Errorf("ParseTail(z) = %+v, %d, %v", tail, k2, err)
	}
}

func TestSuffix(t *testing.T) {
	content := Content(refFields...)
	for _, tc := range []struct {
		msg  string
		tail Tail
		c    byte
		want string
	}{
		{"failed to parse time range", refTail, content, "failed to parse time range !10b1j"},
		{"failed to parse time range", Tail{}, 9, "failed to parse time range !9"},
		{"page", Tail{}, 31, "page !z"},
		{"", Tail{Level: LevelSection, Section: 2}, 0, " !2" + string(b32[check([]byte{2})])},
		{"ends with one !10b1j", Tail{Level: LevelRow, Section: 31, Table: 0, Row: 63}, 4, ""},
		{"multiple\nlines: wow!", Tail{Level: LevelTable, Section: 0, Table: 1}, 17, ""},
	} {
		s := AppendSuffix(tc.msg, tc.tail, tc.c)
		if tc.want != "" && s != tc.want {
			t.Errorf("AppendSuffix(%q, %+v, %d) = %q, want %q", tc.msg, tc.tail, tc.c, s, tc.want)
		}
		rest, tail, ok := CutSuffix(s)
		if !ok || rest != tc.msg || tail != tc.tail.Encode(tc.c) {
			t.Errorf("CutSuffix(%q) = %q, %q, %v, want %q, %q", s, rest, tail, ok, tc.msg, tc.tail.Encode(tc.c))
			continue
		}
		pt, k2, err := ParseTail(tail)
		if err != nil || pt != tc.tail || k2 != tc.tail.Check(tc.c) {
			t.Errorf("ParseTail(%q) = %+v, %d, %v", tail, pt, k2, err)
		}
	}

	for _, msg := range []string{
		"",
		"!",
		" !",
		"no suffix",
		"ends with !",
		"ends with ! ",
		"wow!10b1j",
		"!10b1j",
		"a !10b1j ",
		"a !10b1j\n",
		"a !10b1j.",
		"a !10B1j",
		"a !1ob1j",
		"a !10u1j",
		"a !10-1j",
		"a !10 1j",
		"a ! 10b1j",
		"a !?",
		"a !é",
		"a !zz",
		"a !1z0",
		"a !10b100",
		"a !10b1j and more",
	} {
		if rest, tail, ok := CutSuffix(msg); ok || rest != msg || tail != "" {
			t.Errorf("CutSuffix(%q) = %q, %q, %v, want it left alone", msg, rest, tail, ok)
		}
	}

	// only one
	if rest, tail, ok := CutSuffix("a !10b1j !9"); !ok || rest != "a !10b1j" || tail != "9" {
		t.Errorf("CutSuffix of two suffixes = %q, %q, %v", rest, tail, ok)
	}
}

func TestKey(t *testing.T) {
	const k = "2d15f6d5bea29b0ebb5efb9a6810bdde1f30a591"
	for _, tc := range []struct {
		name, key string
	}{
		{"facility-" + k, k},
		{"page-" + k, k},
		{"nominatim-" + k, k},
		{k, k},
		{"x/y-" + k, k},
		{"", ""},
		{"facility", ""},
		{"README.md", ""},
		{"facility-" + k[1:], ""},
		{"facility-" + strings.ToUpper(k), ""},
		{"facility-" + k + ".html", ""},
		{"facility-" + k[:39] + "g", ""},
		{"facility-" + k[:39] + " ", ""},
	} {
		key, ok := Key(tc.name)
		if key != tc.key || ok != (tc.key != "") {
			t.Errorf("Key(%q) = %q, %v, want %q", tc.name, key, ok, tc.key)
		}
	}
}

func TestKeyIndex(t *testing.T) {
	const (
		k0 = "005344f5f08937210cc43db45cb4b99b9d57722d"
		k1 = "2d15f6d5bea29b0ebb5efb9a6810bdde1f30a591"
		k2 = "2d15f6d5bea29b0ebb5efb9a6810bdde1f30a592"
		k3 = "ffd140813af527de83361d527714cd5f3b568eb3"
	)
	// sorted by name (to test that index order doesn't include category)
	names := []string{
		".gitattributes",
		"facility-" + k1,
		"facility-" + k3,
		"geocode-" + k2,
		"index",
		"listing-" + k0,
		"listing-" + k1,
		"nominatim-" + k1,
		"page-" + k0,
		"page-" + k1[:39],
	}
	want := []string{
		"listing-" + k0,
		"page-" + k0,
		"facility-" + k1,
		"listing-" + k1,
		"nominatim-" + k1,
		"geocode-" + k2,
		"facility-" + k3,
	}
	orig := slices.Clone(names)
	for idx, name := range want {
		if got, ok := KeyIndex(names, name); !ok || got != idx {
			t.Errorf("KeyIndex(%q) = %d, %v, want %d", name, got, ok, idx)
		}
		if got, ok := LookupKey(names, idx); !ok || got != name {
			t.Errorf("Lookup(%d) = %q, %v, want %q", idx, got, ok, name)
		}
	}
	for _, name := range names {
		idx, ok := KeyIndex(names, name)
		if _, keyed := Key(name); ok != keyed {
			t.Errorf("KeyIndex(%q) = %d, %v", name, idx, ok)
		}
		if !ok {
			continue
		}
		if got, ok := LookupKey(names, idx); !ok || got != name {
			t.Errorf("Lookup(KeyIndex(%q)) = %q, %v", name, got, ok)
		}
	}
	for _, idx := range []int{-1, len(want), len(names), 1024} {
		if got, ok := LookupKey(names, idx); ok || got != "" {
			t.Errorf("Lookup(%d) = %q, %v", idx, got, ok)
		}
	}
	for _, name := range []string{"", "index", "facility-" + k0, k1} {
		if got, ok := KeyIndex(names, name); ok || got != 0 {
			t.Errorf("KeyIndex(%q) = %d, %v", name, got, ok)
		}
	}
	if got, ok := LookupKey(nil, 0); ok || got != "" {
		t.Errorf("Lookup(nil, 0) = %q, %v", got, ok)
	}
	if !slices.Equal(names, orig) {
		t.Error("names were modified")
	}

	slices.Reverse(names)
	for idx, name := range want {
		if got, ok := KeyIndex(names, name); !ok || got != idx {
			t.Errorf("reversed: KeyIndex(%q) = %d, %v, want %d", name, got, ok, idx)
		}
	}
}

func TestSlot(t *testing.T) {
	at := func(h, m, s, ns int) time.Time {
		return time.Date(2026, 12, 13, h, m, s, ns, TZ)
	}
	for _, tc := range []struct {
		t, want time.Time
	}{
		{at(23, 4, 0, 0), at(23, 4, 0, 0)},
		{at(23, 4, 0, 1), at(23, 4, 0, 0)},
		{at(23, 5, 22, 0), at(23, 4, 0, 0)},
		{at(23, 5, 59, 999999999), at(23, 4, 0, 0)},
		{at(23, 6, 0, 0), at(23, 6, 0, 0)},
		{at(23, 3, 59, 0), at(23, 2, 0, 0)},
		{at(23, 59, 59, 0), at(23, 58, 0, 0)},
		{refTime, at(23, 4, 0, 0)},
		{refTime.In(time.FixedZone("", 5*3600+45*60)), at(23, 4, 0, 0)},
	} {
		got := Slot(tc.t)
		if !got.Equal(tc.want) || got.Location() != TZ {
			t.Errorf("Slot(%v) = %v, want %v", tc.t, got, tc.want)
		}
	}

	same := func(a, b time.Time) bool {
		return Head{Time: a}.String() == Head{Time: b}.String()
	}
	if !same(at(23, 5, 59, 0), at(23, 4, 0, 0)) {
		t.Error("23:05:59 and 23:04:00 are in different slots")
	}
	if same(at(23, 6, 0, 0), at(23, 5, 59, 0)) {
		t.Error("23:06:00 and 23:05:59 are in the same slot")
	}
	if got, want := (Head{Time: at(23, 5, 59, 0)}).NextSlot(), at(23, 6, 0, 0); !got.Equal(want) {
		t.Errorf("NextSlot = %v, want %v", got, want)
	}
}

func TestSlotDST(t *testing.T) {
	for _, day := range []time.Time{
		time.Date(2026, 3, 8, 0, 0, 0, 0, TZ),  // 02:00 to 03:00 skipped
		time.Date(2026, 11, 1, 0, 0, 0, 0, TZ), // 01:00 to 02:00 repeated
		time.Date(2026, 7, 1, 0, 0, 0, 0, TZ),
	} {
		for ts := day.Add(-time.Hour); ts.Before(day.Add(26 * time.Hour)); ts = ts.Add(37 * time.Second) {
			slot := Slot(ts)
			if slot.After(ts) || !ts.Before(slot.Add(slotLen)) {
				t.Fatalf("Slot(%v) = %v", ts, slot)
			}
			if slot.Minute()%2 != 0 || slot.Second() != 0 || slot.Nanosecond() != 0 {
				t.Fatalf("Slot(%v) = %v, not on a 2-minute boundary", ts, slot)
			}
			h := Head{Time: ts, Page: 46}
			if !h.NextSlot().Equal(slot.Add(slotLen)) {
				t.Fatalf("NextSlot of %v = %v", ts, h.NextSlot())
			}
			s := Encode(h, Tail{}, 0)
			l, err := Parse(s)
			if err != nil {
				t.Fatalf("Parse(%q) for %v: %v", s, ts, err)
			}
			// repeated hour
			got := l.Head.Time
			if got.Year() != slot.Year() || got.YearDay() != slot.YearDay() || got.Hour() != slot.Hour() || got.Minute() != slot.Minute() {
				t.Fatalf("Parse(%q).Head.Time = %v, want wall time of %v", s, got, slot)
			}
			if l.Head.String() != h.String() {
				t.Fatalf("Parse(%q).Head.String() = %q", s, l.Head.String())
			}
			if d := got.Sub(slot); d != 0 && d != time.Hour && d != -time.Hour {
				t.Fatalf("Parse(%q).Head.Time = %v, want %v", s, got, slot)
			}
		}
	}
}
