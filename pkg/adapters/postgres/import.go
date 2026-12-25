package postgres

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ruslano69/tdtp-framework/pkg/adapters"
	"github.com/ruslano69/tdtp-framework/pkg/core/packet"
	"github.com/ruslano69/tdtp-framework/pkg/core/schema"
)

// sharedSchemaConverter — синглтон без состояния, потокобезопасен.
var sharedSchemaConverter = schema.NewConverter()

// sharedRowParser — синглтон без состояния, потокобезопасен.
// Используется для разбора TDTP-строки на значения (split по | с обработкой
// экранирования \|, \\, \n). UTF-8-safe, в отличие от прежнего локального parseRow.
var sharedRowParser = packet.NewParser()

// ImportPacket импортирует один TDTP пакет в PostgreSQL.
// StrategyCopy: атомарная замена таблицы через временную (temp → rename).
// StrategyReplace/Ignore/Fail: прямой INSERT с ON CONFLICT в существующую таблицу.
// Реализует интерфейс adapters.Adapter
func (a *Adapter) ImportPacket(ctx context.Context, pkt *packet.DataPacket, strategy adapters.ImportStrategy) error {
	pkt.MaterializeRows()
	tableName := pkt.Header.TableName

	switch strategy {
	case adapters.StrategyCopy:
		// Атомарная замена через временную таблицу
		tempTableName := generateTempTableName(tableName)

		fmt.Printf("📋 Import to temporary table: %s\n", tempTableName)

		err := a.createTableFromSchema(ctx, tempTableName, pkt.Schema)
		if err != nil {
			return fmt.Errorf("failed to create temporary table: %w", err)
		}

		tempPacket := *pkt
		tempPacket.Header.TableName = tempTableName

		if err = a.importWithCopy(ctx, &tempPacket); err != nil {
			_ = a.dropTable(ctx, tempTableName)
			return fmt.Errorf("failed to import to temporary table: %w", err)
		}

		fmt.Printf("✅ Data loaded to temporary table\n")
		fmt.Printf("🔄 Replacing production table: %s\n", tableName)

		if err = a.replaceTables(ctx, tableName, tempTableName); err != nil {
			_ = a.dropTable(ctx, tempTableName)
			return fmt.Errorf("failed to replace tables: %w", err)
		}

		fmt.Printf("✅ Production table replaced successfully\n")
		return nil

	case adapters.StrategyReplace, adapters.StrategyIgnore, adapters.StrategyFail:
		// Убеждаемся что таблица существует, затем INSERT с ON CONFLICT
		if err := a.createTableFromSchema(ctx, tableName, pkt.Schema); err != nil {
			return fmt.Errorf("failed to create table: %w", err)
		}
		return a.importWithInsert(ctx, pkt, strategy)

	default:
		return fmt.Errorf("unknown import strategy: %s", strategy)
	}
}

// ImportPackets импортирует множество пакетов атомарно через временную таблицу
// ImportPackets импортирует множество пакетов атомарно.
// StrategyCopy: атомарная замена таблицы через временную (temp → rename).
// StrategyReplace/Ignore/Fail: прямой INSERT с ON CONFLICT в существующую таблицу,
// что позволяет накапливать данные из нескольких источников/файлов без затирания.
// Реализует интерфейс adapters.Adapter
func (a *Adapter) ImportPackets(ctx context.Context, packets []*packet.DataPacket, strategy adapters.ImportStrategy) error {
	if len(packets) == 0 {
		return nil
	}

	for _, pkt := range packets {
		pkt.MaterializeRows()
	}

	tableName := packets[0].Header.TableName

	switch strategy {
	case adapters.StrategyCopy:
		// Атомарная замена через временную таблицу
		tempTableName := generateTempTableName(tableName)

		fmt.Printf("📋 Import %d packets to temporary table: %s\n", len(packets), tempTableName)

		tx, err := a.BeginTx(ctx)
		if err != nil {
			return fmt.Errorf("failed to begin transaction: %w", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()

		if err = a.createTableFromSchema(ctx, tempTableName, packets[0].Schema); err != nil {
			return fmt.Errorf("failed to create temporary table: %w", err)
		}

		for i, pkt := range packets {
			fmt.Printf("  📦 Importing packet %d/%d\n", i+1, len(packets))

			tempPacket := *pkt
			tempPacket.Header.TableName = tempTableName

			if err = a.importWithCopy(ctx, &tempPacket); err != nil {
				_ = a.dropTable(ctx, tempTableName)
				return fmt.Errorf("failed to import packet %d: %w", i+1, err)
			}
		}

		fmt.Printf("✅ All packets loaded to temporary table\n")
		fmt.Printf("🔄 Replacing production table: %s\n", tableName)

		if err = a.replaceTables(ctx, tableName, tempTableName); err != nil {
			_ = a.dropTable(ctx, tempTableName)
			return fmt.Errorf("failed to replace tables: %w", err)
		}

		if err = tx.Commit(ctx); err != nil {
			return fmt.Errorf("failed to commit transaction: %w", err)
		}

		fmt.Printf("✅ Production table replaced successfully\n")
		return nil

	case adapters.StrategyReplace, adapters.StrategyIgnore, adapters.StrategyFail:
		// Убеждаемся что таблица существует, затем INSERT с ON CONFLICT для каждого пакета
		if err := a.createTableFromSchema(ctx, tableName, packets[0].Schema); err != nil {
			return fmt.Errorf("failed to create table: %w", err)
		}

		tx, err := a.BeginTx(ctx)
		if err != nil {
			return fmt.Errorf("failed to begin transaction: %w", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()

		for i, pkt := range packets {
			fmt.Printf("  📦 Importing packet %d/%d\n", i+1, len(packets))

			if err := a.importWithInsert(ctx, pkt, strategy); err != nil {
				return fmt.Errorf("failed to import packet %d: %w", i+1, err)
			}
		}

		if err = tx.Commit(ctx); err != nil {
			return fmt.Errorf("failed to commit transaction: %w", err)
		}

		fmt.Printf("✅ All %d packets imported successfully\n", len(packets))
		return nil

	default:
		return fmt.Errorf("unknown import strategy: %s", strategy)
	}
}

// generateTempTableName генерирует имя временной таблицы
func generateTempTableName(baseName string) string {
	timestamp := time.Now().Format("20060102_150405")
	return fmt.Sprintf("%s_tmp_%s", baseName, timestamp)
}

// replaceTables заменяет продакшен таблицу временной (атомарная операция)
func (a *Adapter) replaceTables(ctx context.Context, targetTable, tempTable string) error {
	quotedTarget := QuoteIdentifier(targetTable)
	quotedTemp := QuoteIdentifier(tempTable)
	quotedOld := QuoteIdentifier(targetTable + "_old")

	if a.schema != "public" {
		quotedTarget = QuoteIdentifier(a.schema) + "." + quotedTarget
		quotedTemp = QuoteIdentifier(a.schema) + "." + quotedTemp
		quotedOld = QuoteIdentifier(a.schema) + "." + quotedOld
	}

	// Проверяем существует ли целевая таблица
	exists, err := a.TableExists(ctx, targetTable)
	if err != nil {
		return err
	}

	if exists {
		// Если таблица существует - делаем атомарную замену
		// 1. Переименовываем старую таблицу в _old
		sql := fmt.Sprintf("ALTER TABLE %s RENAME TO %s", quotedTarget, quotedOld)
		if err := a.Exec(ctx, sql); err != nil {
			return fmt.Errorf("failed to rename old table: %w", err)
		}

		// 2. Переименовываем временную таблицу в продакшен
		sql = fmt.Sprintf("ALTER TABLE %s RENAME TO %s", quotedTemp, quotedTarget)
		if err := a.Exec(ctx, sql); err != nil {
			// Откатываем - возвращаем старое имя
			rollbackSQL := fmt.Sprintf("ALTER TABLE %s RENAME TO %s", quotedOld, quotedTarget)
			_ = a.Exec(ctx, rollbackSQL)
			return fmt.Errorf("failed to rename temp table: %w", err)
		}

		// 3. Удаляем старую таблицу
		if err := a.dropTable(ctx, targetTable+"_old"); err != nil {
			// Не критично, можно оставить для ручной очистки
			fmt.Printf("⚠️  Warning: failed to drop old table %s_old: %v\n", targetTable, err)
		}
	} else {
		// Если таблицы нет - просто переименовываем временную
		sql := fmt.Sprintf("ALTER TABLE %s RENAME TO %s", quotedTemp, quotedTarget)
		if err := a.Exec(ctx, sql); err != nil {
			return fmt.Errorf("failed to rename temp table: %w", err)
		}
	}

	return nil
}

// dropTable удаляет таблицу
func (a *Adapter) dropTable(ctx context.Context, tableName string) error {
	quotedTable := QuoteIdentifier(tableName)
	if a.schema != "public" {
		quotedTable = QuoteIdentifier(a.schema) + "." + quotedTable
	}

	sql := fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE", quotedTable)
	return a.Exec(ctx, sql)
}

// createTableFromSchema создает таблицу на основе TDTP схемы
func (a *Adapter) createTableFromSchema(ctx context.Context, tableName string, pktSchema packet.Schema) error {
	quotedTable := QuoteIdentifier(tableName)
	if a.schema != "public" {
		quotedTable = QuoteIdentifier(a.schema) + "." + quotedTable
	}

	// Проверяем существование таблицы
	exists, err := a.TableExists(ctx, tableName)
	if err != nil {
		return err
	}

	if exists {
		return nil // Таблица уже существует
	}

	// Строим CREATE TABLE запрос
	columns := make([]string, 0, len(pktSchema.Fields))
	var pkColumns []string

	for _, field := range pktSchema.Fields {
		colDef := a.buildColumnDefinition(field)
		columns = append(columns, colDef)

		if field.Key {
			pkColumns = append(pkColumns, QuoteIdentifier(field.Name))
		}
	}

	createSQL := fmt.Sprintf("CREATE TABLE %s (\n  %s", quotedTable, strings.Join(columns, ",\n  "))

	// Добавляем Primary Key если есть
	if len(pkColumns) > 0 {
		createSQL += fmt.Sprintf(",\n  PRIMARY KEY (%s)", strings.Join(pkColumns, ", "))
	}

	createSQL += "\n)"

	// Выполняем CREATE TABLE
	err = a.Exec(ctx, createSQL)
	if err != nil {
		return fmt.Errorf("failed to execute CREATE TABLE: %w\nSQL: %s", err, createSQL)
	}

	// Add COMMENT ON COLUMN for fields that were sanitized (OriginalName is set)
	for _, field := range pktSchema.Fields {
		if field.OriginalName == "" {
			continue
		}
		commentSQL := fmt.Sprintf(
			"COMMENT ON COLUMN %s.%s IS 'original: %s'",
			quotedTable,
			QuoteIdentifier(field.Name),
			strings.ReplaceAll(field.OriginalName, "'", "''"), // escape single quotes
		)
		if cerr := a.Exec(ctx, commentSQL); cerr != nil {
			fmt.Printf("warning: could not add column comment for '%s': %v\n", field.Name, cerr)
		}
	}

	return nil
}

// buildColumnDefinition строит определение колонки для CREATE TABLE
func (a *Adapter) buildColumnDefinition(field packet.Field) string {
	quotedName := QuoteIdentifier(field.Name)
	pgType := TDTPToPostgreSQLStrict(field, a.strictSchema)

	return fmt.Sprintf("%s %s", quotedName, pgType)
}

// importWithInsert импортирует данные через INSERT
func (a *Adapter) importWithInsert(ctx context.Context, pkt *packet.DataPacket, strategy adapters.ImportStrategy) error {
	if len(pkt.Data.Rows) == 0 {
		return nil
	}

	quotedTable := QuoteIdentifier(pkt.Header.TableName)
	if a.schema != "public" {
		quotedTable = QuoteIdentifier(a.schema) + "." + quotedTable
	}

	cols, err := a.resolveImportColumns(ctx, pkt.Header.TableName, pkt.Schema)
	if err != nil {
		return err
	}

	// Строим список колонок
	columns := make([]string, 0, len(cols.write))
	for _, j := range cols.write {
		columns = append(columns, QuoteIdentifier(pkt.Schema.Fields[j].Name))
	}

	// Строим INSERT запрос
	insertSQL := fmt.Sprintf("INSERT INTO %s (%s) %sVALUES ", quotedTable, strings.Join(columns, ", "), cols.overriding)

	// Добавляем ON CONFLICT в зависимости от стратегии
	onConflict := a.buildOnConflictClause(cols.conflict, strategy)

	// Вставляем батчами по 1000 строк
	batchSize := 1000
	numFields := len(cols.write)

	// Предвычисляем плейсхолдеры для полного батча (строятся один раз)
	buildPlaceholders := func(rowCount int) string {
		var sb strings.Builder
		argIndex := 1
		for r := 0; r < rowCount; r++ {
			if r > 0 {
				sb.WriteString(", ")
			}
			sb.WriteByte('(')
			for f := 0; f < numFields; f++ {
				if f > 0 {
					sb.WriteString(", ")
				}
				fmt.Fprintf(&sb, "$%d", argIndex)
				argIndex++
			}
			sb.WriteByte(')')
		}
		return sb.String()
	}

	fullBatchPH := buildPlaceholders(batchSize)
	fullBatchSQL := insertSQL + fullBatchPH + onConflict
	args := make([]any, 0, batchSize*numFields)

	for i := 0; i < len(pkt.Data.Rows); i += batchSize {
		end := i + batchSize
		if end > len(pkt.Data.Rows) {
			end = len(pkt.Data.Rows)
		}

		batch := pkt.Data.Rows[i:end]
		args = args[:0]

		for _, row := range batch {
			values := sharedRowParser.GetRowValues(row)
			if len(values) != len(pkt.Schema.Fields) {
				return fmt.Errorf("row has %d values, schema has %d fields", len(values), len(pkt.Schema.Fields))
			}
			for _, j := range cols.write {
				args = append(args, a.convertValue(values[j], pkt.Schema.Fields[j]))
			}
		}

		var sql string
		if len(batch) == batchSize {
			sql = fullBatchSQL
		} else {
			sql = insertSQL + buildPlaceholders(len(batch)) + onConflict
		}

		_, err := a.pool.Exec(ctx, sql, append([]any{pgx.QueryExecModeSimpleProtocol}, args...)...)
		if err != nil {
			return fmt.Errorf("failed to insert batch: %w\nSQL: %s", err, sql)
		}
	}

	return nil
}

// buildOnConflictClause строит ON CONFLICT клаузу
func (a *Adapter) buildOnConflictClause(pktSchema packet.Schema, strategy adapters.ImportStrategy) string {
	if strategy == adapters.StrategyFail {
		return ""
	}

	// Получаем Primary Key колонки
	var pkColumns []string
	var updateColumns []string

	for _, field := range pktSchema.Fields {
		if field.Key {
			pkColumns = append(pkColumns, QuoteIdentifier(field.Name))
		} else {
			updateColumns = append(updateColumns, QuoteIdentifier(field.Name))
		}
	}

	if len(pkColumns) == 0 {
		return "" // Нет PK - не можем использовать ON CONFLICT
	}

	conflict := fmt.Sprintf(" ON CONFLICT (%s)", strings.Join(pkColumns, ", "))

	if strategy == adapters.StrategyIgnore {
		return conflict + " DO NOTHING"
	}

	if strategy == adapters.StrategyReplace {
		if len(updateColumns) == 0 {
			return conflict + " DO NOTHING"
		}

		var updates []string
		for _, col := range updateColumns {
			updates = append(updates, fmt.Sprintf("%s = EXCLUDED.%s", col, col))
		}

		return conflict + " DO UPDATE SET " + strings.Join(updates, ", ")
	}

	return ""
}

// importWithCopy импортирует данные через COPY (самый быстрый метод)
func (a *Adapter) importWithCopy(ctx context.Context, pkt *packet.DataPacket) error {
	if len(pkt.Data.Rows) == 0 {
		return nil
	}

	// Используем CopyFrom для bulk insert
	cols, err := a.resolveImportColumns(ctx, pkt.Header.TableName, pkt.Schema)
	if err != nil {
		return err
	}
	columnNames := make([]string, 0, len(cols.write))
	for _, j := range cols.write {
		columnNames = append(columnNames, pkt.Schema.Fields[j].Name)
	}

	decodeArray, err := a.copyArrayDecoder(ctx, pkt.Header.TableName, pkt.Schema.Fields)
	if err != nil {
		return err
	}

	// Подготавливаем данные для COPY
	rows := make([][]any, 0, len(pkt.Data.Rows))
	for _, row := range pkt.Data.Rows {
		values := sharedRowParser.GetRowValues(row)
		if len(values) != len(pkt.Schema.Fields) {
			return fmt.Errorf("row has %d values, schema has %d fields", len(values), len(pkt.Schema.Fields))
		}
		rowData := make([]any, len(cols.write))

		for n, j := range cols.write {
			val := a.convertValue(values[j], pkt.Schema.Fields[j])
			if decodeArray != nil {
				if val, err = decodeArray(j, val); err != nil {
					return fmt.Errorf("failed to COPY data: %w", err)
				}
			}
			rowData[n] = val
		}

		rows = append(rows, rowData)
	}

	// Выполняем COPY
	tableName := pkt.Header.TableName
	if a.schema != "public" {
		tableName = a.schema + "." + tableName
	}

	count, err := a.pool.CopyFrom(
		ctx,
		pgx.Identifier{tableName},
		columnNames,
		pgx.CopyFromRows(rows),
	)

	if err != nil {
		return fmt.Errorf("failed to COPY data: %w", err)
	}

	if int(count) != len(pkt.Data.Rows) {
		return fmt.Errorf("expected to copy %d rows, but copied %d", len(pkt.Data.Rows), count)
	}

	return nil
}

// fieldToFieldDef converts packet.Field to schema.FieldDef for type conversion
func fieldToFieldDef(field packet.Field) schema.FieldDef {
	return schema.FieldDef{
		Name:      field.Name,
		Type:      schema.DataType(field.Type),
		Subtype:   field.Subtype,
		Length:    field.Length,
		Precision: field.Precision,
		Scale:     field.Scale,
		Timezone:  field.Timezone,
		Key:       field.Key,
		Nullable:  true, // TDTP allows NULL by default for import
	}
}

// convertValue конвертирует строковое значение в правильный тип для PostgreSQL
// Использует schema.Converter для строгой типизации и валидации
func (a *Adapter) convertValue(value string, field packet.Field) any {
	// Декодируем маркеры SpecialValues до любой конвертации типа.
	// NULL и NoDate ("0000-00-00", Navision/MSSQL "нет даты") → SQL NULL.
	// Иначе сырой маркер ушёл бы в DATE/TIMESTAMP колонку и упал бы с
	// "date/time field value out of range" (SQLSTATE 22008).
	if sv := field.SpecialValues; sv != nil {
		if sv.Null != nil && value == sv.Null.Marker {
			return nil
		}
		if sv.NoDate != nil && value == sv.NoDate.Marker {
			return nil
		}
		// Бесконечности. PostgreSQL — единственная БД здесь, которая умеет
		// хранить их в DATE/TIMESTAMP, и pgx принимает для этого строковые
		// литералы. Без этой ветки маркер "INF" уходил в колонку как есть и
		// импорт падал: invalid input syntax for type date: "INF".
		// base.ConvertRowToSQLValues делает то же самое, но postgres-адаптер
		// туда не заходит — у него собственный convertValue.
		if packet.IsDateFieldType(field.Type) {
			if sv.Infinity != nil && value == sv.Infinity.Marker {
				return "infinity"
			}
			if sv.NegInfinity != nil && value == sv.NegInfinity.Marker {
				return "-infinity"
			}
		} else {
			// Числовые специальные значения: pgx принимает IEEE 754 напрямую.
			switch {
			case sv.Infinity != nil && value == sv.Infinity.Marker:
				return math.Inf(1)
			case sv.NegInfinity != nil && value == sv.NegInfinity.Marker:
				return math.Inf(-1)
			case sv.NaN != nil && value == sv.NaN.Marker:
				return math.NaN()
			}
		}
	}

	// Для типов с subtype используем строку без дополнительной конвертации
	if field.Subtype != "" {
		if value == "" {
			return nil
		}
		return value
	}

	// Конвертируем packet.Field в schema.FieldDef
	fieldDef := fieldToFieldDef(field)

	typedValue, err := sharedSchemaConverter.ParseValue(value, fieldDef)
	if err != nil {
		// Если парсинг не удался, возвращаем строку как fallback
		// (ошибка валидации будет обработана на уровне БД)
		if value == "" {
			return nil
		}
		return value
	}

	// Извлекаем значение в формате, подходящем для database/sql и pgx
	if typedValue.IsNull {
		return nil
	}

	normalized := schema.NormalizeType(typedValue.Type)
	switch normalized {
	case schema.TypeInteger:
		if typedValue.IntValue != nil {
			return *typedValue.IntValue
		}
	case schema.TypeReal, schema.TypeDecimal:
		if typedValue.DecimalValue != nil {
			return *typedValue.DecimalValue // exact; float64 keeps ~16 digits
		}
		if typedValue.FloatValue != nil {
			return *typedValue.FloatValue
		}
	case schema.TypeText:
		if typedValue.StringValue != nil {
			return *typedValue.StringValue
		}
	case schema.TypeBoolean:
		if typedValue.BoolValue != nil {
			return *typedValue.BoolValue
		}
	case schema.TypeDate, schema.TypeDatetime, schema.TypeTimestamp:
		if typedValue.TimeValue != nil {
			return *typedValue.TimeValue
		}
	case schema.TypeBlob:
		if typedValue.BlobValue != nil {
			return typedValue.BlobValue
		}
	}

	// Fallback на сырое значение
	return typedValue.RawValue
}

// ========== base.TableManager interface methods ==========

// CreateTable implements base.TableManager interface
func (a *Adapter) CreateTable(ctx context.Context, tableName string, pktSchema packet.Schema) error {
	return a.createTableFromSchema(ctx, tableName, pktSchema)
}

// DropTable implements base.TableManager interface
func (a *Adapter) DropTable(ctx context.Context, tableName string) error {
	return a.dropTable(ctx, tableName)
}

// RenameTable implements base.TableManager interface
func (a *Adapter) RenameTable(ctx context.Context, oldName, newName string) error {
	quotedOld := QuoteIdentifier(oldName)
	if a.schema != "public" {
		quotedOld = QuoteIdentifier(a.schema) + "." + quotedOld
	}
	quotedNew := QuoteIdentifier(newName)
	sql := fmt.Sprintf("ALTER TABLE %s RENAME TO %s", quotedOld, quotedNew)
	return a.Exec(ctx, sql)
}

// ========== base.DataInserter interface methods ==========

// InsertRows implements base.DataInserter interface
// Uses COPY for bulk insert (PostgreSQL-specific fast path)
func (a *Adapter) InsertRows(ctx context.Context, tableName string, pktSchema packet.Schema, rows []packet.Row, strategy adapters.ImportStrategy) error {
	// PostgreSQL adapter использует COPY command для bulk insert
	// Это быстрее чем INSERT statements
	pkt := &packet.DataPacket{
		Header: packet.Header{
			TableName: tableName,
		},
		Schema: pktSchema,
	}
	pkt.Data.Rows = rows

	// Use COPY for fast bulk insert
	return a.importWithCopy(ctx, pkt)
}

// ========== base.TransactionManager interface methods ==========

// BeginTx implements base.TransactionManager interface (уже определен в adapter.go)
// CommitTx и RollbackTx не нужны так как используется pgx.Tx
