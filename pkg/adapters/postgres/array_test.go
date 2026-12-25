package postgres

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/ruslano69/tdtp-framework/pkg/adapters"
)

// information_schema называет массив словом "ARRAY", а не "text[]": поле
// выходило обычным текстом, и типизированное чтение брало его бинарные байты.
func TestPostgreSQLToTDTP_InformationSchemaArray(t *testing.T) {
	for _, pgType := range []string{"ARRAY", "text[]"} {
		if _, subtype, _ := PostgreSQLToTDTP(pgType); subtype != "array" {
			t.Errorf("%s: subtype = %q, want array", pgType, subtype)
		}
	}
}

// Таблицы без uuid/json читались типизированным путём и падали на первом же
// массиве; таблицы с uuid/json выгружали их JSON-списком,
// который не загружался назад.
func TestIntegration_ArrayRoundTrip(t *testing.T) {
	ctx := context.Background()
	adapter, err := NewAdapter(testConnString)
	if err != nil {
		t.Skipf("PostgreSQL not available: %v", err)
	}
	defer adapter.Close(ctx)

	exec := func(sql string) {
		t.Helper()
		if _, err := adapter.pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	dump := func(table string) string {
		t.Helper()
		var s string
		if err := adapter.pool.QueryRow(ctx,
			`SELECT coalesce(string_agg(x::text, E'\n' ORDER BY id), '') FROM `+table+` x`).Scan(&s); err != nil {
			t.Fatalf("dump %s: %v", table, err)
		}
		return s
	}

	for i, tc := range []struct{ name, columns, rows string }{
		{"text", `a text[]`, `(1, '{x,y}'), (2, '{}'), (3, NULL), (4, '{NULL,"NULL","","q\"q","b\\b","{x,y}","p|p"}'), (5, E'{"line1\nline2","Київ"}')`},
		{"numbers", `a int[], b bigint[], c numeric[], d float8[], e bool[]`,
			`(1, '{1,-2}', '{9223372036854775807}', '{1.50,123456789012345678901.123456789,NaN}', '{1.1,NaN,Infinity}', '{t,f,NULL}')`},
		{"times", `a date[], b timestamp[], c timestamptz[], d time[]`,
			`(1, '{2026-01-02,1999-12-31}', '{2026-01-02 03:04:05.123456}', '{2026-01-02 03:04:05+02}', '{14:38:11.527}')`},
		{"other", `a uuid[], b bytea[], c inet[], d varchar(5)[], e interval[]`,
			`(1, '{e4e7cb63-982e-461d-939d-fd0b59c399b6}', '{"\\x00ff"}', '{10.0.0.1/32}', '{abc}', '{1 day 02:00:00}')`},
		{"dimensions", `a int[], b text[]`, `(1, '{{1,2},{3,4}}', '[5:6]={a,b}')`},
		{"next to uuid", `u uuid, a text[]`, `(1, 'e4e7cb63-982e-461d-939d-fd0b59c399b6', '{x}')`},
		{"scalars unknown to the schema", `a interval, b int4range, c point, d bit(3), e money, f tstzrange, g daterange, h int4multirange, i box`,
			`(1, '1 mon 2 days 03:04:05.6', '[1,5)', '(1.5,2)', '101', '12.34', '[2026-01-02 03:04:05+02,)', 'empty', '{[1,3),[5,8)}', '(3,4),(1,2)'), (2, NULL, NULL, NULL, NULL, NULL, NULL, '[2026-01-02,2026-02-03)', NULL, NULL)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Своё имя у каждого случая: pgx кэширует план "SELECT *" по тексту.
			table := fmt.Sprintf("zz_array_test_%d", i)
			exec(`DROP TABLE IF EXISTS ` + table)
			t.Cleanup(func() { _, _ = adapter.pool.Exec(ctx, `DROP TABLE IF EXISTS `+table) })
			exec(`CREATE TABLE ` + table + ` (id int primary key, ` + tc.columns + `)`)
			exec(`INSERT INTO ` + table + ` VALUES ` + tc.rows)
			want := dump(table)

			packets, err := adapter.ExportTable(ctx, table)
			if err != nil {
				t.Fatalf("export: %v", err)
			}
			if tc.name == "text" && !strings.HasPrefix(packets[0].GetRows()[0][1], "{") {
				t.Errorf("array must be a PostgreSQL literal, as the TDTP specification has it: %q", packets[0].GetRows()[0][1])
			}
			for _, p := range packets {
				p.MaterializeRows()
				for _, r := range p.Data.Rows {
					if strings.ContainsRune(r.Value, 0) {
						t.Fatalf("binary bytes in the packet: %q", r.Value)
					}
				}
			}

			// INSERT и COPY в ту же таблицу, с исходными типами колонок.
			for name, load := range map[string]func() error{
				"insert": func() error { return adapter.ImportPackets(ctx, packets, adapters.StrategyReplace) },
				"copy":   func() error { return adapter.importWithCopy(ctx, packets[0]) },
			} {
				if name == "copy" && strings.HasPrefix(tc.name, "scalars") {
					continue // тип такой колонки пакет не хранит: COPY работает только в TEXT
				}
				exec(`TRUNCATE ` + table)
				if err := load(); err != nil {
					t.Errorf("%s: %v\npacket: %+v", name, err, packets[0].Data.Rows)
					continue
				}
				if got := dump(table); got != want {
					t.Errorf("%s round trip\n got %s\nwant %s\npacket: %+v", name, got, want, packets[0].Data.Rows)
				}
			}
		})
	}
}

// Источник пайплайна читает не таблицу, а запрос. Массив обязан выйти тем же
// литералом, а to_jsonb — остаться JSON: им массив отдают базам без массивов.
func TestIntegration_ArrayInRawQuery(t *testing.T) {
	ctx := context.Background()
	adapter, err := NewAdapter(testConnString)
	if err != nil {
		t.Skipf("PostgreSQL not available: %v", err)
	}
	defer adapter.Close(ctx)

	pkt, err := adapter.ExecuteRawQuery(ctx,
		`SELECT '{a,"b c"}'::text[], to_jsonb('{a,"b c"}'::text[]), '1 day 02:00:00'::interval, int4range(1,5)`)
	if err != nil {
		t.Fatal(err)
	}
	got := pkt.GetRows()[0]
	want := []string{`{a,"b c"}`, `["a","b c"]`, `1 day 02:00:00`, `[1,5)`}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("column %d = %q, want %q", i+1, got[i], want[i])
		}
	}
}
