// Package cachelink encodes and decodes permalinks to cached pages.
//
// A link is lowercase base32 (crockford), with a head and a tail:
//
//	K Y M D H m P P k1 [s [t [r [c]]]] k2
//
// The head, K Y M D H m P P, is the type, the time cache commit time and the
// sorted index of the page's cache entry. k1 is the check character of the
// head. The tail is up to four indexes (section, table, row, cell). k2 is the
// check character of the tail and the referenced content.
//
// I chose to use base32 since it aligns nicely with the size of most of the
// fields (0-31), allowing each one have its own character. I chose the
// [crockford] charset since it makes it nicer to type for URLs, and it's
// case-insensitive and typo-tolerant (for I/L/O/U).
//
// For the head part (cache/page ref), I wanted to avoid depending on things we
// don't already depend on (i.e., not a commit index or hash), things which
// would make a collision affect all future references (i.e., not a commit
// index). or things which risk unnecessary collisions (i.e., not a truncated
// SHA), while keeping it as short as possible. I also wanted to avoid it
// breaking if I ever had to reset/truncate the cache repo. I chose to use the
// commit date (year relative to 2025, the date I started storing cached pages)
// with 2-minute time slots (we wouldn't scrape pages more frequently than that;
// it currently takes ~4 minutes to do a full scrape). I had considered using
// the Updated() date, but chose not to do that since I didn't want the
// permalinks to depend on stuff from the HTTP responses (i.e., the Date header)
// and we're already depending on the cache's overall layout anyways. For the
// page ref, I did the index into the sorted cache keys since we already depend
// on the commit date, and the cache repo is append-only (i.e., you can't save
// something you didn't already have).
//
// For the checksum chars, I considered crockford's base32 one (but decided
// against it since it needs to add symbols to make the check symbol mod 37,
// which make the URL uglier), but realized that we don't actually need that for
// our requirements since we could just use a [GF(32)] polynomial and [horner's
// method] to make a base32 checksum which will catch everything I care about
// (all single char substitutions, swapped characters, doubled character
// replaced by a different doubled character, and almost all two char
// substitutions).
//
// The tail part was a bit easier to come up with, as indexes into the hierarchy
// (section, table, row, cell) are the obvious solution given that the dataset
// format already depends on that structure remaining. I had considered HTML
// node indexes to give more flexibility (and to be able to select individual
// items, e.g., in schedule changes), but decided against it since I wanted to
// be able to construct permalinks without necessarily needing the exact raw
// HTML, and I also didn't want to depend on HTML parser quirks (remember that
// HTML has stuff like reparenting, etc). As a slight tweak for future-proofing,
// I made zero a special value to reference tables not within a section (just in
// case they add ones outside of the accordion sections).
//
// For mixing the content into the tail checksum (to catch obviously incorrect
// links, and to catch cache mismatches, e.g., if the date collides), I chose to
// use [CRC32] (IEEE) over the ASCII letters/numbers (so I don't need to
// duplicate the scraper's normalization when checking it), then XOR the first 5
// bits (doing the last 5 bits wouldn't be good since the most recent bytes
// affect the leftmost bits) it with the GF(32) check digit for the tail. I
// considered [FNV-1a], but decided not to since ASCII doesn't use the most
// significant bit of each byte, and FNV is a prime multiplication (unlike
// CRC-32, which is polynomial division over GF(2)).
//
// I added a type/version character at the beginning (with the highest base32
// char, 'z', reserved for going past 31) both for disambiguating cachelinks,
// and for future extensibility (I might reuse this overall scheme for other
// links).
//
// It assumes the cache is only ever appended to (or truncated), and that even
// if the cache is rewritten, the cache keys in any given commit remain the
// same, and that the commit date also remains the same. For full head+tail
// links, cache mismatches will be caught by the check character.
//
// A nice property of this format is that links are canonical (there's only one
// way to reference a specific thing), sortable/heirarchical, and
// self-correcting.
//
// Maybe this scheme is a bit more clever than necessary, but it's mainly for my
// own debugging, it was fun to create, and it's almost as optimal as
// theoretically possible, so...
//
// [crockford]: https://www.crockford.com/base32.html
// [GF(32)]: https://mathworld.wolfram.com/FiniteField.html
// [horner's method]: https://mathworld.wolfram.com/HornersMethod.html
// [CRC32]: https://mathworld.wolfram.com/CyclicRedundancyCheck.html
// [FNV-1a]: https://en.wikipedia.org/wiki/Fowler%E2%80%93Noll%E2%80%93Vo_hash_function
package cachelink

import (
	"cmp"
	"errors"
	"fmt"
	"hash/crc32"
	"slices"
	"strings"
	"time"
	_ "time/tzdata"
)

// TZ is the time zone of the time fields.
var TZ *time.Location = must(time.LoadLocation("America/Toronto"))

// TODO: maybe put TZ in schema, as I keep duplicating it everywhere?

var ErrInvalid = errors.New("invalid cachelink")

// Levels of a [Tail].
const (
	LevelPage = iota
	LevelSection
	LevelTable
	LevelRow
	LevelCell
)

const (
	typeCacheLink = 12   // c
	typeMore      = more // z (+31, read another)
)

const (
	more = 31 // z (+31, read another)

	epoch   = 2025 // year 0
	slotLen = 2 * time.Minute
	maxPage = 1<<10 - 1

	headLen = 8 // K Y M D H m P P
	keyLen  = 40
)

// Slot returns the start of the 2-minute slot of t, in [TZ].
func Slot(t time.Time) time.Time {
	t = t.In(TZ)
	return t.Add(-(time.Duration(t.Minute()%2)*time.Minute +
		time.Duration(t.Second())*time.Second +
		time.Duration(t.Nanosecond())))
}

// Head references a cached page.
type Head struct {
	// Time is the cache commit date (truncated to 2 minute slots by [Parse])
	// (2025-2056).
	Time time.Time
	// Page is the index into the sorted cache entries (0-1023).
	Page int
}

// Valid returns true if h is in range.
func (h Head) Valid() bool {
	y := h.Time.In(TZ).Year()
	return y >= epoch && y < epoch+32 && h.Page >= 0 && h.Page <= maxPage
}

func (h Head) values() []byte {
	t := Slot(h.Time)
	return []byte{
		typeCacheLink,
		byte(t.Year() - epoch),
		byte(t.Month()),
		byte(t.Day()),
		byte(t.Hour()),
		byte(t.Minute() / 2),
		byte(h.Page >> 5),
		byte(h.Page & 31),
		// no checksum
	}
}

// String returns the head (9 characters incl checksum), or "" if invalid.
func (h Head) String() string {
	if !h.Valid() {
		return ""
	}
	v := h.values()
	return b32enc(append(v, check(v)))
}

// NextSlot returns the end of the slot of h.Time, which is the start of the
// next slot.
func (h Head) NextSlot() time.Time {
	return Slot(h.Time).Add(slotLen)
}

// Tail references a facility page down to a specific level.
type Tail struct {
	// Level is one of LevelPage to LevelCell, the number of indexes.
	Level int
	// Section is 1-based. 0 is the content outside any section.
	Section int
	// Table is 0-based within the section.
	Table int
	// Row is 0-based within the table. 0 is the header row.
	Row int
	// Cell is 0-based within the row. 0 is the row label.
	Cell int
}

// Valid returns true if t is in range.
func (t Tail) Valid() bool {
	if t.Level < LevelPage || t.Level > LevelCell {
		return false
	}
	for _, v := range t.indexes() {
		if v < 0 {
			return false
		}
	}
	return true
}

// indexes returns the indexes up to t.Level.
func (t Tail) indexes() []int {
	return []int{t.Section, t.Table, t.Row, t.Cell}[:t.Level]
}

func (t Tail) values() []byte {
	var b []byte
	for _, v := range t.indexes() {
		for ; v >= more; v -= more {
			b = append(b, more)
		}
		b = append(b, byte(v))
	}
	return b
}

// String returns the indexes (WITHOUT the checksum, which depends on the
// contents), or "" if invalid (or [LevelPage]).
func (t Tail) String() string {
	if !t.Valid() {
		return ""
	}
	return b32enc(t.values())
}

// ID returns the element id (e.g., for a URL fragment) of the target (i.e., the
// indexes, no checksum). It is "" for a page or if invalid.
func (t Tail) ID() string {
	if !t.Valid() || t.Level == LevelPage {
		return ""
	}
	return "!" + b32enc(t.values())
}

// Check computes the checksum (including the tail and content hash), or 0 if
// invalid.
func (t Tail) Check(content byte) byte {
	if !t.Valid() {
		return 0
	}
	return check(t.values()) ^ content&31
}

// Encode returns the indexes and k2, or "" if invalid.
func (t Tail) Encode(content byte) string {
	if !t.Valid() {
		return ""
	}
	return b32enc(append(t.values(), t.Check(content)))
}

// Content returns the content hash of the fields (one for each level in order:
// URL, section label, table caption, text of first cell in row, text of header
// row cell at corresponding index).
func Content(fields ...string) byte {
	var b []byte
	for i, f := range fields {
		if i != 0 {
			b = append(b, 0)
		}
		b = appendNormalizedASCII(b, f)
	}
	return byte(crc32.ChecksumIEEE(b) & 31)
}

// appendNormalizedASCII appends alphanumeric ASCII characters in s, lowercased.
func appendNormalizedASCII(b []byte, s string) []byte {
	for i := range len(s) {
		switch c := s[i]; {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			b = append(b, c)
		case c >= 'A' && c <= 'Z':
			b = append(b, c-'A'+'a')
		}
	}
	return b
}

// Encode returns the link for h and t with the content hash from [Content], or
// "" if h/t is invalid.
func Encode(h Head, t Tail, content byte) string {
	if !h.Valid() || !t.Valid() {
		return ""
	}
	return h.String() + t.Encode(content)
}

// Link is a parsed link.
type Link struct {
	Head  Head
	Tail  Tail
	Check byte
}

// Verify reports whether k2 matches the content hash from [Content].
func (l Link) Verify(content byte) bool {
	return l.Tail.Valid() && l.Tail.Check(content) == l.Check
}

// String returns the link, with k2 as parsed, or "" if the head/tail is
// invalid.
func (l Link) String() string {
	if !l.Head.Valid() || !l.Tail.Valid() {
		return ""
	}
	return l.Head.String() + b32enc(append(l.Tail.values(), l.Check&31))
}

// Parse parses a link. It accepts and normalizes uppercase letters, i and l for
// 1, and o for 0. If s is malformed or k1 is incorrect, an error matching
// [ErrInvalid] is returned. k2 is not verified, see [Link.Verify].
func Parse(s string) (Link, error) {
	v, err := b32dec(s)
	if err != nil {
		return Link{}, err
	}
	if len(v) == 0 {
		return Link{}, fmt.Errorf("%w: empty", ErrInvalid)
	}
	switch v[0] {
	case typeCacheLink:
		// ...
	case typeMore:
		fallthrough // no two-char types yet
	default:
		return Link{}, fmt.Errorf("%w: unknown type", ErrInvalid)
	}

	if len(v) < headLen+2 {
		return Link{}, fmt.Errorf("%w: too short", ErrInvalid)
	}
	if horner(v[:headLen+1]) != 0 {
		return Link{}, fmt.Errorf("%w: head check", ErrInvalid)
	}
	var (
		year   = epoch + int(v[1])
		month  = time.Month(v[2])
		day    = int(v[3])
		hour   = int(v[4])
		minute = int(v[5]) * 2
		page   = int(v[6])<<5 | int(v[7])
	)
	if month < 1 || month > 12 || day < 1 || hour > 23 || minute > 59 {
		return Link{}, fmt.Errorf("%w: time", ErrInvalid)
	}
	t := time.Date(year, month, day, hour, minute, 0, 0, TZ)
	if t.Year() != year || t.Month() != month || t.Day() != day || t.Hour() != hour || t.Minute() != minute {
		return Link{}, fmt.Errorf("%w: time does not exist", ErrInvalid)
	}
	tail, k2, err := parseTail(v[headLen+1:])
	if err != nil {
		return Link{}, err
	}
	return Link{Head{t, page}, tail, k2}, nil
}

// ParseTail is like [Parse], but just for a [Tail].
func ParseTail(s string) (Tail, byte, error) {
	v, err := b32dec(s)
	if err != nil {
		return Tail{}, 0, err
	}
	return parseTail(v)
}

func parseTail(v []byte) (Tail, byte, error) {
	if len(v) == 0 {
		return Tail{}, 0, fmt.Errorf("%w: no tail check", ErrInvalid)
	}
	var (
		ord [LevelCell]int
		n   int
	)
	for i, end := 0, len(v)-1; i < end; n++ {
		if n == len(ord) {
			return Tail{}, 0, fmt.Errorf("%w: too many indexes", ErrInvalid)
		}
		for ; i < end && v[i] == more; i++ {
			ord[n] += more
		}
		if i == end {
			return Tail{}, 0, fmt.Errorf("%w: incomplete index", ErrInvalid)
		}
		ord[n] += int(v[i])
		i++
	}
	return Tail{n, ord[0], ord[1], ord[2], ord[3]}, v[len(v)-1], nil
}

// AppendSuffix returns msg, with the cachelink tail suffix for t if valid.
func AppendSuffix(msg string, t Tail, content byte) string {
	if !t.Valid() {
		return msg
	}
	return msg + " !" + t.Encode(content)
}

// CutSuffix splits a cachelink tail suffix (no uppercase or i/l/o
// normalization) from the end of msg.
func CutSuffix(msg string) (rest, tail string, ok bool) {
	i := len(msg)
	for i > 0 && strings.IndexByte(b32, msg[i-1]) >= 0 {
		i--
	}
	if i < 2 || msg[i-2:i] != " !" {
		return msg, "", false
	}
	if _, _, err := ParseTail(msg[i:]); err != nil {
		return msg, "", false
	}
	return msg[:i-2], msg[i:], true
}

// LookupKey is the inverse of [KeyIndex].
func LookupKey(names []string, index int) (string, bool) {
	s := keyed(names)
	if index < 0 || index >= len(s) {
		return "", false
	}
	return s[index], true
}

func KeyIndex(names []string, name string) (int, bool) {
	if _, ok := Key(name); !ok {
		return 0, false
	}
	if i, ok := slices.BinarySearchFunc(keyed(names), name, cmpKeyed); ok {
		return i, true
	}
	return 0, false
}

// Key returns the 40-character lowercase hex cache key suffix for a cache entry
// name.
func Key(name string) (string, bool) {
	if len(name) < keyLen {
		return "", false
	}
	key := name[len(name)-keyLen:]
	for i := range len(key) {
		if c := key[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", false
		}
	}
	return key, true
}

func keyed(names []string) []string {
	s := make([]string, 0, len(names))
	for _, n := range names {
		if _, ok := Key(n); ok {
			s = append(s, n)
		}
	}
	slices.SortFunc(s, cmpKeyed)
	return slices.Compact(s)
}

func cmpKeyed(a, b string) int {
	return cmp.Or(
		cmp.Compare(a[len(a)-keyLen:], b[len(b)-keyLen:]),
		cmp.Compare(a, b),
	)
}

const b32 = "0123456789abcdefghjkmnpqrstvwxyz" // crockford base32

var b32tab = func() (t [256]int8) {
	for i := range t {
		t[i] = -1
	}
	for i := range len(b32) {
		c := b32[i]
		t[c] = int8(i)
		if c >= 'a' {
			t[c-'a'+'A'] = int8(i)
		}
	}
	for _, c := range "iIlL" {
		t[c] = 1
	}
	for _, c := range "oO" {
		t[c] = 0
	}
	return t
}()

func b32dec(s string) ([]byte, error) {
	v := make([]byte, len(s))
	for i := range len(s) {
		d := b32tab[s[i]]
		if d < 0 {
			return nil, fmt.Errorf("%w: character %q", ErrInvalid, s[i])
		}
		v[i] = byte(d)
	}
	return v, nil
}

func b32enc(v []byte) string {
	b := make([]byte, len(v))
	for i, d := range v {
		b[i] = b32[d]
	}
	return string(b)
}

// check returns the value which, appended to v, makes horner zero.
func check(v []byte) byte {
	return mulx(horner(v))
}

// horner evaluates the values as a polynomial over GF(32) at x.
func horner(v []byte) byte {
	var acc byte
	for _, d := range v {
		acc = mulx(acc) ^ d
	}
	return acc
}

// mulx multiplies an element of GF(2)[x]/(x^5+x^2+1) by x.
func mulx(a byte) byte {
	a <<= 1
	if a&0x20 != 0 {
		a ^= 0x25
	}
	return a
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
