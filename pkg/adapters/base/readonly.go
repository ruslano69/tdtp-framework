package base

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/ruslano69/tdtp-framework/pkg/core/packet"
)

// Read-only поле — колонка, значение которой ставит сама база и чужое при
// обычной вставке отвергает. Какие колонки такие, решает адаптер и помечает
// packet.Field.ReadOnly в GetTableSchema; правило экспорта одно на всех: без
// --readonly-fields такие колонки в пакет не попадают.

type (
	readOnlyKey     struct{}
	readOnlyKeepKey struct{}
)

// WithIncludeReadOnlyFields передаёт адаптеру флаг --readonly-fields.
func WithIncludeReadOnlyFields(ctx context.Context, include bool) context.Context {
	return context.WithValue(ctx, readOnlyKey{}, include)
}

// IncludeReadOnlyFields сообщает, просили ли выгружать read-only поля.
// По умолчанию — нет.
func IncludeReadOnlyFields(ctx context.Context) bool {
	include, _ := ctx.Value(readOnlyKey{}).(bool)
	return include
}

// WithKeptField оставляет в экспорте одно read-only поле независимо от флага.
// Инкрементальная выгрузка держится на tracking-поле, а это часто identity.
func WithKeptField(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, readOnlyKeepKey{}, name)
}

// FilterReadOnlyFields убирает read-only поля из схемы и строк, если их не
// просили оставить. Работает и без строк (nil): потоковое чтение согласовывает
// схему до первой строки.
func FilterReadOnlyFields(ctx context.Context, schema packet.Schema, rows [][]string) (packet.Schema, [][]string) {
	if IncludeReadOnlyFields(ctx) {
		return schema, rows
	}
	kept, _ := ctx.Value(readOnlyKeepKey{}).(string)

	var keep []int
	var fields []packet.Field
	for i, field := range schema.Fields {
		if !field.ReadOnly || (kept != "" && strings.EqualFold(field.Name, kept)) {
			keep = append(keep, i)
			fields = append(fields, field)
		}
	}
	if len(keep) == len(schema.Fields) {
		return schema, rows
	}

	filtered := make([][]string, len(rows))
	for i, row := range rows {
		out := make([]string, len(keep))
		for j, idx := range keep {
			if idx < len(row) {
				out[j] = row[idx]
			}
		}
		filtered[i] = out
	}
	return packet.Schema{Fields: fields}, filtered
}

// DropReadOnlyFields — то же, что FilterReadOnlyFields, но не молча: называет выброшенные колонки, а если не осталось ни одной,
// возвращает ошибку.
func DropReadOnlyFields(ctx context.Context, tableName string, schema packet.Schema, rows [][]string) (packet.Schema, [][]string, error) {
	filtered, filteredRows := FilterReadOnlyFields(ctx, schema, rows)
	if len(filtered.Fields) == len(schema.Fields) {
		return filtered, filteredRows, nil
	}
	if len(filtered.Fields) == 0 {
		return filtered, nil, fmt.Errorf("no exportable columns in %q: every field is read-only (use --readonly-fields)", tableName)
	}
	var dropped []string
	next := 0
	for _, f := range schema.Fields {
		if next < len(filtered.Fields) && filtered.Fields[next].Name == f.Name {
			next++
			continue
		}
		dropped = append(dropped, f.Name)
	}
	log.Printf("NOTICE: table %q: read-only columns left out: %s. Use --readonly-fields to export them",
		tableName, strings.Join(dropped, ", "))
	return filtered, filteredRows, nil
}
