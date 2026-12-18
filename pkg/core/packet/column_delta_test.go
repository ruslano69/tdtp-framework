package packet

import (
	"context"
	"slices"
	"strings"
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

// A variant of zstd/kanzi this reader does not know must be refused by name,
// before the payload is touched, with a message that points at the version.
func TestUnknownCompressionVariantNamesTheCause(t *testing.T) {
	for _, wire := range []string{"zstd-col-delta-v2", "kanzi-col-delta-v9", "zstd-something"} {
		pkt := &DataPacket{}
		pkt.Data.Compression = wire
		pkt.Data.Rows = []Row{{Value: "not even base64 !!"}}
		called := false
		err := NewParser().DecompressData(context.Background(), pkt, func(context.Context, string, string) ([]string, error) {
			called = true
			return nil, nil
		})
		if err == nil || called {
			t.Fatalf("%s: err=%v, decompressor called=%v", wire, err, called)
		}
		if !strings.Contains(err.Error(), wire) || !strings.Contains(err.Error(), "newer") {
			t.Errorf("%s: unhelpful message: %v", wire, err)
		}
	}
	for _, wire := range []string{"zstd", "kanzi", "zstd-col-delta-v1", "kanzi-col-delta-v1"} {
		if err := checkKnownCompression(wire, strings.TrimSuffix(wire, ColumnDeltaV1Suffix), strings.HasSuffix(wire, ColumnDeltaV1Suffix)); err != nil {
			t.Errorf("%s refused: %v", wire, err)
		}
	}
}
