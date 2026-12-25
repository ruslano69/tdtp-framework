package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/ruslano69/tdtp-framework/pkg/adapters"
	"github.com/ruslano69/tdtp-framework/pkg/adapters/base"
	"github.com/ruslano69/tdtp-framework/pkg/core/packet"
	"github.com/ruslano69/tdtp-framework/pkg/core/tdtql"
)

// ========== Публичные методы (делегируют в ExportHelper) ==========

// SetMaxMessageSize задаёт максимальный размер одного TDTP пакета (в байтах).
// Вызывается из CLI при указании --packet-size.
func (a *Adapter) SetMaxMessageSize(size int) {
	a.exportHelper.SetMaxMessageSize(size)
}

// SetSkipSpecialValues включает режим --fast: DetectAndApply пропускается.
func (a *Adapter) SetSkipSpecialValues(skip bool) {
	a.exportHelper.SetSkipSpecialValues(skip)
}

// SetMaxFallbackRows задаёт лимит строк для in-memory fallback при провале SQL pushdown.
func (a *Adapter) SetMaxFallbackRows(n int64) {
	a.exportHelper.SetMaxFallbackRows(n)
}

// SetColumnarLayout включает колоночную раскладку Data (--columnar).
func (a *Adapter) SetColumnarLayout(on bool) {
	a.exportHelper.SetColumnarLayout(on)
}

// ExportTable экспортирует всю таблицу - просто делегируем
func (a *Adapter) ExportTable(ctx context.Context, tableName string) ([]*packet.DataPacket, error) {
	return a.exportHelper.ExportTable(ctx, tableName)
}

// ExportTableWithQuery экспортирует с TDTQL фильтрацией - просто делегируем
func (a *Adapter) ExportTableWithQuery(ctx context.Context, tableName string, query *packet.Query, sender, recipient string) ([]*packet.DataPacket, error) {
	return a.exportHelper.ExportTableWithQuery(ctx, tableName, query, sender, recipient)
}

// ExportTableIncremental - пока не реализовано
func (a *Adapter) ExportTableIncremental(ctx context.Context, tableName string, incrementalConfig adapters.IncrementalConfig) ([]*packet.DataPacket, string, error) {
	return nil, "", fmt.Errorf("incremental export not yet implemented for MySQL adapter")
}

// ========== base.SchemaReader interface ==========

// GetTableSchema читает схему таблицы из information_schema
func (a *Adapter) GetTableSchema(ctx context.Context, tableName string) (packet.Schema, error) {
	tableName = tdtql.StripBrackets(tableName)
	query := `
		SELECT
			column_name,
			data_type,
			character_maximum_length,
			numeric_precision,
			numeric_scale,
			datetime_precision,
			is_nullable,
			column_key,
			extra
		FROM information_schema.columns
		WHERE table_schema = DATABASE() AND table_name = ?
		ORDER BY ordinal_position
	`

	rows, err := a.db.QueryContext(ctx, query, tableName)
	if err != nil {
		return packet.Schema{}, fmt.Errorf("failed to query table schema: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var fields []packet.Field
	for rows.Next() {
		var (
			columnName string
			dataType   string
			charLength sql.NullInt64
			numPrec    sql.NullInt64
			numScale   sql.NullInt64
			dtPrec     sql.NullInt64
			isNullable string
			columnKey  string
			extra      string
		)

		if err := rows.Scan(&columnName, &dataType, &charLength, &numPrec, &numScale, &dtPrec, &isNullable, &columnKey, &extra); err != nil {
			return packet.Schema{}, err
		}

		// Конвертируем MySQL тип в TDTP тип через types.go
		isPrimaryKey := (columnKey == "PRI")
		field, err := BuildFieldFromColumn(columnName, dataType, isPrimaryKey)
		if err != nil {
			return packet.Schema{}, err
		}

		// "STORED GENERATED" / "VIRTUAL GENERATED"; "DEFAULT_GENERATED" — это
		// обычная колонка с выражением в DEFAULT. AUTO_INCREMENT принимает
		// чужие значения и read-only не считается.
		upperExtra := strings.ToUpper(extra)
		field.ReadOnly = strings.Contains(upperExtra, "STORED GENERATED") || strings.Contains(upperExtra, "VIRTUAL GENERATED")

		// Разрядность дробной части хранится отдельной колонкой:
		// data_type для datetime(6) — это просто "datetime", без параметров,
		// так что BuildFieldFromColumn её увидеть не может. Без неё импорт
		// отдал бы в колонку целые секунды и микросекунды бы пропали.
		if dtPrec.Valid && isFractionalSecondsType(field) {
			field.Precision = clampFractionalPrecision(int(dtPrec.Int64))
		}
		// Same for DECIMAL: "decimal" carries no (p,s), and the (18,2)
		// fallback refused DECIMAL(20,4) values — 0.0001 "exceeds scale 2" —
		// so they reached the packet unvalidated, by the parse-error path.
		if field.Type == "DECIMAL" && numPrec.Valid && numScale.Valid {
			field.Precision, field.Scale = int(numPrec.Int64), int(numScale.Int64)
		}
		// And for CHAR/VARCHAR: "char" carries no length either, so CHAR(10)
		// was declared as CHAR(1) and VARCHAR(100) as VARCHAR(255) — the
		// fallbacks in BuildFieldFromColumn. The import then refused any
		// CHAR value longer than one character ("text length exceeds 1").
		if (field.Type == "CHAR" || field.Type == "VARCHAR") && charLength.Valid && charLength.Int64 > 0 {
			field.Length = int(charLength.Int64)
		}

		fields = append(fields, field)
	}

	if len(fields) == 0 {
		return packet.Schema{}, fmt.Errorf("table %s not found or has no columns", tableName)
	}

	return packet.Schema{Fields: fields}, rows.Err()
}

// ========== base.DataReader interface ==========

// ReadAllRows читает все строки из таблицы
func (a *Adapter) ReadAllRows(ctx context.Context, tableName string, pkgSchema packet.Schema) ([][]string, error) {
	tableName = tdtql.StripBrackets(tableName)
	// Формируем список колонок с backtick quoting
	columns := make([]string, 0, len(pkgSchema.Fields))
	for _, field := range pkgSchema.Fields {
		columns = append(columns, fmt.Sprintf("`%s`", field.Name))
	}

	query := fmt.Sprintf("SELECT %s FROM `%s`", strings.Join(columns, ", "), tableName)
	return a.ReadRowsWithSQL(ctx, query, pkgSchema)
}

// ReadRowsWithSQL выполняет SQL и возвращает строки
func (a *Adapter) ReadRowsWithSQL(ctx context.Context, sqlQuery string, pkgSchema packet.Schema) ([][]string, error) {
	rows, err := a.db.QueryContext(ctx, sqlQuery)
	if err != nil {
		return nil, fmt.Errorf("failed to execute SQL: %w", err)
	}
	defer func() { _ = rows.Close() }()

	return base.ScanSQLRows(rows, pkgSchema, a.converter, "mysql")
}

// GetRowCount возвращает количество строк в таблице
func (a *Adapter) GetRowCount(ctx context.Context, tableName string) (int64, error) {
	tableName = tdtql.StripBrackets(tableName)
	var count int64
	query := fmt.Sprintf("SELECT COUNT(*) FROM `%s`", tableName)
	err := a.db.QueryRowContext(ctx, query).Scan(&count)
	return count, err
}
