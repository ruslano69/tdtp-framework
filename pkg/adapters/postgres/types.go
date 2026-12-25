package postgres

import (
	"fmt"
	"strings"

	"github.com/ruslano69/tdtp-framework/pkg/core/packet"
	"github.com/ruslano69/tdtp-framework/pkg/core/schema"
)

// PostgreSQLToTDTP конвертирует PostgreSQL тип в TDTP тип
func PostgreSQLToTDTP(pgType string) (schema.DataType, string, error) {
	// Нормализуем тип (убираем размеры и модификаторы)
	pgType = strings.ToLower(strings.TrimSpace(pgType))

	// Извлекаем базовый тип
	baseType := extractBaseType(pgType)
	subtype := ""

	switch baseType {
	// Integer types
	case "smallint", "int2":
		return schema.TypeInteger, subtype, nil
	case "integer", "int", "int4":
		return schema.TypeInteger, subtype, nil
	case "bigint", "int8":
		return schema.TypeInteger, subtype, nil
	case "serial", "serial4":
		return schema.TypeInteger, "serial", nil
	case "bigserial", "serial8":
		return schema.TypeInteger, "bigserial", nil

	// Floating point types
	case "real", "float4":
		return schema.TypeReal, subtype, nil
	case "double precision", "float8":
		return schema.TypeReal, subtype, nil

	// Numeric/Decimal
	case "numeric", "decimal":
		return schema.TypeDecimal, subtype, nil

	// Text types
	case "character varying", "varchar":
		return schema.TypeText, subtype, nil
	case "character", "char":
		return schema.TypeText, subtype, nil
	case "text":
		return schema.TypeText, subtype, nil

	// Boolean
	case "boolean", "bool":
		return schema.TypeBoolean, subtype, nil

	// Date/Time types
	case "date":
		return schema.TypeDate, subtype, nil
	case "time", "time without time zone":
		return schema.TypeTimestamp, "time", nil
	case "timestamp", "timestamp without time zone":
		return schema.TypeTimestamp, subtype, nil
	case "timestamp with time zone", "timestamptz":
		return schema.TypeTimestamp, "timestamptz", nil

	// Binary
	case "bytea":
		return schema.TypeBlob, subtype, nil

	// PostgreSQL-specific types (stored as TEXT with subtype)
	case "uuid":
		return schema.TypeText, "uuid", nil
	case "json":
		return schema.TypeText, "json", nil
	case "jsonb":
		return schema.TypeText, "jsonb", nil
	case "inet":
		return schema.TypeText, "inet", nil
	case "cidr":
		return schema.TypeText, "cidr", nil
	case "macaddr":
		return schema.TypeText, "macaddr", nil
	case "xml":
		return schema.TypeText, "xml", nil

	// Array types. information_schema.columns, откуда схему берёт
	// GetTableSchema, сообщает о любом массиве одним словом "ARRAY"; запись
	// с "[]" — это format_type и ручной ввод.
	case "array":
		return schema.TypeText, "array", nil
	default:
		if strings.HasSuffix(baseType, "[]") {
			return schema.TypeText, "array", nil
		}
		// Неизвестный тип - по умолчанию TEXT
		return schema.TypeText, subtype, nil
	}
}

// TDTPToPostgreSQL конвертирует TDTP тип в PostgreSQL CREATE TABLE тип.
// Текстовые поля без специального subtype всегда становятся TEXT — см.
// TDTPToPostgreSQLStrict, если нужно восстановить заявленную длину.
func TDTPToPostgreSQL(field packet.Field) string {
	return TDTPToPostgreSQLStrict(field, false)
}

// TDTPToPostgreSQLStrict — как TDTPToPostgreSQL, но при strict=true
// восстанавливает VARCHAR(field.Length) для TEXT/VARCHAR/CHAR/String без
// специального subtype, вместо безусловного TEXT.
//
// strict=false (по умолчанию, и то же что TDTPToPostgreSQL) — CREATE TABLE
// не может обрезать данные при импорте: 7887de4 сначала восстанавливал
// VARCHAR(N) отсюда и был отменён именно потому, что это резало данные на
// интеграционных тестах ("Данные обрезались при импорте из-за ограничения
// длины"). Регрессия закрыта не тестом, а удалением кода — strict=true
// возвращает то же поведение осознанно, по флагу, а не по умолчанию.
//
// strict=true — колонка получает то же ограничение длины, что было на
// источнике; вставка более длинного значения падает с ошибкой БД сразу,
// а не расширяется молча до TEXT. Точное совпадение длины гарантировано
// только при импорте назад в ту же СУБД, откуда шёл экспорт — единица
// длины (символы/байты) и правила усечения различаются между движками.
func TDTPToPostgreSQLStrict(field packet.Field, strict bool) string {
	tdtpType := schema.DataType(field.Type)
	subtype := field.Subtype

	// Специальные типы через subtype
	switch subtype {
	case "serial":
		return "SERIAL"
	case "bigserial":
		return "BIGSERIAL"
	case "uuid":
		return "UUID"
	case "json":
		return "JSON"
	case "jsonb":
		return "JSONB"
	case "inet":
		return "INET"
	case "cidr":
		return "CIDR"
	case "macaddr":
		return "MACADDR"
	case "xml":
		return "XML"
	case "array":
		return "TEXT[]" // Упрощенно, можно расширить
	case "timestamptz":
		return "TIMESTAMP WITH TIME ZONE"
	case "time":
		return "TIME"
	}

	// Стандартные типы
	switch tdtpType {
	case schema.TypeInteger, schema.TypeInt:
		// По умолчанию INTEGER, но можно уточнить
		if field.Precision > 0 {
			if field.Precision <= 32767 {
				return "SMALLINT"
			} else if field.Precision <= 2147483647 {
				return "INTEGER"
			}
			return "BIGINT"
		}
		return "INTEGER"

	case schema.TypeReal, schema.TypeFloat, schema.TypeDouble:
		return "DOUBLE PRECISION"

	case schema.TypeDecimal:
		if packet.BigintDecimal(field) {
			return "BIGINT" // integer DECIMAL hinted "bigint" (Oracle NUMBER(19,0))
		}
		if field.Precision <= 0 {
			// Unconstrained — the source said nothing about digits, so
			// inventing (18,2) would refuse or round values it never limited.
			return "NUMERIC"
		}
		// Scale 0 is a scale: DECIMAL(19,0) is an integer column, not (19,2).
		return fmt.Sprintf("NUMERIC(%d,%d)", field.Precision, field.Scale)

	case schema.TypeText, schema.TypeVarchar, schema.TypeChar, schema.TypeString:
		if strict && field.Length > 0 {
			return fmt.Sprintf("VARCHAR(%d)", field.Length)
		}
		// Force TEXT to avoid truncation issues during import (default; see doc comment above)
		return "TEXT"

	case schema.TypeBoolean, schema.TypeBool:
		return "BOOLEAN"

	case schema.TypeDate:
		return "DATE"

	case schema.TypeDatetime, schema.TypeTimestamp:
		return "TIMESTAMP"

	case schema.TypeBlob:
		return "BYTEA"

	default:
		return "TEXT"
	}
}

// extractBaseType извлекает базовый тип из PostgreSQL типа
func extractBaseType(pgType string) string {
	// Убираем скобки и все что после них
	if idx := strings.Index(pgType, "("); idx != -1 {
		pgType = pgType[:idx]
	}
	return strings.TrimSpace(pgType)
}

// ParsePostgreSQLType парсит PostgreSQL тип и извлекает параметры
func ParsePostgreSQLType(pgType string) (baseType string, length, precision, scale int) {
	pgType = strings.ToLower(strings.TrimSpace(pgType))

	baseType = extractBaseType(pgType)

	// Извлекаем параметры из скобок
	if idx := strings.Index(pgType, "("); idx != -1 {
		params := strings.TrimSuffix(pgType[idx+1:], ")")

		// Проверяем наличие запятой (для NUMERIC/DECIMAL)
		if strings.Contains(params, ",") {
			_, _ = fmt.Sscanf(params, "%d,%d", &precision, &scale)
		} else {
			// Для VARCHAR/CHAR - это length
			_, _ = fmt.Sscanf(params, "%d", &length)
		}
	}

	return
}

// BuildFieldFromPGColumn создает TDTP Field из информации о столбце PostgreSQL
func BuildFieldFromPGColumn(name, dataType string, isNullable, isPK bool, defaultValue string) (packet.Field, error) {
	tdtpType, subtype, err := PostgreSQLToTDTP(dataType)
	if err != nil {
		return packet.Field{}, err
	}

	baseType, length, precision, scale := ParsePostgreSQLType(dataType)

	field := packet.Field{
		Name:    name,
		Type:    string(tdtpType),
		Key:     isPK,
		Subtype: subtype,
	}

	// Устанавливаем параметры в зависимости от типа
	switch baseType {
	case "character varying", "varchar", "character", "char":
		if length > 0 {
			field.Length = length
		}
	case "numeric", "decimal":
		// Bare numeric reads as precision 0 — unconstrained — and stays so:
		// (18,2) would make the packet refuse 0.001 and 10^20 the column holds.
		field.Precision = precision
		field.Scale = scale
	case "timestamp with time zone", "timestamptz":
		field.Timezone = "UTC"
	}

	// Для TEXT типов с subtype устанавливаем length=-1 (неограниченный)
	if field.Type == "TEXT" && field.Subtype != "" {
		field.Length = -1
	}

	return field, nil
}

// IsPostgreSQLReservedWord проверяет является ли слово зарезервированным в PostgreSQL
func IsPostgreSQLReservedWord(word string) bool {
	reserved := map[string]bool{
		"user": true, "order": true, "table": true, "select": true,
		"insert": true, "update": true, "delete": true, "where": true,
		"from": true, "join": true, "group": true, "having": true,
	}
	return reserved[strings.ToLower(word)]
}

// QuoteIdentifier всегда заключает идентификатор в двойные кавычки,
// дублируя внутренние кавычки по правилам PostgreSQL/SQLite (RFC-совместимо).
// Условное квотирование было уязвимо: нижнерегистровый незарезервированный
// идентификатор возвращался без кавычек, допуская SQL-инъекцию через TableName.
func QuoteIdentifier(identifier string) string {
	escaped := strings.ReplaceAll(identifier, `"`, `""`)
	return `"` + escaped + `"` //nolint:gocritic // SQL identifier quoting, not Go string quoting
}
