package packet

import (
	"slices"
	"testing"
)

func TestColumnDeltaV1RoundTrip(t *testing.T) {
	schema := Schema{Fields: []Field{
		{Name: "id", Type: "INTEGER"},
		{Name: "label", Type: "TEXT"},
		{Name: "nullable", Type: "INTEGER"},
		{Name: "noncanonical", Type: "INT"},
		{Name: "overflow", Type: "INTEGER"},
		{Name: "signed", Type: "INT"},
	}}
	input := []string{
		"10000|10001|10002", `10000|10001|literal\|pipe`, "1||3", "01|+2|-0",
		"-9223372036854775808|9223372036854775807|0", "-10005|-10007|-10001",
	}
	mode, ok := EncodeColumnDeltas(schema, input)
	if !ok || mode[0] != "100001" || mode[1] != "10000|1|1" || mode[6] != "-10005|-2|6" {
		t.Fatalf("wrong encoding: %v", mode)
	}
	output, err := restoreColumnDeltas(schema, mode, 3)
	if err != nil || !slices.Equal(input, output) {
		t.Fatalf("round trip: %v / %v", output, err)
	}
}

func TestColumnDeltaV1RejectsBadPayload(t *testing.T) {
	schema := Schema{Fields: []Field{{Type: "INTEGER"}, {Type: "TEXT"}}}
	for _, cols := range [][]string{
		nil, {"10", "5|1"}, {"1", "5|1", "a|b"}, {"01", "1|2", "3|4"},
		{"00", "5|1", "a|b"}, {"10", "5||1", "a|b"},
		{"10", "5|+1", "a|b"}, {"10", "9223372036854775807|1", "a|b"},
		{"10", "-9223372036854775808|-1", "a|b"},
	} {
		if out, err := restoreColumnDeltas(schema, cols, 2); err == nil {
			t.Errorf("accepted invalid delta payload: %v", out)
		}
	}
}
