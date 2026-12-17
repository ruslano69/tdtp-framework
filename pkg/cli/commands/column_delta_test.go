package commands

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/ruslano69/tdtp-framework/pkg/core/packet"
)

func TestColumnDeltaCompressedExport(t *testing.T) {
	for _, algo := range []string{"zstd", "kanzi"} {
		t.Run(algo, func(t *testing.T) {
			schema := packet.Schema{Fields: []packet.Field{{Name: "id", Type: "INTEGER"}, {Name: "text", Type: "TEXT"}}}
			rows := make([][]string, 4096)
			for i := range rows {
				rows[i] = []string{strconv.Itoa(1000000 + i), fmt.Sprintf("group=%d|\nкирилиця", i%7)}
			}
			g := packet.NewGenerator()
			build := func(data [][]string, columnar, delta bool) ([]byte, string) {
				t.Helper()
				pkts, err := g.GenerateReference("T", schema, data)
				if err != nil || len(pkts) != 1 {
					t.Fatalf("generate: packets=%d, %v", len(pkts), err)
				}
				level := 3
				if algo == "kanzi" {
					level = 6
				}
				pkt := pkts[0]
				if err := compressPacketDataWithDelta(pkt, level, algo, true, columnar, delta); err != nil {
					t.Fatal(err)
				}
				xmlBytes, err := g.ToXML(pkt, false)
				if err != nil {
					t.Fatal(err)
				}
				return xmlBytes, pkt.Data.Compression
			}
			raw, _ := build(rows, true, false)
			compressed, codec := build(rows, true, true)
			if codec != algo+packet.ColumnDeltaV1Suffix || len(compressed) >= len(raw) {
				t.Fatalf("expected a smaller delta packet: codec=%s bytes=%d vs %d", codec, len(compressed), len(raw))
			}
			p, err := packet.NewParser().ParseBytes(compressed)
			if err != nil {
				t.Fatal(err)
			}
			if err := decompressPacketData(p); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(p.GetRows(), rows) {
				t.Fatal("round trip changed the data")
			}
			_, rowCodec := build(rows, false, true)
			if rowCodec != algo {
				t.Fatalf("row compression changed to %s", rowCodec)
			}
			fallback, fallbackCodec := build([][]string{{"1", strings.Repeat("a", 64)}, {"2", ""}}, true, true)
			if fallbackCodec != algo || len(fallback) == 0 {
				t.Fatalf("incompressible/tiny candidate did not fall back: %s", fallbackCodec)
			}
		})
	}
}
