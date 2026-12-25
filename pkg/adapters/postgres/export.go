package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/ruslano69/tdtp-framework/pkg/adapters"
	"github.com/ruslano69/tdtp-framework/pkg/adapters/base"
	"github.com/ruslano69/tdtp-framework/pkg/core/packet"
	"github.com/ruslano69/tdtp-framework/pkg/core/tdtql"
)

// GetTableSchema читает схему таблицы из PostgreSQL через information_schema
// Реализует интерфейс adapters.Adapter
func (a *Adapter) GetTableSchema(ctx context.Context, tableName string) (packet.Schema, error) {
	tableName = tdtql.StripBrackets(tableName)
	query := `
		SELECT
			column_name,
			data_type,
			character_maximum_length,
			numeric_precision,
			numeric_scale,
			is_nullable,
			column_default,
			is_generated = 'ALWAYS' OR coalesce(identity_generation = 'ALWAYS', false)
		FROM information_schema.columns
		WHERE table_schema = $1
		  AND table_name = $2
		ORDER BY ordinal_position
	`

	rows, err := a.pool.Query(ctx, query, a.schema, tableName)
	if err != nil {
		return packet.Schema{}, fmt.Errorf("failed to get table schema: %w", err)
	}
	defer rows.Close()

	var fields []packet.Field

	// Получаем Primary Key колонки
	pkColumns, err := a.getPrimaryKeyColumns(ctx, tableName)
	if err != nil {
		return packet.Schema{}, fmt.Errorf("failed to get primary keys: %w", err)
	}

	for rows.Next() {
		var (
			columnName   string
			dataType     string
			charMaxLen   *int
			numPrecision *int
			numScale     *int
			isNullable   string
			columnDef    *string
			readOnly     bool
		)

		if err := rows.Scan(&columnName, &dataType, &charMaxLen, &numPrecision, &numScale, &isNullable, &columnDef, &readOnly); err != nil {
			return packet.Schema{}, fmt.Errorf("failed to scan column info: %w", err)
		}

		// Формируем полный тип для парсинга
		fullType := dataType
		if charMaxLen != nil {
			fullType = fmt.Sprintf("%s(%d)", dataType, *charMaxLen)
		} else if numPrecision != nil && numScale != nil {
			fullType = fmt.Sprintf("%s(%d,%d)", dataType, *numPrecision, *numScale)
		}

		// Проверяем является ли колонка Primary Key
		isPK := false
		for _, pk := range pkColumns {
			if pk == columnName {
				isPK = true
				break
			}
		}

		// Строим Field
		field, err := BuildFieldFromPGColumn(columnName, fullType, isNullable == "YES", isPK, "")
		if err != nil {
			return packet.Schema{}, fmt.Errorf("failed to build field %s: %w", columnName, err)
		}
		// Значения таких колонок сервер ставит сам и чужие отвергает. GENERATED
		// BY DEFAULT и serial к ним не относятся: в них писать можно.
		field.ReadOnly = readOnly

		fields = append(fields, field)
	}

	if err := rows.Err(); err != nil {
		return packet.Schema{}, fmt.Errorf("error iterating columns: %w", err)
	}

	if len(fields) == 0 {
		return packet.Schema{}, fmt.Errorf("table %s.%s not found or has no columns", a.schema, tableName)
	}

	return packet.Schema{Fields: fields}, nil
}

// getPrimaryKeyColumns возвращает список колонок в Primary Key
func (a *Adapter) getPrimaryKeyColumns(ctx context.Context, tableName string) ([]string, error) {
	query := `
		SELECT a.attname
		FROM pg_index i
		JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY(i.indkey)
		WHERE i.indrelid = (quote_ident($1) || '.' || quote_ident($2))::regclass
		  AND i.indisprimary
		ORDER BY array_position(i.indkey, a.attnum)
	`

	rows, err := a.pool.Query(ctx, query, a.schema, tableName)
	if err != nil {
		// Если таблица не найдена, возвращаем пустой список
		return []string{}, nil
	}
	defer rows.Close()

	var pkColumns []string
	for rows.Next() {
		var colName string
		if err := rows.Scan(&colName); err != nil {
			return nil, err
		}
		pkColumns = append(pkColumns, colName)
	}

	return pkColumns, rows.Err()
}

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

// ExportTable экспортирует таблицу в TDTP reference пакеты
// Делегирует в base.ExportHelper для устранения дублирования кода
func (a *Adapter) ExportTable(ctx context.Context, tableName string) ([]*packet.DataPacket, error) {
	return a.exportHelper.ExportTable(ctx, tableName)
}

// ExportTableWithQuery экспортирует таблицу с фильтрацией через TDTQL
// Делегирует в base.ExportHelper для устранения дублирования кода
func (a *Adapter) ExportTableWithQuery(ctx context.Context, tableName string, query *packet.Query, sender, recipient string) ([]*packet.DataPacket, error) {
	return a.exportHelper.ExportTableWithQuery(ctx, tableName, query, sender, recipient)
}

// readRowsWithSQL выполняет SQL запрос и возвращает строки
func (a *Adapter) readRowsWithSQL(ctx context.Context, sql string, schema packet.Schema) ([][]string, error) {
	rows, err := a.pool.Query(ctx, sql, textResultFormats())
	if err != nil {
		return nil, fmt.Errorf("failed to execute SQL: %w", err)
	}
	defer rows.Close()

	return a.collectRows(rows, schema)
}

// collectRows дочитывает открытый запрос через readValues.
func (a *Adapter) collectRows(rows pgx.Rows, schema packet.Schema) ([][]string, error) {
	var dataRows [][]string

	for rows.Next() {
		values, err := readValues(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan row: %w", err)
		}

		rowData := make([]string, len(values))
		for i, val := range values {
			rowData[i] = a.pgCellToTDTP(schema.Fields[i], val)
		}

		dataRows = append(dataRows, rowData)
	}

	return dataRows, rows.Err()
}

// pgCellToTDTP приводит значение, отданное pgx, к каноническому виду TDTP.
//
// Поле уходит в DBValueToString настоящим, а не пустым, как было раньше.
// С пустым полем конвертер не мог отличить DATE от TIMESTAMP и выдавал RFC3339
// на любую дату, а обрезать его до "YYYY-MM-DD" приходилось вторым проходом
// ConvertValueToTDTP — то есть разбирать во время строку, только что из времени
// и собранную. Зная тип, первый проход сразу даёт нужный вид, и второй для
// time.Time становится холостым ходом.
//
// Это тот же приём, которым живёт base.ScanSQLRows у остальных адаптеров;
// PostgreSQL мимо него проходил, потому что читает через pgx, а не database/sql.
//
// Пропуск разрешён по типу ЗНАЧЕНИЯ, а не по типу поля: решение принимается о
// той строке, которую эта функция только что получила от pgValueToString, и
// только для форм, каждая из которых уже канонична.
//
//   - time.Time      — formatTimeForField даёт RFC3339Nano либо "YYYY-MM-DD"
//   - float32/64     — strconv.FormatFloat(v, 'f', -1, N), ровно то же, что
//     печатает FormatValue в конце round-trip
//   - pgtype.Numeric — то же 'f' плюс NullSentinel, "NaN" и "±Infinity",
//     которые ConvertValueToTDTP и так возвращает нетронутыми
//
// Остальному второй проход по-прежнему нужен: TIME приезжает как pgtype.Time, а
// бесконечная дата как pgtype.InfinityModifier, и канонический вид им
// проставляет именно ConvertValueToTDTP.
//
// Проверка идёт по значению, а не по field.Type, потому что тип поля не
// обещает, какую форму отдаст драйвер: NUMERIC, приехавший строкой, обязан
// пройти обычным путём, даже если колонка объявлена DECIMAL.
//
// Единственная ветка pgValueToString, которая ещё смотрит на поле помимо дат, —
// "[]byte длиной 16 при field.Type == \"uuid\"". Она была мертва и остаётся
// мертва: BuildFieldFromPGColumn отображает uuid в TypeText с подтипом "uuid",
// так что field.Type для такой колонки — "TEXT", а не "uuid".
func (a *Adapter) pgCellToTDTP(field packet.Field, val any) string {
	raw := a.converter.DBValueToString(val, field, "postgres")
	switch val.(type) {
	case time.Time, float32, float64, pgtype.Numeric:
		return raw
	}
	return a.convertValueToTDTP(field, raw)
}

// convertValueToTDTP конвертирует значение из БД в TDTP формат
func (a *Adapter) convertValueToTDTP(field packet.Field, value string) string {
	return a.converter.ConvertValueToTDTP(field, value)
}

// ExportTableIncremental экспортирует только измененные записи с момента последней синхронизации
// Реализует интерфейс adapters.Adapter
func (a *Adapter) ExportTableIncremental(ctx context.Context, tableName string, incrementalConfig adapters.IncrementalConfig) ([]*packet.DataPacket, string, error) {
	// Валидация конфигурации
	if err := incrementalConfig.Validate(); err != nil {
		return nil, "", fmt.Errorf("invalid incremental config: %w", err)
	}

	// Получаем схему
	pkgSchema, err := a.GetTableSchema(ctx, tableName)
	if err != nil {
		return nil, "", err
	}

	// Проверяем что tracking field существует в схеме
	trackingFieldExists := false
	var trackingFieldIndex int
	for i, field := range pkgSchema.Fields {
		if field.Name == incrementalConfig.TrackingField {
			trackingFieldExists = true
			trackingFieldIndex = i
			break
		}
	}

	if !trackingFieldExists {
		return nil, "", fmt.Errorf("tracking field '%s' not found in table schema", incrementalConfig.TrackingField)
	}

	// Формируем SQL запрос с WHERE условием для инкрементальной выгрузки
	quotedTable := QuoteIdentifier(tableName)
	if a.schema != "public" {
		quotedTable = QuoteIdentifier(a.schema) + "." + quotedTable
	}

	quotedTrackingField := QuoteIdentifier(incrementalConfig.TrackingField)

	var query string
	if incrementalConfig.InitialValue != "" {
		// Есть checkpoint - загружаем только новые записи
		query = fmt.Sprintf(
			"SELECT * FROM %s WHERE %s > $1 ORDER BY %s %s",
			quotedTable,
			quotedTrackingField,
			quotedTrackingField,
			incrementalConfig.OrderBy,
		)

		// Добавляем LIMIT если указан BatchSize
		if incrementalConfig.BatchSize > 0 {
			query += fmt.Sprintf(" LIMIT %d", incrementalConfig.BatchSize)
		}
	} else {
		// Первая синхронизация - загружаем все записи (или с InitialValue)
		query = fmt.Sprintf(
			"SELECT * FROM %s ORDER BY %s %s",
			quotedTable,
			quotedTrackingField,
			incrementalConfig.OrderBy,
		)

		if incrementalConfig.BatchSize > 0 {
			query += fmt.Sprintf(" LIMIT %d", incrementalConfig.BatchSize)
		}
	}

	// Выполняем запрос
	var rows pgx.Rows
	if incrementalConfig.InitialValue != "" {
		rows, err = a.pool.Query(ctx, query, textResultFormats(), incrementalConfig.InitialValue)
	} else {
		rows, err = a.pool.Query(ctx, query, textResultFormats())
	}
	if err != nil {
		return nil, "", fmt.Errorf("failed to read incremental data: %w", err)
	}
	defer rows.Close()

	// Собираем данные
	var dataRows [][]string
	var lastTrackingValue string

	for rows.Next() {
		values, err := readValues(rows)
		if err != nil {
			return nil, "", fmt.Errorf("failed to scan row: %w", err)
		}

		// Конвертируем значения в строки TDTP формата
		rowData := make([]string, len(values))
		for i, val := range values {
			rowData[i] = a.pgCellToTDTP(pkgSchema.Fields[i], val)

			// Сохраняем последнее значение tracking поля
			if i == trackingFieldIndex {
				lastTrackingValue = rowData[i]
			}
		}

		dataRows = append(dataRows, rowData)
	}

	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("error reading rows: %w", err)
	}

	// Если нет данных, возвращаем пустой результат
	if len(dataRows) == 0 {
		return []*packet.DataPacket{}, incrementalConfig.InitialValue, nil
	}
	pkgSchema, dataRows, err = base.DropReadOnlyFields(base.WithKeptField(ctx, incrementalConfig.TrackingField), tableName, pkgSchema, dataRows)
	if err != nil {
		return nil, "", err
	}

	// Генерируем пакеты
	generator := packet.NewGenerator()
	packets, err := generator.GenerateReference(tableName, pkgSchema, dataRows)
	if err != nil {
		return nil, "", fmt.Errorf("failed to generate packets: %w", err)
	}

	return packets, lastTrackingValue, nil
}

// ========== base.DataReader interface methods ==========

// ReadAllRows implements base.DataReader interface
// Reads all rows from a table using a direct SQL query.
// Note: must NOT call ExportTable (avoids circular call via exportHelper.ExportTable → ReadAllRows).
func (a *Adapter) ReadAllRows(ctx context.Context, tableName string, pkgSchema packet.Schema) ([][]string, error) {
	tableName = tdtql.StripBrackets(tableName)
	quotedTable := QuoteIdentifier(tableName)
	if a.schema != "public" {
		quotedTable = QuoteIdentifier(a.schema) + "." + quotedTable
	}
	sql := fmt.Sprintf("SELECT * FROM %s", quotedTable)

	// Типизированный путь — только здесь. Мы сами построили "SELECT * FROM
	// table" по той же схеме, что вернул GetTableSchema для этой же таблицы,
	// так что порядок и типы колонок гарантированно совпадают с pkgSchema.
	// ReadRowsWithSQL строит запрос вызывающий код (TDTQL, --where,
	// представления), и совпадение там ничем не гарантировано — тот путь
	// остаётся на rows.Values().
	if pgTypedScanSupported(pkgSchema) {
		return a.readAllRowsTyped(ctx, sql, pkgSchema)
	}
	return a.readRowsWithSQL(ctx, sql, pkgSchema)
}

// ReadRowsWithSQL implements base.DataReader interface
// Executes a SQL query and returns rows
func (a *Adapter) ReadRowsWithSQL(ctx context.Context, sqlQuery string, pkgSchema packet.Schema) ([][]string, error) {
	return a.readRowsWithSQL(ctx, sqlQuery, pkgSchema)
}

// GetRowCount implements base.DataReader interface
// Returns the number of rows in a table
func (a *Adapter) GetRowCount(ctx context.Context, tableName string) (int64, error) {
	tableName = tdtql.StripBrackets(tableName)
	quotedTable := QuoteIdentifier(tableName)
	if a.schema != "public" {
		quotedTable = QuoteIdentifier(a.schema) + "." + quotedTable
	}

	countSQL := fmt.Sprintf("SELECT COUNT(*) FROM %s", quotedTable)
	var count int64
	err := a.pool.QueryRow(ctx, countSQL).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to get row count: %w", err)
	}
	return count, nil
}
