package packet

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Mode '2' of the column delta payload: a DATE, DATETIME or TIMESTAMP column
// stored as a layout token followed by int64 values, the first absolute and
// each next one the difference from the one before.
//
// A DATE is counted in days since 1970-01-01. A timestamp is counted in units
// of 10^-frac seconds since 1970-01-01 00:00:00 of its own calendar: the text
// carries no zone information beyond an optional constant suffix, so the
// suffix is stored once in the layout and the clock fields are treated as
// UTC. No zone conversion ever happens, which keeps daylight-saving shifts
// out of the arithmetic.
//
// The layout token has no '|' and is one of:
//
//	D                       YYYY-MM-DD
//	<sep><frac><suffix>     YYYY-MM-DD<sep>HH:MM:SS[.f...]<suffix>
//
// where sep is 'S' (space) or 'T', frac is one digit 0..6 (that many fraction
// digits on every value) or 'N' (the RFC3339Nano form: up to 6 digits with
// trailing zeros removed, and no '.' at all when the fraction is zero), and
// suffix is empty, "Z" or a signed offset such as "+03:00". The framework's
// own writers print 'N', so it is the common case. Every value of the column must
// match the layout exactly and re-print to the identical text, otherwise the
// whole column stays in mode '0'.
//
// A field that declares a NULL marker (SpecialValues.Null) may hold it: each
// such cell is stored as the token "N" and does not move the running value, so
// the next number is the difference from the last non-NULL one (the first
// number is counted from 0, as without NULLs). A field that declares no marker
// has no NULLs to store, and a cell that is not a date stays raw.
type dtLayout struct {
	date    bool
	sep     byte // ' ' or 'T'
	frac    int  // digits after the seconds, 0..6; ignored when trimmed
	trimmed bool // RFC3339Nano style: trailing zeros removed
	suffix  string
}

// fracDigits is the number of decimal places the integer value carries.
func (l dtLayout) fracDigits() int {
	if l.trimmed {
		return maxDTFrac
	}
	return l.frac
}

const maxDTFrac = 6

func (l dtLayout) token() string {
	if l.date {
		return "D"
	}
	s := "S"
	if l.sep == 'T' {
		s = "T"
	}
	if l.trimmed {
		return s + "N" + l.suffix
	}
	return s + strconv.Itoa(l.frac) + l.suffix
}

func parseDTLayoutToken(tok string) (dtLayout, bool) {
	if tok == "D" {
		return dtLayout{date: true}, true
	}
	if len(tok) < 2 || (tok[0] != 'S' && tok[0] != 'T') || (tok[1] != 'N' && (tok[1] < '0' || tok[1] > '0'+maxDTFrac)) {
		return dtLayout{}, false
	}
	l := dtLayout{sep: ' ', suffix: tok[2:]}
	if tok[1] == 'N' {
		l.trimmed = true
	} else {
		l.frac = int(tok[1] - '0')
	}
	if tok[0] == 'T' {
		l.sep = 'T'
	}
	if !validDTSuffix(l.suffix) {
		return dtLayout{}, false
	}
	return l, true
}

func validDTSuffix(s string) bool {
	switch len(s) {
	case 0:
		return true
	case 1:
		return s == "Z"
	case 6:
		return (s[0] == '+' || s[0] == '-') && twoDigits(s[1:3]) <= 23 && s[3] == ':' && twoDigits(s[4:6]) <= 59
	}
	return false
}

// twoDigits returns the value of a two-digit decimal, or 100 when it is not one.
func twoDigits(s string) int {
	if len(s) != 2 || s[0] < '0' || s[0] > '9' || s[1] < '0' || s[1] > '9' {
		return 100
	}
	return int(s[0]-'0')*10 + int(s[1]-'0')
}

// nullMarkerOf returns the NULL marker a field declares, "" when it declares
// none. A field with any other special value (Infinity, NaN, NoDate, ...) is
// not eligible: ok is false.
func nullMarkerOf(f Field) (marker string, ok bool) {
	sv := f.SpecialValues
	if sv == nil {
		return "", true
	}
	if sv.Infinity != nil || sv.NegInfinity != nil || sv.NaN != nil || sv.NoDate != nil {
		return "", false
	}
	if sv.Null == nil {
		return "", true
	}
	m := sv.Null.Marker
	if m == "" || strings.Contains(m, "|") {
		return "", false
	}
	return m, true
}

func dateTimeField(f Field) (date, timestamp bool) {
	if _, ok := nullMarkerOf(f); f.Fixed || !ok {
		return false, false
	}
	switch f.Type {
	case "DATE":
		return true, false
	case "DATETIME", "TIMESTAMP":
		return false, true
	}
	return false, false
}

// detectDTLayout reads the layout off the first value of a column.
func detectDTLayout(first string, f Field) (dtLayout, bool) {
	date, ts := dateTimeField(f)
	switch {
	case date:
		return dtLayout{date: true}, true
	case ts:
		if len(first) < 19 || (first[10] != ' ' && first[10] != 'T') {
			return dtLayout{}, false
		}
		l := dtLayout{sep: first[10]}
		rest := first[19:]
		if strings.HasPrefix(rest, ".") {
			n := 1
			for n < len(rest) && rest[n] >= '0' && rest[n] <= '9' {
				n++
			}
			l.frac = n - 1
			rest = rest[n:]
			if l.frac < 1 || l.frac > maxDTFrac {
				return dtLayout{}, false
			}
		}
		l.suffix = rest
		if !validDTSuffix(l.suffix) {
			return dtLayout{}, false
		}
		return l, true
	}
	return dtLayout{}, false
}

var dtPow10 = [...]int64{1, 10, 100, 1000, 10000, 100000, 1000000}

// parseDT turns text into the layout's integer. The text must re-print
// identically, which also rejects invalid calendar dates and clock values.
func (l dtLayout) parse(s string) (int64, bool) {
	if len(s) < 10 || twoDigits(s[5:7]) > 12 {
		return 0, false
	}
	y, ok := fourDigits(s[0:4])
	if !ok || s[4] != '-' || s[7] != '-' {
		return 0, false
	}
	mo, d := twoDigits(s[5:7]), twoDigits(s[8:10])
	if y < 1 || mo < 1 || d < 1 || d > 31 {
		return 0, false
	}
	var v int64
	if l.date {
		if len(s) != 10 {
			return 0, false
		}
		v = daysFromCivil(y, mo, d)
	} else {
		if len(s) < 19 || s[10] != l.sep || s[13] != ':' || s[16] != ':' {
			return 0, false
		}
		h, mi, sec := twoDigits(s[11:13]), twoDigits(s[14:16]), twoDigits(s[17:19])
		if h > 23 || mi > 59 || sec > 59 {
			return 0, false
		}
		var fr int64
		digits := l.frac
		if l.trimmed {
			digits = 0
			for 20+digits < len(s) && s[19] == '.' && s[20+digits] >= '0' && s[20+digits] <= '9' {
				digits++
			}
			if digits > maxDTFrac {
				return 0, false
			}
		}
		if digits > 0 {
			if len(s) < 20+digits || s[19] != '.' {
				return 0, false
			}
			for _, c := range []byte(s[20 : 20+digits]) {
				if c < '0' || c > '9' {
					return 0, false
				}
				fr = fr*10 + int64(c-'0')
			}
			for k := digits; k < l.fracDigits(); k++ {
				fr *= 10
			}
		}
		unix := daysFromCivil(y, mo, d)*86400 + int64(h*3600+mi*60+sec)
		v = unix*dtPow10[l.fracDigits()] + fr
	}
	var buf [48]byte
	if back, ok := l.appendFormat(buf[:0], v); !ok || string(back) != s {
		return 0, false
	}
	return v, true
}

// daysFromCivil is the number of days from 1970-01-01 to the proleptic
// Gregorian date y-m-d (m 1..12, d 1..31); negative before 1970.
func daysFromCivil(y, m, d int) int64 {
	yy := int64(y)
	if m <= 2 {
		yy--
	}
	era := yy / 400
	if yy < 0 && yy%400 != 0 {
		era--
	}
	yoe := yy - era*400
	mp := int64(m + 9)
	if m > 2 {
		mp = int64(m - 3)
	}
	doy := (153*mp+2)/5 + int64(d) - 1
	doe := yoe*365 + yoe/4 - yoe/100 + doy
	return era*146097 + doe - 719468
}

// civilFromDays is the inverse of daysFromCivil.
func civilFromDays(z int64) (y, m, d int) {
	z += 719468
	era := z / 146097
	if z < 0 && z%146097 != 0 {
		era--
	}
	doe := z - era*146097
	yoe := (doe - doe/1460 + doe/36524 - doe/146096) / 365
	yy := yoe + era*400
	doy := doe - (365*yoe + yoe/4 - yoe/100)
	mp := (5*doy + 2) / 153
	dd := doy - (153*mp+2)/5 + 1
	mm := mp + 3
	if mp >= 10 {
		mm = mp - 9
	}
	if mm <= 2 {
		yy++
	}
	return int(yy), int(mm), int(dd)
}

// appendPadded appends v (0 <= v < 10^width) as exactly width digits.
func appendPadded(b []byte, v int64, width int) []byte {
	n := len(b)
	for i := 0; i < width; i++ {
		b = append(b, '0')
	}
	for i := n + width - 1; i >= n; i-- {
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return b
}

func fourDigits(s string) (int, bool) {
	if len(s) != 4 {
		return 0, false
	}
	a, b := twoDigits(s[:2]), twoDigits(s[2:])
	if a > 99 || b > 99 {
		return 0, false
	}
	return a*100 + b, true
}

// format prints the layout's integer. ok is false outside years 1..9999.
func (l dtLayout) format(v int64) (string, bool) {
	var buf [48]byte
	out, ok := l.appendFormat(buf[:0], v)
	return string(out), ok
}

func (l dtLayout) appendFormat(b []byte, v int64) ([]byte, bool) {
	if l.date {
		if v < -719162 || v > 2932896 { // 0001-01-01 .. 9999-12-31
			return b, false
		}
		y, m, d := civilFromDays(v)
		b = appendPadded(b, int64(y), 4)
		b = append(b, '-')
		b = appendPadded(b, int64(m), 2)
		b = append(b, '-')
		return appendPadded(b, int64(d), 2), true
	}
	p := dtPow10[l.fracDigits()]
	sec, fr := v/p, v%p
	if fr < 0 {
		sec--
		fr += p
	}
	if sec < -62135596800 || sec > 253402300799 { // 0001-01-01 .. 9999-12-31 23:59:59
		return b, false
	}
	days := sec / 86400
	rem := sec % 86400
	if rem < 0 {
		days--
		rem += 86400
	}
	y, m, d := civilFromDays(days)
	b = appendPadded(b, int64(y), 4)
	b = append(b, '-')
	b = appendPadded(b, int64(m), 2)
	b = append(b, '-')
	b = appendPadded(b, int64(d), 2)
	b = append(b, l.sep)
	b = appendPadded(b, rem/3600, 2)
	b = append(b, ':')
	b = appendPadded(b, rem%3600/60, 2)
	b = append(b, ':')
	b = appendPadded(b, rem%60, 2)
	switch {
	case l.trimmed:
		if fr != 0 {
			b = append(b, '.')
			b = appendPadded(b, fr, maxDTFrac)
			for b[len(b)-1] == '0' {
				b = b[:len(b)-1]
			}
		}
	case l.frac > 0:
		b = append(b, '.')
		b = appendPadded(b, fr, l.frac)
	}
	return append(b, l.suffix...), true
}

func encodeDateTimeColumn(raw string, f Field) (string, bool) {
	if !strings.Contains(raw, "|") {
		return "", false
	}
	marker, _ := nullMarkerOf(f)
	cells := strings.Split(raw, "|")
	first := ""
	for _, c := range cells {
		if marker == "" || c != marker {
			first = c
			break
		}
	}
	l, ok := detectDTLayout(first, f)
	if !ok {
		return "", false
	}
	if enc, ok := encodeDateTimeWith(cells, raw, l, marker); ok {
		return enc, true
	}
	if l.date {
		return "", false
	}
	l.trimmed, l.frac = true, 0
	return encodeDateTimeWith(cells, raw, l, marker)
}

func encodeDateTimeWith(cells []string, raw string, l dtLayout, marker string) (string, bool) {
	var out strings.Builder
	out.WriteString(l.token())
	var prev int64
	var scratch [20]byte
	values := 0
	for _, s := range cells {
		out.WriteByte('|')
		if marker != "" && s == marker {
			out.WriteByte('N')
			continue
		}
		n, ok := l.parse(s)
		if !ok {
			return "", false
		}
		if values == 0 {
			out.Write(strconv.AppendInt(scratch[:0], n, 10))
		} else {
			if (prev > 0 && n < math.MinInt64+prev) || (prev < 0 && n > math.MaxInt64+prev) {
				return "", false
			}
			out.Write(strconv.AppendInt(scratch[:0], n-prev, 10))
		}
		prev = n
		values++
	}
	if values == 0 || out.Len() >= len(raw) {
		return "", false
	}
	return out.String(), true
}

func decodeDateTimeColumn(encoded string, records int, f Field) (string, error) {
	if strings.Count(encoded, "|") != records {
		return "", fmt.Errorf("invalid value count")
	}
	tok, body, _ := strings.Cut(encoded, "|")
	l, ok := parseDTLayoutToken(tok)
	if !ok {
		return "", fmt.Errorf("invalid date/time layout")
	}
	if date, ts := dateTimeField(f); (l.date && !date) || (!l.date && !ts) {
		return "", fmt.Errorf("layout does not match field type %s", f.Type)
	}
	marker, _ := nullMarkerOf(f)
	var out strings.Builder
	var prev int64
	var scratch [20]byte
	var textBuf [48]byte
	text := textBuf[:0]
	values := 0
	for i, s := range strings.Split(body, "|") {
		if i > 0 {
			out.WriteByte('|')
		}
		if s == "N" {
			if marker == "" {
				return "", fmt.Errorf("NULL cell in a field with no NULL marker")
			}
			out.WriteString(marker)
			continue
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || string(strconv.AppendInt(scratch[:0], n, 10)) != s {
			return "", fmt.Errorf("invalid signed integer")
		}
		if values > 0 {
			if (n > 0 && prev > math.MaxInt64-n) || (n < 0 && prev < math.MinInt64-n) {
				return "", fmt.Errorf("integer overflow")
			}
			n += prev
		}
		var ok bool
		if text, ok = l.appendFormat(text[:0], n); !ok {
			return "", fmt.Errorf("date/time out of range")
		}
		out.Write(text)
		prev = n
		values++
	}
	if values == 0 {
		return "", fmt.Errorf("no date/time value")
	}
	return out.String(), nil
}
