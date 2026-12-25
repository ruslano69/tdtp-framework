package postgres

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/ruslano69/tdtp-framework/pkg/core/packet"
)

// textResultFormats — опция запроса, по которой сервер сам присылает массивы,
// диапазоны, interval, bit и геометрию в текстовой записи PostgreSQL: {a,b},
// [1,5), "1 day 02:00:00". Так массив описан в спецификации TDTP, и строку в
// таком виде PostgreSQL принимает при импорте без преобразований.
//
// Собирать эту запись из rows.Values() нельзя: там массив — тот же []any, что
// у jsonb (уходил бы JSON-списком, который сервер массивом не считает), без
// размерностей и границ, а остальные типы — структуры pgtype.
//
// Передаётся первым аргументом Query, до параметров. Типов вне этого списка
// опция не касается: их формат выбирает pgx, как и раньше.
var textResultFormats = sync.OnceValue(func() pgx.QueryResultFormatsByOID {
	const lastBuiltinOID = 16383 // дальше типы, созданные в базе: pgx их не знает и берёт текстом
	formats := pgx.QueryResultFormatsByOID{}
	m := pgtype.NewMap()
	for oid := uint32(1); oid <= lastBuiltinOID; oid++ {
		if t, ok := m.TypeForOID(oid); ok && keepsPGText(t.Codec) {
			formats[oid] = pgtype.TextFormatCode
		}
	}
	return formats
})

func keepsPGText(codec pgtype.Codec) bool {
	switch codec.(type) {
	case *pgtype.ArrayCodec, *pgtype.RangeCodec, *pgtype.MultirangeCodec,
		pgtype.IntervalCodec, pgtype.BitsCodec,
		pgtype.PointCodec, pgtype.LineCodec, pgtype.LsegCodec, pgtype.BoxCodec,
		pgtype.PathCodec, pgtype.PolygonCodec, pgtype.CircleCodec:
		return true
	}
	return false
}

// readValues — rows.Values(), где значения типов из textResultFormats
// оставлены текстом сервера. Запрос должен быть выполнен с этой опцией.
func readValues(rows pgx.Rows) ([]any, error) {
	values, err := rows.Values()
	if err != nil {
		return nil, err
	}
	for i, fd := range rows.FieldDescriptions() {
		if _, ok := textResultFormats()[fd.DataTypeOID]; ok && fd.Format == pgtype.TextFormatCode && values[i] != nil {
			values[i] = string(rows.RawValues()[i])
		}
	}
	return values, nil
}

// copyArrayDecoder готовит значения массивов для COPY. pgx пишет COPY в
// бинарном формате и строку-литерал разбирает сам, теряя размерности:
// {{1,2},{3,4}} ложился в таблицу как {1,2,3,4}. pgtype.Array их сохраняет, но
// для разбора нужен настоящий тип колонки, а в пакете его нет — спрашиваем
// у таблицы.
//
// Возвращает nil, если массивов в схеме нет.
func (a *Adapter) copyArrayDecoder(ctx context.Context, tableName string, fields []packet.Field) (func(i int, val any) (any, error), error) {
	var columns []string
	var index []int
	for i, f := range fields {
		if f.Subtype == "array" {
			columns = append(columns, QuoteIdentifier(f.Name))
			index = append(index, i)
		}
	}
	if len(columns) == 0 {
		return nil, nil
	}

	table := QuoteIdentifier(tableName)
	if a.schema != "public" {
		table = QuoteIdentifier(a.schema) + "." + table
	}
	rows, err := a.pool.Query(ctx, fmt.Sprintf("SELECT %s FROM %s LIMIT 0", strings.Join(columns, ", "), table))
	if err != nil {
		return nil, fmt.Errorf("failed to read array column types: %w", err)
	}
	defer rows.Close()
	oids := make(map[int]uint32, len(index))
	for n, fd := range rows.FieldDescriptions() {
		oids[index[n]] = fd.DataTypeOID
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read array column types: %w", err)
	}

	m := pgtype.NewMap()
	return func(i int, val any) (any, error) {
		literal, ok := val.(string)
		oid, isArray := oids[i]
		if !ok || !isArray {
			return val, nil
		}
		t, known := m.TypeForOID(oid)
		if !known {
			return val, nil
		}
		if _, isArray := t.Codec.(*pgtype.ArrayCodec); !isArray {
			return val, nil // в таблице это не массив, например TEXT
		}
		var arr pgtype.Array[any]
		if err := m.Scan(oid, pgtype.TextFormatCode, []byte(literal), &arr); err != nil {
			return nil, fmt.Errorf("column %s: %w", fields[i].Name, err)
		}
		return arr, nil
	}, nil
}
