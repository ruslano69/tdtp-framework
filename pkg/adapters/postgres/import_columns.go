package postgres

import (
	"context"
	"fmt"

	"github.com/ruslano69/tdtp-framework/pkg/core/packet"
)

// importColumns — какие поля пакета можно записать в существующую таблицу.
type importColumns struct {
	// write — номера полей пакета, которые идут в список колонок. Без
	// GENERATED ALWAYS AS (...) STORED: их значение PostgreSQL считает сам и
	// любое чужое отвергает (SQLSTATE 428C9), даже совпадающее.
	write []int
	// conflict — схема для ON CONFLICT: ключ целиком, а из остальных полей
	// только те, что можно обновить.
	conflict packet.Schema
	// overriding — "OVERRIDING SYSTEM VALUE " для GENERATED ALWAYS AS
	// IDENTITY. Без него сервер отказывает во вставке ключа из пакета, а
	// новый ключ порвал бы ссылки других таблиц.
	overriding string
}

func (a *Adapter) resolveImportColumns(ctx context.Context, tableName string, pktSchema packet.Schema) (importColumns, error) {
	rows, err := a.pool.Query(ctx, `
		SELECT column_name, is_generated = 'ALWAYS', coalesce(identity_generation = 'ALWAYS', false)
		FROM information_schema.columns
		WHERE table_schema = $1 AND table_name = $2
		  AND (is_generated = 'ALWAYS' OR identity_generation = 'ALWAYS')
	`, a.schema, tableName)
	if err != nil {
		return importColumns{}, fmt.Errorf("failed to read generated columns: %w", err)
	}
	defer rows.Close()

	generated := map[string]bool{}
	identity := map[string]bool{}
	for rows.Next() {
		var name string
		var isGenerated, isIdentity bool
		if err := rows.Scan(&name, &isGenerated, &isIdentity); err != nil {
			return importColumns{}, fmt.Errorf("failed to scan generated column: %w", err)
		}
		generated[name] = isGenerated
		identity[name] = isIdentity
	}
	if err := rows.Err(); err != nil {
		return importColumns{}, fmt.Errorf("failed to read generated columns: %w", err)
	}

	var cols importColumns
	for i, f := range pktSchema.Fields {
		if !generated[f.Name] {
			cols.write = append(cols.write, i)
		}
		if identity[f.Name] {
			cols.overriding = "OVERRIDING SYSTEM VALUE "
		}
		if f.Key || (!generated[f.Name] && !identity[f.Name]) {
			cols.conflict.Fields = append(cols.conflict.Fields, f)
		}
	}
	if len(cols.write) == 0 {
		return importColumns{}, fmt.Errorf("table %s: every column of the packet is generated, nothing to write", tableName)
	}
	return cols, nil
}
