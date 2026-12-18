package packet

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
)

// ColumnDeltaV1Suffix distinguishes the experimental payload from ordinary
// compressed columns. The first decompressed entry is a 0/1 mode map, then
// one entry per field. Even readers that fall back to zstd for unknown
// algorithms reject the extra entry instead of returning incorrect values.
const ColumnDeltaV1Suffix = "-col-delta-v1"

// EncodeColumnDeltas prepares canonical signed decimal INTEGER/INT columns
// for compression. Each packet stores its own first value for each converted
// column. Unsupported or noncanonical columns are kept byte-for-byte.
func EncodeColumnDeltas(schema Schema, cols []string) ([]string, bool) {
	return encodeColumnDeltas(schema, cols, true)
}

// EncodeIntegerColumnDeltas is EncodeColumnDeltas limited to integer columns
// (mode 1). A writer compares it with the full encoding, because a date/time
// column that does not run in order can compress worse as numbers than as text.
func EncodeIntegerColumnDeltas(schema Schema, cols []string) ([]string, bool) {
	return encodeColumnDeltas(schema, cols, false)
}

func encodeColumnDeltas(schema Schema, cols []string, withTime bool) ([]string, bool) {
	if len(cols) != len(schema.Fields) {
		return nil, false
	}
	modes := make([]byte, len(cols))
	out := make([]string, len(cols)+1)
	changed := false
	var wg sync.WaitGroup
	for i, raw := range cols {
		modes[i], out[i+1] = '0', raw
		if deltaIntegerField(schema.Fields[i]) {
			if encoded, ok := encodeDeltaColumn(raw); ok {
				modes[i], out[i+1], changed = '1', encoded, true
			}
			continue
		}
		if date, ts := dateTimeField(schema.Fields[i]); withTime && (date || ts) {
			// Columns are independent and write only their own slots, so the
			// date/time ones (the expensive ones) are encoded concurrently.
			// Results land by index: the output does not depend on scheduling.
			wg.Add(1)
			go func() {
				defer wg.Done()
				if encoded, ok := encodeDateTimeColumn(raw, schema.Fields[i]); ok {
					modes[i], out[i+1] = '2', encoded
				}
			}()
		}
	}
	wg.Wait()
	for _, m := range modes {
		if m != '0' {
			changed = true
		}
	}
	out[0] = string(modes)
	return out, changed
}

func deltaIntegerField(f Field) bool {
	// Custom NULL/special markers and fixed fields stay on the raw path.
	return (f.Type == "INTEGER" || f.Type == "INT") && !f.Fixed && f.SpecialValues == nil
}

func encodeDeltaColumn(raw string) (string, bool) {
	if !strings.Contains(raw, "|") {
		return "", false
	}
	var out strings.Builder
	var prev int64
	first := true
	var scratch [20]byte
	for s := range strings.SplitSeq(raw, "|") {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || string(strconv.AppendInt(scratch[:0], n, 10)) != s {
			return "", false
		}
		if first {
			out.WriteString(s)
			first = false
		} else {
			if (prev > 0 && n < math.MinInt64+prev) || (prev < 0 && n > math.MaxInt64+prev) {
				return "", false
			}
			out.WriteByte('|')
			out.Write(strconv.AppendInt(scratch[:0], n-prev, 10))
			if out.Len() >= len(raw) {
				return "", false
			}
		}
		prev = n
	}
	return out.String(), true
}

func restoreColumnDeltas(schema Schema, cols []string, records int) ([]string, error) {
	if len(cols) != 1+len(schema.Fields) || len(cols[0]) != len(schema.Fields) {
		return nil, fmt.Errorf("column delta: invalid column count or mode map")
	}
	out := cols[1:]
	changed := false
	for i, mode := range []byte(cols[0]) {
		switch {
		case mode == '0':
		case mode == '1' && records >= 2 && deltaIntegerField(schema.Fields[i]):
			raw, err := decodeDeltaColumn(out[i], records)
			if err != nil {
				return nil, fmt.Errorf("column delta: field %q: %w", schema.Fields[i].Name, err)
			}
			out[i], changed = raw, true
		case mode == '2' && records >= 2:
			raw, err := decodeDateTimeColumn(out[i], records, schema.Fields[i])
			if err != nil {
				return nil, fmt.Errorf("column delta: field %q: %w", schema.Fields[i].Name, err)
			}
			out[i], changed = raw, true
		default:
			return nil, fmt.Errorf("column delta: invalid mode for field %q", schema.Fields[i].Name)
		}
	}
	if !changed {
		return nil, fmt.Errorf("column delta: no delta columns")
	}
	return out, nil
}

func decodeDeltaColumn(encoded string, records int) (string, error) {
	if strings.Count(encoded, "|") != records-1 {
		return "", fmt.Errorf("invalid value count")
	}
	var out strings.Builder
	var prev int64
	var scratch [20]byte
	for s := range strings.SplitSeq(encoded, "|") {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || string(strconv.AppendInt(scratch[:0], n, 10)) != s {
			return "", fmt.Errorf("invalid signed integer")
		}
		if out.Len() > 0 {
			if (n > 0 && prev > math.MaxInt64-n) || (n < 0 && prev < math.MinInt64-n) {
				return "", fmt.Errorf("integer overflow")
			}
			n += prev
			out.WriteByte('|')
		}
		out.Write(strconv.AppendInt(scratch[:0], n, 10))
		prev = n
	}
	return out.String(), nil
}
