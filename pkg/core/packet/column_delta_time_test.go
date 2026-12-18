package packet

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"
)

func tsSchema(types ...string) Schema {
	var s Schema
	for i, t := range types {
		s.Fields = append(s.Fields, Field{Name: fmt.Sprintf("c%d", i), Type: t})
	}
	return s
}

func roundTripTime(t *testing.T, typ string, vals []string) (modes string, enc string) {
	t.Helper()
	schema := tsSchema(typ)
	raw := strings.Join(vals, "|")
	out, changed := EncodeColumnDeltas(schema, []string{raw})
	if !changed {
		return "0", raw
	}
	enc = out[1]
	back, err := restoreColumnDeltas(schema, slices.Clone(out), len(vals))
	if err != nil || back[0] != raw {
		t.Fatalf("round trip %s: got %q err %v want %q", typ, back, err, raw)
	}
	return out[0], enc
}

func TestColumnDeltaTimeLayouts(t *testing.T) {
	cases := map[string][]string{
		"TIMESTAMP-space":     {"2026-08-21 14:00:00", "2026-08-21 14:00:01", "2026-08-21 14:00:05"},
		"DATETIME-millis":     {"2026-08-21 14:38:11.527", "2026-08-21 14:38:11.530", "2026-08-21 14:38:12.001"},
		"TIMESTAMP-T-Z":       {"2026-01-01T00:00:00Z", "2026-01-01T00:01:00Z", "2026-01-01T00:02:00Z"},
		"TIMESTAMP-offs":      {"2026-01-01T10:00:00+03:00", "2026-01-01T10:00:10+03:00", "2026-01-01T10:00:20+03:00"},
		"TIMESTAMP-micro":     {"2026-08-21 14:38:11.527123", "2026-08-21 14:38:11.527124", "2026-08-21 14:38:11.527999"},
		"TIMESTAMP-desc":      {"2026-08-21 14:00:09", "2026-08-21 14:00:04", "2026-08-21 14:00:00"},
		"TIMESTAMP-epoch":     {"1970-01-01 00:00:00", "1969-12-31 23:59:59", "1969-12-31 00:00:00"},
		"TIMESTAMP-year1":     {"0001-01-01 00:00:00", "0001-01-01 00:00:01", "0001-01-01 00:00:02"},
		"TIMESTAMP-9999":      {"9999-12-31 23:59:57", "9999-12-31 23:59:58", "9999-12-31 23:59:59"},
		"RFC3339Nano-varying": {"2026-08-21T14:00:01.275Z", "2026-08-21T14:00:02.9Z", "2026-08-21T14:00:04Z", "2026-08-21T14:00:04.000001Z"},
		"trimmed-all-whole":   {"2026-08-21T14:00:01Z", "2026-08-21T14:00:02Z", "2026-08-21T14:00:09Z"},
		"trimmed-offset":      {"2026-08-21T14:00:01.5+03:00", "2026-08-21T14:00:02+03:00", "2026-08-21T14:00:02.25+03:00"},
		"trimmed-space":       {"2026-08-21 14:00:01.5", "2026-08-21 14:00:02", "2026-08-21 14:00:02.25"},
		"DATE":                {"2025-01-15", "2025-01-16", "2025-03-01"},
		"DATE-leap":           {"2024-02-28", "2024-02-29", "2024-03-01"},
		"DATE-1970":           {"1969-12-30", "1969-12-31", "1970-01-01"},
	}
	for name, vals := range cases {
		typ := "TIMESTAMP"
		if strings.HasPrefix(name, "DATETIME") {
			typ = "DATETIME"
		} else if strings.HasPrefix(name, "DATE") {
			typ = "DATE"
		}
		t.Run(name, func(t *testing.T) {
			mode, enc := roundTripTime(t, typ, vals)
			if mode != "2" {
				t.Fatalf("mode %q, want 2 (encoded %q)", mode, enc)
			}
		})
	}
}

func TestColumnDeltaTimeKeepsRawWhenUnsafe(t *testing.T) {
	cases := map[string][]string{
		"empty cell":          {"2026-08-21 14:00:00", "", "2026-08-21 14:00:02"},
		"mixed separator":     {"2026-08-21 14:00:00", "2026-08-21T14:00:01"},
		"zero padded frac":    {"2026-08-21 14:00:00.50", "2026-08-21 14:00:01.5"},
		"seven digits":        {"2026-08-21 14:00:00.1234567", "2026-08-21 14:00:01.1234567"},
		"dot without digits":  {"2026-08-21T14:00:00.Z", "2026-08-21T14:00:01Z"},
		"mixed suffix":        {"2026-08-21T14:00:00Z", "2026-08-21T14:00:01+03:00"},
		"feb 30":              {"2026-02-28 00:00:00", "2026-02-30 00:00:00"},
		"hour 24":             {"2026-08-21 23:00:00", "2026-08-21 24:00:00"},
		"leap second":         {"2026-08-21 23:59:59", "2026-08-21 23:59:60"},
		"bad month":           {"2026-13-01 00:00:00", "2026-12-01 00:00:00"},
		"nanoseconds":         {"2026-08-21 14:00:00.123456789", "2026-08-21 14:00:01.123456789"},
		"trailing dot":        {"2026-08-21 14:00:00.", "2026-08-21 14:00:01."},
		"letters":             {"2026-08-21 14:00:0a", "2026-08-21 14:00:01"},
		"whitespace":          {" 2026-08-21 14:00:00", "2026-08-21 14:00:01"},
		"year zero":           {"0000-01-01 00:00:00", "0000-01-01 00:00:01"},
		"date with time":      {"2026-08-21 14:00:00", "2026-08-22 14:00:00"}, // typed DATE below
		"escaped pipe inside": {`2026-08-21 14:00:00`, `2026-08-21 14:00:0\|`},
	}
	for name, vals := range cases {
		typ := "TIMESTAMP"
		if name == "date with time" {
			typ = "DATE"
		}
		t.Run(name, func(t *testing.T) {
			if mode, enc := roundTripTime(t, typ, vals); mode != "0" {
				t.Fatalf("expected raw column, got mode %q (%q)", mode, enc)
			}
		})
	}
}

func TestColumnDeltaTimeTrimmedUsesNLayout(t *testing.T) {
	_, enc := roundTripTime(t, "TIMESTAMP", []string{"2026-08-21T14:00:01.275Z", "2026-08-21T14:00:02.9Z", "2026-08-21T14:00:04Z"})
	if !strings.HasPrefix(enc, "TNZ|") {
		t.Errorf("layout token: %q", enc)
	}
	_, enc = roundTripTime(t, "TIMESTAMP", []string{"2026-08-21 14:00:01.275", "2026-08-21 14:00:02.900", "2026-08-21 14:00:04.000"})
	if !strings.HasPrefix(enc, "S3|") {
		t.Errorf("fixed width must keep its layout: %q", enc)
	}
}

func TestColumnDeltaTimeNeedsTwoRecordsAndPlainField(t *testing.T) {
	if mode, _ := roundTripTime(t, "TIMESTAMP", []string{"2026-08-21 14:00:00"}); mode != "0" {
		t.Error("single record must stay raw")
	}
	s := Schema{Fields: []Field{
		{Name: "a", Type: "TIMESTAMP", Fixed: true},
		{Name: "b", Type: "DATE", SpecialValues: &SpecialValues{NoDate: &MarkerValue{Marker: "[NODATE]"}}},
		{Name: "c", Type: "TIMESTAMP", SpecialValues: &SpecialValues{Infinity: &MarkerValue{Marker: "[INF]"}}},
		{Name: "d", Type: "TIMESTAMP", SpecialValues: &SpecialValues{Null: &MarkerValue{Marker: ""}}},
		{Name: "e", Type: "TIMESTAMP", SpecialValues: &SpecialValues{Null: &MarkerValue{Marker: "a|b"}}},
	}}
	v := "2026-08-21 14:00:00|2026-08-21 14:00:01"
	cols := []string{v, "2026-08-21|2026-08-22", v, v, v}
	if _, changed := EncodeColumnDeltas(s, cols); changed {
		t.Error("fixed, NoDate/Infinity and unusable NULL markers must stay raw")
	}
}

func TestColumnDeltaTimeRejectsBadPayload(t *testing.T) {
	ts := tsSchema("TIMESTAMP")
	date := tsSchema("DATE")
	txt := tsSchema("TEXT")
	good := "S3|1787320800000|1000"
	for _, c := range []struct {
		name   string
		schema Schema
		mode   string
		col    string
		recs   int
	}{
		{"mode 2 on TEXT", txt, "2", good, 2},
		{"layout D on TIMESTAMP", ts, "2", "D|20000|1", 2},
		{"layout S on DATE", date, "2", good, 2},
		{"unknown layout", ts, "2", "X3|1|1", 2},
		{"layout N on DATE", date, "2", "TN|1|1", 2},
		{"frac too big", ts, "2", "S7|1|1", 2},
		{"bad suffix", ts, "2", "S0+3|1|1", 2},
		{"suffix hour 99", ts, "2", "T0+99:00|1|1", 2},
		{"too few values", ts, "2", "S0|1", 2},
		{"too many values", ts, "2", "S0|1|1|1", 2},
		{"noncanonical", ts, "2", "S0|01|1", 2},
		{"plus sign", ts, "2", "S0|1|+1", 2},
		{"empty token", ts, "2", "S0|1|", 2},
		{"overflow", ts, "2", "S0|9223372036854775807|1", 2},
		{"year above 9999", ts, "2", "S0|253402300800|0", 2},
		{"year below 1", ts, "2", "S0|-62135596801|0", 2},
		{"date above 9999", date, "2", "D|2932897|0", 2},
		{"one record", ts, "2", "S0|1", 1},
	} {
		if out, err := restoreColumnDeltas(c.schema, []string{c.mode, c.col}, c.recs); err == nil {
			t.Errorf("%s: accepted %v", c.name, out)
		}
	}
}

func TestColumnDeltaTimeRandomRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	layouts := []struct {
		typ, sep, suffix string
		frac             int // -1: RFC3339Nano style, trailing zeros trimmed
	}{
		{"TIMESTAMP", "T", "Z", -1}, {"TIMESTAMP", "T", "+05:30", -1}, {"DATETIME", " ", "", -1},
		{"TIMESTAMP", " ", "", 0}, {"DATETIME", " ", "", 3}, {"TIMESTAMP", "T", "Z", 0},
		{"TIMESTAMP", "T", "-05:00", 6}, {"TIMESTAMP", " ", "", 1},
	}
	for _, l := range layouts {
		for iter := 0; iter < 200; iter++ {
			n := 2 + rng.Intn(60)
			vals := make([]string, n)
			cur := time.Date(1900+rng.Intn(250), time.Month(1+rng.Intn(12)), 1+rng.Intn(28), rng.Intn(24), rng.Intn(60), rng.Intn(60), 0, time.UTC)
			for i := range vals {
				cur = cur.Add(time.Duration(rng.Int63n(int64(3*24*time.Hour))) - 12*time.Hour)
				s := cur.Format("2006-01-02") + l.sep + cur.Format("15:04:05")
				switch {
				case l.frac < 0:
					if us := rng.Intn(1_000_000); us != 0 && rng.Intn(4) != 0 {
						s += "." + strings.TrimRight(fmt.Sprintf("%06d", us), "0")
					}
				case l.frac > 0:
					s += "." + fmt.Sprintf("%0*d", l.frac, rng.Intn(int(dtPow10[l.frac])))
				}
				vals[i] = s + l.suffix
			}
			roundTripTime(t, l.typ, vals) // fails inside on any mismatch
		}
	}
}

func TestColumnDeltaTimeShrinksSortedColumn(t *testing.T) {
	vals := make([]string, 500)
	cur := time.Date(2026, 8, 21, 14, 0, 0, 0, time.UTC)
	for i := range vals {
		cur = cur.Add(time.Second)
		vals[i] = cur.Format("2006-01-02 15:04:05")
	}
	_, enc := roundTripTime(t, "TIMESTAMP", vals)
	if len(enc) >= len(strings.Join(vals, "|"))/2 {
		t.Errorf("encoded %d bytes from %d", len(enc), len(strings.Join(vals, "|")))
	}
}

func nullField(typ, marker string) Field {
	return Field{Name: "c", Type: typ, SpecialValues: &SpecialValues{Null: &MarkerValue{Marker: marker}}}
}

func TestColumnDeltaTimeNullMarker(t *testing.T) {
	const m = "[NULL]"
	cases := map[string][]string{
		"leading NULL":      {m, "2026-08-21T14:00:01Z", "2026-08-21T14:00:05Z"},
		"trailing NULL":     {"2026-08-21T14:00:01Z", "2026-08-21T14:00:05Z", m},
		"consecutive NULLs": {"2026-08-21T14:00:01Z", m, m, m, "2026-08-21T14:00:09Z"},
		"mixed layouts":     {"2026-08-21T14:00:01.5Z", m, "2026-08-21T14:00:02Z", m, "2026-08-21T14:00:02.25Z"},
		"one value":         {m, m, "2026-08-21T14:00:01Z", m},
	}
	for name, vals := range cases {
		t.Run(name, func(t *testing.T) {
			schema := Schema{Fields: []Field{nullField("TIMESTAMP", m)}}
			raw := strings.Join(vals, "|")
			out, changed := EncodeColumnDeltas(schema, []string{raw})
			if !changed || out[0] != "2" {
				t.Fatalf("not encoded: %v", out)
			}
			if !strings.Contains(out[1], "|N") && !strings.HasSuffix(out[1], "|N") {
				t.Errorf("NULL cell not stored as N: %q", out[1])
			}
			back, err := restoreColumnDeltas(schema, slices.Clone(out), len(vals))
			if err != nil || back[0] != raw {
				t.Fatalf("round trip: %q err %v want %q", back, err, raw)
			}
		})
	}
	t.Run("DATE with NULL", func(t *testing.T) {
		schema := Schema{Fields: []Field{nullField("DATE", "<null>")}}
		raw := "1999-12-31|<null>|2000-01-01|<null>|2000-03-01"
		out, changed := EncodeColumnDeltas(schema, []string{raw})
		if !changed || out[0] != "2" {
			t.Fatalf("not encoded: %v", out)
		}
		if back, err := restoreColumnDeltas(schema, slices.Clone(out), 5); err != nil || back[0] != raw {
			t.Fatalf("round trip: %q %v", back, err)
		}
	})
}

func TestColumnDeltaTimeNullMarkerStaysRawWhenUnsafe(t *testing.T) {
	const m = "[NULL]"
	cases := map[string]struct {
		field Field
		vals  []string
	}{
		"all NULL":                {nullField("TIMESTAMP", m), []string{m, m, m}},
		"marker but not declared": {Field{Name: "c", Type: "TIMESTAMP"}, []string{"2026-08-21 14:00:00", m, "2026-08-21 14:00:02"}},
		"other marker spelling":   {nullField("TIMESTAMP", "[NULL1]"), []string{"2026-08-21 14:00:00", m, "2026-08-21 14:00:02"}},
		"empty cell next to NULL": {nullField("TIMESTAMP", m), []string{"2026-08-21 14:00:00", m, ""}},
		"bad value next to NULL":  {nullField("TIMESTAMP", m), []string{"2026-02-30 00:00:00", m, "2026-02-28 00:00:00"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			schema := Schema{Fields: []Field{c.field}}
			if out, changed := EncodeColumnDeltas(schema, []string{strings.Join(c.vals, "|")}); changed {
				t.Fatalf("expected raw column, got %v", out)
			}
		})
	}
}

func TestColumnDeltaTimeNullRejectsBadPayload(t *testing.T) {
	withNull := Schema{Fields: []Field{nullField("TIMESTAMP", "[NULL]")}}
	noNull := Schema{Fields: []Field{{Name: "c", Type: "TIMESTAMP"}}}
	for _, c := range []struct {
		name   string
		schema Schema
		col    string
		recs   int
	}{
		{"N without a declared marker", noNull, "S0|1|N", 2},
		{"all N", withNull, "S0|N|N", 2},
		{"lowercase n", withNull, "S0|1|n", 2},
		{"N with sign", withNull, "S0|1|+N", 2},
		{"too few tokens", withNull, "S0|1|N", 3},
		{"overflow across NULL", withNull, "S0|9223372036854775807|N|1", 3},
	} {
		if out, err := restoreColumnDeltas(c.schema, []string{"2", c.col}, c.recs); err == nil {
			t.Errorf("%s: accepted %v", c.name, out)
		}
	}
}

func TestColumnDeltaTimeNullRandomRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(23))
	for iter := 0; iter < 300; iter++ {
		n := 2 + rng.Intn(80)
		vals := make([]string, n)
		cur := time.Date(2000+rng.Intn(40), time.Month(1+rng.Intn(12)), 1+rng.Intn(28), 0, 0, 0, 0, time.UTC)
		for i := range vals {
			cur = cur.Add(time.Duration(rng.Int63n(int64(48*time.Hour))) - 6*time.Hour)
			if rng.Intn(4) == 0 {
				vals[i] = "[NULL]"
				continue
			}
			s := cur.Format("2006-01-02T15:04:05")
			if us := rng.Intn(1_000_000); us != 0 && rng.Intn(2) == 0 {
				s += "." + strings.TrimRight(fmt.Sprintf("%06d", us), "0")
			}
			vals[i] = s + "Z"
		}
		schema := Schema{Fields: []Field{nullField("TIMESTAMP", "[NULL]")}}
		raw := strings.Join(vals, "|")
		out, changed := EncodeColumnDeltas(schema, []string{raw})
		if !changed {
			continue
		}
		back, err := restoreColumnDeltas(schema, slices.Clone(out), n)
		if err != nil || back[0] != raw {
			t.Fatalf("iter %d: %q err %v want %q", iter, back, err, raw)
		}
	}
}

// The hand-written calendar arithmetic must agree with package time over the
// whole supported range, including before 1970 and around century leap rules.
func TestCivilDaysMatchTimePackage(t *testing.T) {
	for z := int64(-719162); z <= 2932896; z++ {
		tm := time.Unix(z*86400, 0).UTC()
		y, m, d := civilFromDays(z)
		if y != tm.Year() || m != int(tm.Month()) || d != tm.Day() {
			t.Fatalf("civilFromDays(%d) = %d-%d-%d, want %s", z, y, m, d, tm.Format("2006-01-02"))
		}
		if got := daysFromCivil(y, m, d); got != z {
			t.Fatalf("daysFromCivil(%d-%d-%d) = %d, want %d", y, m, d, got, z)
		}
	}
}

func TestDTFormatMatchesTimePackage(t *testing.T) {
	l := dtLayout{sep: 'T', trimmed: true, suffix: "Z"}
	for _, sec := range []int64{-62135596800, -1, 0, 1, 951782400, 253402300799} {
		for _, fr := range []int64{0, 1, 120000, 999999} {
			v := sec*1e6 + fr
			var buf [48]byte
			out, ok := l.appendFormat(buf[:0], v)
			got := string(out)
			want := time.Unix(sec, fr*1000).UTC().Format("2006-01-02T15:04:05.999999999Z")
			if !ok || got != want {
				t.Fatalf("format(%d) = %q, want %q", v, got, want)
			}
		}
	}
}
