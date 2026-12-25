package base

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/ruslano69/tdtp-framework/pkg/adapters"
	"github.com/ruslano69/tdtp-framework/pkg/core/packet"
	"github.com/ruslano69/tdtp-framework/pkg/core/tdtql"
)

// SchemaReader предоставляет методы для чтения схемы таблицы
type SchemaReader interface {
	GetTableSchema(ctx context.Context, tableName string) (packet.Schema, error)
}

// DataReader предоставляет методы для чтения данных из таблицы
type DataReader interface {
	// ReadAllRows читает все строки из таблицы
	ReadAllRows(ctx context.Context, tableName string, schema packet.Schema) ([][]string, error)

	// ReadRowsWithSQL выполняет SQL запрос и возвращает строки
	ReadRowsWithSQL(ctx context.Context, sql string, schema packet.Schema) ([][]string, error)

	// GetRowCount возвращает количество строк в таблице
	GetRowCount(ctx context.Context, tableName string) (int64, error)
}

// ValueConverter предоставляет методы для конвертации значений
type ValueConverter interface {
	// ConvertValueToTDTP конвертирует значение из БД в TDTP формат
	ConvertValueToTDTP(field packet.Field, value string) string
}

// SQLAdapter предоставляет методы для адаптации SQL под конкретную СУБД
type SQLAdapter interface {
	// AdaptSQL адаптирует стандартный SQL под синтаксис СУБД
	AdaptSQL(standardSQL string, tableName string, schema packet.Schema, query *packet.Query) string
}

// FieldNameRenderer is optional on an SQLAdapter: it renders field
// references for the pushdown query instead of the generator's ANSI
// default (simple names bare). Oracle needs it — a bare `name` is folded to
// NAME, so a column created as "name" (every table the adapter imports from
// another engine) failed with ORA-00904 and every filtered export fell back
// to reading the whole table into memory.
type FieldNameRenderer interface {
	FieldNameRenderer(schema packet.Schema) func(name string) string
}

// ValueRenderer is optional on an SQLAdapter: it renders comparison values
// with knowledge of the column type (tdtql.SQLGenerator.Value). Oracle uses
// it for ANSI DATE/TIMESTAMP literals, which do not depend on the session's
// NLS settings the way a plain '1995-01-01' does.
type ValueRenderer interface {
	ValueRenderer(schema packet.Schema) func(field, value string) (string, bool)
}

// RowPostProcessor — опциональный интерфейс для постобработки строк после чтения.
// Адаптеры реализуют его когда нужна специфичная фильтрация столбцов
// (read-only поля убирает сам ExportHelper, для них интерфейс не нужен).
// ExportHelper проверяет DataReader на реализацию этого интерфейса
// и вызывает PostProcessRows перед сборкой пакетов.
type RowPostProcessor interface {
	PostProcessRows(ctx context.Context, schema packet.Schema, rows [][]string) (packet.Schema, [][]string)
}

// ExportHelper содержит общую логику экспорта для всех адаптеров
// Устраняет дублирование кода между SQLite, PostgreSQL, MS SQL Server, MySQL
type ExportHelper struct {
	schemaReader      SchemaReader
	dataReader        DataReader
	valueConverter    ValueConverter
	sqlAdapter        SQLAdapter
	maxMessageSize    int   // 0 = use generator default
	skipSpecialValues bool  // --fast: skip DetectAndApply
	maxFallbackRows   int64 // 0 = unlimited; > 0 = abort fallback path if table has more rows
	columnar          bool  // --columnar: Data.Layout="columns"
}

// NewExportHelper создает новый ExportHelper
func NewExportHelper(
	schemaReader SchemaReader,
	dataReader DataReader,
	valueConverter ValueConverter,
	sqlAdapter SQLAdapter,
) *ExportHelper {
	return &ExportHelper{
		schemaReader:   schemaReader,
		dataReader:     dataReader,
		valueConverter: valueConverter,
		sqlAdapter:     sqlAdapter,
	}
}

// SetMaxMessageSize задаёт максимальный размер одного TDTP пакета в байтах.
// Используется адаптерами для передачи настройки --packet-size из CLI.
func (h *ExportHelper) SetMaxMessageSize(size int) {
	h.maxMessageSize = size
}

// SetSkipSpecialValues включает режим --fast: DetectAndApply пропускается.
// NULL/NaN/Inf не получат canonical markers. Применять только для источников
// без спецзначений или когда скорость важнее полноты метаданных.
func (h *ExportHelper) SetSkipSpecialValues(skip bool) {
	h.skipSpecialValues = skip
}

// SetColumnarLayout включает колоночную раскладку Data (--columnar).
//
// Выключено по умолчанию: атрибут layout меняет смысл <R>, и читатель, ничего
// о нём не знающий, разберёт пакет неверно и молча. Включать только когда
// известно, что принимающая сторона умеет разворачивать.
func (h *ExportHelper) SetColumnarLayout(on bool) {
	h.columnar = on
}

// SetMaxFallbackRows задаёт лимит строк для in-memory fallback при провале SQL pushdown.
// При 0 — без лимита (текущее поведение). При > 0 — если таблица больше лимита,
// возвращается ошибка вместо чтения всей таблицы в RAM. Защищает прод-БД от 17 GB сканов.
func (h *ExportHelper) SetMaxFallbackRows(n int64) {
	h.maxFallbackRows = n
}

// newGenerator возвращает генератор с учётом всех настроек ExportHelper.
func (h *ExportHelper) newGenerator() *packet.Generator {
	g := packet.NewGenerator()
	if h.maxMessageSize > 0 {
		g.SetMaxMessageSize(h.maxMessageSize)
	}
	if h.skipSpecialValues {
		g.SetSkipSpecialValues(true)
	}
	if h.columnar {
		g.SetColumnarLayout(true)
	}
	return g
}

// postProcess применяет фильтр адаптера, если он есть, и убирает read-only поля.
func (h *ExportHelper) postProcess(ctx context.Context, tableName string, schema packet.Schema, rows [][]string) (packet.Schema, [][]string, error) {
	if pp, ok := h.dataReader.(RowPostProcessor); ok {
		schema, rows = pp.PostProcessRows(ctx, schema, rows)
	}
	return DropReadOnlyFields(ctx, tableName, schema, rows)
}

// ExportTable экспортирует всю таблицу в TDTP reference пакеты
// Общая реализация для всех адаптеров
func (h *ExportHelper) ExportTable(ctx context.Context, tableName string) ([]*packet.DataPacket, error) {
	// 1. Получаем схему
	schema, err := h.schemaReader.GetTableSchema(ctx, tableName)
	if err != nil {
		return nil, err
	}

	// 2. Читаем все данные
	rows, err := h.dataReader.ReadAllRows(ctx, tableName, schema)
	if err != nil {
		return nil, err
	}

	// 3. Постобработка: фильтр адаптера (если есть) и read-only поля
	schema, rows, err = h.postProcess(ctx, tableName, schema, rows)
	if err != nil {
		return nil, err
	}

	// 4. Генерируем reference пакеты
	generator := h.newGenerator()
	return generator.GenerateReference(tableName, schema, rows)
}

// ExportTableWithQuery экспортирует таблицу с фильтрацией через TDTQL
// Общая реализация с SQL оптимизацией для всех адаптеров
func (h *ExportHelper) ExportTableWithQuery(
	ctx context.Context,
	tableName string,
	query *packet.Query,
	sender, recipient string,
) ([]*packet.DataPacket, error) {
	// query == nil означает полный экспорт без фильтрации — делегируем в ExportTable
	if query == nil {
		return h.ExportTable(ctx, tableName)
	}

	// 1. Получаем полную схему таблицы
	fullSchema, err := h.schemaReader.GetTableSchema(ctx, tableName)
	if err != nil {
		return nil, err
	}

	// 2. Если задана проекция колонок — валидируем и строим filtered schema
	pkgSchema := fullSchema
	var fieldIndices []int // позиции выбранных полей в полной схеме (для fallback)
	if len(query.Fields) > 0 {
		pkgSchema, fieldIndices, err = filterSchemaByFields(fullSchema, query.Fields)
		if err != nil {
			return nil, err
		}
	}

	// 3. Валидация полей запроса (фильтры и ORDER BY) до чтения данных
	executor := tdtql.NewExecutor()
	if err := executor.ValidateQuery(query, fullSchema); err != nil {
		return nil, err
	}
	// Нормализация имён полей к каноническим из схемы (критично для PostgreSQL quoted identifiers)
	executor.NormalizeQueryFields(query, fullSchema)

	// 3a. Tail-режим без ORDER BY: --limit -N обещает «последние N, как tail -n».
	//
	// SQL-генератор умеет это только когда порядок задан: при пустом ORDER BY он
	// сваливался в обычный LIMIT N с комментарием «order is undefined; still
	// honor the row count» — и возвращал ПЕРВЫЕ N. Количество строк совпадало с
	// запрошенным, поэтому ошибка не была видна ни в выводе, ни в тестах,
	// которые считали строки, а не смотрели какие.
	//
	// В памяти тот же ключ отрабатывает правильно (executor берёт хвост среза),
	// так что один и тот же флаг означал разное в зависимости от того, читаем мы
	// таблицу или файл.
	//
	// Ключ подставляется здесь, а не в генераторе, по двум причинам: только тут
	// есть схема, и подстановка чинит сразу все адаптеры. У SQLite, Access и
	// PostgreSQL с public-схемой SQLAdapter вообще nil, поэтому починка в
	// AdaptSQL (как сделано у MSSQL) до них бы не дошла.
	//
	// Ключ обязан быть в проекции: наружный запрос сортирует уже подзапрос
	// (AS _tail), у которого есть только выбранные колонки.
	// 3b. Страничный обход без ORDER BY. Не подставляем ключ молча — в отличие
	// от tail-режима, здесь запрос СИНТАКСИЧЕСКИ полон и вернёт ровно столько
	// строк, сколько просили. Неверен только их выбор: без явного порядка
	// «строки с 101-й по 200-ю» не определены, и страницы могут перекрыться
	// или пропустить записи между вызовами. Про это стоит сказать вслух.
	if query.Offset > 0 && query.OrderBy == nil {
		log.Printf("NOTICE: --offset %d without --order-by: the order of rows is not defined, "+
			"so pages may overlap or skip rows between calls", query.Offset)
	}

	if query.Limit < 0 && query.OrderBy == nil {
		key := ""
		if len(query.Fields) > 0 {
			key = query.Fields[0]
		} else {
			key = firstWritableFieldName(fullSchema)
		}
		if key != "" {
			query.OrderBy = &packet.OrderBy{Field: key, Direction: "ASC"}
			log.Printf("NOTICE: --limit %d (tail) has no --order-by; ordering by %q to define \"last\". "+
				"Specify --order-by to choose the key yourself", query.Limit, key)
		}
	}

	// 4. Пробуем транслировать TDTQL → SQL для оптимизации (pushdown filtering)
	sqlGenerator := tdtql.NewSQLGenerator()
	if r, ok := h.sqlAdapter.(FieldNameRenderer); ok {
		sqlGenerator.FieldName = r.FieldNameRenderer(fullSchema)
	}
	if r, ok := h.sqlAdapter.(ValueRenderer); ok {
		sqlGenerator.Value = r.ValueRenderer(fullSchema)
	}
	if sqlGenerator.CanTranslateToSQL(query) {
		// Оптимизированный путь: фильтрация на уровне SQL
		standardSQL, err := sqlGenerator.GenerateSQL(tableName, query)
		if err == nil {
			// Адаптируем SQL под конкретную СУБД (если нужно)
			adaptedSQL := standardSQL
			if h.sqlAdapter != nil {
				adaptedSQL = h.sqlAdapter.AdaptSQL(standardSQL, tableName, fullSchema, query)
			}

			// Выполняем SQL запрос с filtered schema (количество колонок совпадает)
			rows, err := h.dataReader.ReadRowsWithSQL(ctx, adaptedSQL, pkgSchema)
			if err == nil {
				// Постобработка: фильтрация read-only полей и т.п.
				pkgSchema, rows, err = h.postProcess(ctx, tableName, pkgSchema, rows)
				if err != nil {
					return nil, err
				}

				queryContext := h.createQueryContextForSQL(ctx, query, rows, tableName)

				generator := h.newGenerator()
				return generator.GenerateResponse(
					tableName,
					packet.InReplyToDirectExport,
					pkgSchema,
					rows,
					queryContext,
					sender,
					recipient,
				)
			}
			log.Printf("WARNING: SQL pushdown failed for table %q: %v\nSQL: %s\n— falling back to full table scan (may use significant memory)", tableName, err, adaptedSQL)
		}
	}

	// Safety-net: проверяем размер таблицы до in-memory сканирования.
	// Защищает прод-БД от обвала при WHERE/проекции которые не транслировались в SQL.
	if h.maxFallbackRows > 0 {
		if count, cntErr := h.dataReader.GetRowCount(ctx, tableName); cntErr == nil && count > h.maxFallbackRows {
			return nil, fmt.Errorf("fallback aborted: table %q has %d rows (limit %d). "+
				"SQL pushdown failed — fix the query or raise --fallback-row-limit (0 = unlimited)",
				tableName, count, h.maxFallbackRows)
		}
	}

	// Fallback путь: in-memory фильтрация (для сложных запросов или если SQL не удался)
	allRows, err := h.dataReader.ReadAllRows(ctx, tableName, fullSchema)
	if err != nil {
		return nil, err
	}

	// Применяем TDTQL фильтрацию в памяти (по полной схеме)
	result, err := executor.Execute(query, allRows, fullSchema)
	if err != nil {
		return nil, fmt.Errorf("failed to execute query: %w", err)
	}

	// Применяем проекцию колонок если задана (после фильтрации)
	filteredRows := result.FilteredRows
	filteredSchema := fullSchema
	if len(fieldIndices) > 0 {
		filteredRows = projectRows(filteredRows, fieldIndices)
		filteredSchema = pkgSchema
	}

	// Постобработка: фильтрация read-only полей и т.п.
	filteredSchema, filteredRows, err = h.postProcess(ctx, tableName, filteredSchema, filteredRows)
	if err != nil {
		return nil, err
	}

	// Генерируем Response пакеты с QueryContext
	generator := h.newGenerator()
	return generator.GenerateResponse(
		tableName,
		packet.InReplyToDirectExport,
		filteredSchema,
		filteredRows,
		result.QueryContext,
		sender,
		recipient,
	)
}

// FilterSchemaByFields возвращает схему только с запрошенными полями и их индексы
// в исходной полной схеме. Возвращает ошибку если поле не найдено.
// Экспортируется для использования в адаптерах (например, mssql).
func FilterSchemaByFields(full packet.Schema, fields []string) (packet.Schema, []int, error) {
	return filterSchemaByFields(full, fields)
}

// filterSchemaByFields возвращает схему только с запрошенными полями и их индексы
// в исходной полной схеме. Возвращает ошибку если поле не найдено.
func filterSchemaByFields(full packet.Schema, fields []string) (packet.Schema, []int, error) {
	nameToIdx := make(map[string]int, len(full.Fields))
	for i, f := range full.Fields {
		nameToIdx[strings.ToLower(f.Name)] = i
	}

	var filtered packet.Schema
	indices := make([]int, 0, len(fields))
	for _, name := range fields {
		idx, ok := nameToIdx[strings.ToLower(name)]
		if !ok {
			return packet.Schema{}, nil, fmt.Errorf("field '%s' not found in schema", name)
		}
		filtered.Fields = append(filtered.Fields, full.Fields[idx])
		indices = append(indices, idx)
	}
	return filtered, indices, nil
}

// ProjectRows возвращает только колонки по указанным индексам из каждой строки.
// Экспортируется для использования в адаптерах (например, mssql).
func ProjectRows(rows [][]string, indices []int) [][]string {
	return projectRows(rows, indices)
}

// projectRows возвращает только колонки по указанным индексам из каждой строки.
func projectRows(rows [][]string, indices []int) [][]string {
	result := make([][]string, len(rows))
	for i, row := range rows {
		projected := make([]string, len(indices))
		for j, idx := range indices {
			if idx < len(row) {
				projected[j] = row[idx]
			}
		}
		result[i] = projected
	}
	return result
}

// ExportTableIncremental экспортирует только измененные записи с момента последней синхронизации
// Общая реализация для адаптеров поддерживающих инкрементальную синхронизацию
func (h *ExportHelper) ExportTableIncremental(
	ctx context.Context,
	tableName string,
	incrementalConfig adapters.IncrementalConfig,
	buildIncrementalSQL func(tableName string, config adapters.IncrementalConfig) (string, []any),
	executeIncrementalQuery func(ctx context.Context, sql string, args []any, schema packet.Schema) ([][]string, string, error),
) ([]*packet.DataPacket, string, error) {
	// Валидация конфигурации
	if err := incrementalConfig.Validate(); err != nil {
		return nil, "", fmt.Errorf("invalid incremental config: %w", err)
	}

	// Получаем схему
	pkgSchema, err := h.schemaReader.GetTableSchema(ctx, tableName)
	if err != nil {
		return nil, "", err
	}

	// Проверяем что tracking field существует в схеме
	trackingFieldExists := false
	for _, field := range pkgSchema.Fields {
		if field.Name == incrementalConfig.TrackingField {
			trackingFieldExists = true
			break
		}
	}

	if !trackingFieldExists {
		return nil, "", fmt.Errorf("tracking field '%s' not found in table schema", incrementalConfig.TrackingField)
	}

	// Построение SQL запроса (делегируем адаптеру, т.к. синтаксис разный)
	sql, args := buildIncrementalSQL(tableName, incrementalConfig)

	// Выполнение запроса (делегируем адаптеру для специфичной обработки типов)
	rows, lastTrackingValue, err := executeIncrementalQuery(ctx, sql, args, pkgSchema)
	if err != nil {
		return nil, "", fmt.Errorf("failed to read incremental data: %w", err)
	}

	// Если нет данных, возвращаем пустой результат
	if len(rows) == 0 {
		return []*packet.DataPacket{}, incrementalConfig.InitialValue, nil
	}
	pkgSchema, rows, err = DropReadOnlyFields(WithKeptField(ctx, incrementalConfig.TrackingField), tableName, pkgSchema, rows)
	if err != nil {
		return nil, "", err
	}

	// Генерируем пакеты
	generator := h.newGenerator()
	packets, err := generator.GenerateReference(tableName, pkgSchema, rows)
	if err != nil {
		return nil, "", fmt.Errorf("failed to generate packets: %w", err)
	}

	return packets, lastTrackingValue, nil
}

// createQueryContextForSQL создает QueryContext для SQL-based export
// Общая реализация для всех адаптеров
func (h *ExportHelper) createQueryContextForSQL(
	ctx context.Context,
	query *packet.Query,
	rows [][]string,
	tableName string,
) *packet.QueryContext {
	recordsReturned := len(rows)
	moreDataAvailable := false
	nextOffset := 0
	var totalCount int64

	// GetRowCount нужен только для пагинации (Limit > 0) — без него это лишний round-trip к БД.
	if query != nil && query.Limit > 0 {
		if count, err := h.dataReader.GetRowCount(ctx, tableName); err == nil {
			totalCount = count
		}
		// Проверяем есть ли еще данные: offset + returned < total
		currentPosition := query.Offset + recordsReturned
		if currentPosition < int(totalCount) {
			moreDataAvailable = true
			nextOffset = query.Offset + recordsReturned
		}
	}

	return &packet.QueryContext{
		OriginalQuery: *query,
		ExecutionResults: packet.ExecutionResults{
			TotalRecordsInTable: int(totalCount),
			RecordsAfterFilters: recordsReturned,
			RecordsReturned:     recordsReturned,
			MoreDataAvailable:   moreDataAvailable,
			NextOffset:          nextOffset,
		},
	}
}
