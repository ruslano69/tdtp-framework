# TDTP Framework - Developer Guide

**Developer guide** for the TDTP (Table Data Transfer Protocol) framework.

**Version:** 1.4
**Repository:** https://github.com/ruslano69/tdtp-framework

---

## Do not reinvent what is already here

**Read this before writing new code.**

This is a mature codebase with an architecture already in place. Most of the problems are solved:

1. **Type conversion** → `pkg/core/schema.Converter`
2. **Data validation** → `pkg/core/schema.Validator`
3. **XML parsing** → `pkg/core/packet.Parser`
4. **SQL generation** → `pkg/core/tdtql.SQLGenerator`
5. **Database access** → `pkg/adapters.Adapter`
6. **XLSX in and out** → `pkg/xlsx.Converter`
7. **In-memory workspace** → `pkg/etl.Workspace`
8. **Data processing** → `pkg/processors`
9. **Encryption** → `pkg/processors.FileEncryptor` with `pkg/mercury.Client`
10. **AES-256-GCM** → `pkg/crypto.Encrypt`/`Decrypt`

**Do not write your own:**
- Type mappers — use `schema.Converter`
- XML parsers — use `packet.Parser`
- SQL builders — use `tdtql.SQLGenerator`
- Database connectors — use `adapters.New()`
- Excel converters — use `xlsx.ToXLSX` and `xlsx.FromXLSX`

---

## Contents

1. [Do not reinvent what is already here](#do-not-reinvent-what-is-already-here)
2. [Architecture](#architecture)
3. [Setting up a test environment](#setting-up-a-test-environment)
4. [Core Modules](#core-modules)
   - [Packet Module](#packet-module)
   - [Schema Module](#schema-module)
   - [TDTQL Module](#tdtql-module)
5. [ETL Pipeline](#etl-pipeline)
   - [Workspace Module](#workspace-module)
   - [Pipeline Processing](#pipeline-processing)
   - [XLSX Adapter](#xlsx-adapter)
6. [Database Adapters](#database-adapters)
   - [Universal Interface](#universal-interface)
   - [SQLite Adapter](#sqlite-adapter)
   - [PostgreSQL Adapter](#postgresql-adapter)
   - [MS SQL Server Adapter](#mssql-adapter)
   - [MySQL Adapter](#mysql-adapter)
7. [Message Brokers](#message-brokers)
8. [Production Features](#production-features-v12)
9. [Security: Encryption (v1.3)](#security-encryption-v13)
10. [Writing a new adapter](#writing-a-new-adapter)
11. [Common mistakes and antipatterns](#common-mistakes-and-antipatterns)
12. [Architectural principles](#architectural-principles)
13. [Best Practices](#best-practices)
14. [Testing](#testing)

---

## Architecture

### Overall layout

```
tdtp-framework/
├── pkg/
│   ├── core/              # Protocol core
│   │   ├── packet/        # TDTP XML parser and generator
│   │   ├── schema/        # Data type validation
│   │   └── tdtql/         # Query language translator
│   │
│   ├── adapters/          # Database adapters
│   │   ├── adapter.go     # The common interface
│   │   ├── sqlite/        # SQLite
│   │   ├── postgres/      # PostgreSQL
│   │   ├── mssql/         # MS SQL Server
│   │   └── mysql/         # MySQL
│   │
│   ├── brokers/           # Message brokers
│   │   ├── rabbitmq.go    # RabbitMQ
│   │   ├── msmq.go        # MSMQ (Windows)
│   │   └── kafka.go       # Apache Kafka
│   │
│   ├── xlsx/              # XLSX Converter 🆕 v1.2
│   ├── audit/             # Audit Logger 🆕 v1.2
│   ├── resilience/        # Circuit Breaker 🆕 v1.2
│   ├── retry/             # Retry mechanism 🆕 v1.2
│   ├── sync/              # Incremental Sync 🆕 v1.1
│   ├── processors/        # Data Processors 🆕 v1.2
│   ├── mercury/           # xZMercury HTTP client (UUID-binding) 🆕 v1.3
│   └── crypto/            # AES-256-GCM encrypt/decrypt 🆕 v1.3
│
├── cmd/
│   ├── tdtpcli/           # The CLI
│   └── xzmercury-mock/    # Mock xZMercury HTTP server (dev/testing) 🆕 v1.3
│
├── docs/                  # Documentation
├── examples/              # Examples
└── tests/                 # Integration tests
```

### The layers

**Layer 1: Protocol Core**
- `packet` — TDTP XML serialisation and parsing
- `schema` — typing and validation
- `tdtql` — the query language

**Layer 2: Data Access**
- `adapters` — two-way integration with databases
- Import strategies: REPLACE, IGNORE, FAIL, COPY
- TDTQL to SQL pushdown

**Layer 3: Transport**
- `brokers` — asynchronous exchange through queues
- RabbitMQ, MSMQ, Kafka

**Layer 4: Production Features**
- `resilience` - Circuit Breaker
- `retry` - Retry with backoff
- `audit` - Audit logging
- `processors` - Data masking/validation/encryption
- `sync` - Incremental synchronization

**Layer 5: Security (v1.3)**
- `mercury` - xZMercury HTTP client, UUID-binding, HMAC verification
- `crypto` - AES-256-GCM encryption with binary header
- `cmd/xzmercury-mock` — a standalone mock server for end-to-end tests

**Layer 6: Applications**
- `tdtpcli` — the CLI
- Custom applications

---

## Setting up a test environment

### Requirements

- **Go** 1.21 or later; 1.22+ recommended
- **Docker**, optional, for databases and brokers
- **Make**, optional

### Step 1: clone and install dependencies

```bash
# Clone
git clone https://github.com/ruslano69/tdtp-framework.git
cd tdtp-framework

# Dependencies
go mod tidy
go mod download

# Check it builds
go build ./...
```

### Step 2: start the test databases in Docker

**PostgreSQL:**
```bash
docker run -d \
  --name tdtp-postgres \
  -e POSTGRES_USER=tdtp_user \
  -e POSTGRES_PASSWORD=tdtp_pass \
  -e POSTGRES_DB=tdtp_test \
  -p 5432:5432 \
  postgres:15-alpine

# Check
docker exec tdtp-postgres psql -U tdtp_user -d tdtp_test -c '\dt'
```

**MS SQL Server:**
```bash
docker run -d \
  --name tdtp-mssql \
  -e ACCEPT_EULA=Y \
  -e SA_PASSWORD=MyStr0ng@Passw0rd \
  -p 1433:1433 \
  mcr.microsoft.com/mssql/server:2022-latest

# Check
docker exec tdtp-mssql /opt/mssql-tools/bin/sqlcmd \
  -S localhost -U sa -P 'MyStr0ng@Passw0rd' \
  -Q "SELECT @@VERSION"
```

**MySQL:**
```bash
docker run -d \
  --name tdtp-mysql \
  -e MYSQL_ROOT_PASSWORD=root_pass \
  -e MYSQL_DATABASE=tdtp_test \
  -e MYSQL_USER=tdtp_user \
  -e MYSQL_PASSWORD=tdtp_pass \
  -p 3306:3306 \
  mysql:8.0

# Check
docker exec tdtp-mysql mysql -u tdtp_user -ptdtp_pass -e "SHOW DATABASES;"
```

### Step 3: start RabbitMQ

```bash
docker run -d \
  --name tdtp-rabbitmq \
  -p 5672:5672 \
  -p 15672:15672 \
  rabbitmq:3-management

# Web UI: http://localhost:15672 (guest/guest)
```

### Step 4: generate test data

```bash
# SQLite test database
go run scripts/generate_sqlite_testdb.go

# Check
sqlite3 test_database.db ".tables"
sqlite3 test_database.db "SELECT COUNT(*) FROM CustTable;"
```

### Step 5: run the unit tests

```bash
# Everything
go test ./... -v

# Core modules only
go test ./pkg/core/... -v

# With coverage
go test ./pkg/core/packet -cover
go test ./pkg/core/schema -cover
go test ./pkg/core/tdtql -cover

# Integration tests — these need Docker
go test ./tests/integration/... -v
```

### Step 6: build the CLI

```bash
# Build
go build -o tdtpcli ./cmd/tdtpcli

# Check
./tdtpcli --help
./tdtpcli --create-config-sqlite
./tdtpcli -config config.sqlite.yaml --list
```

### Environment variables for the tests

Create a `.env` file:

```bash
# PostgreSQL
POSTGRES_HOST=localhost
POSTGRES_PORT=5432
POSTGRES_USER=tdtp_user
POSTGRES_PASSWORD=tdtp_pass
POSTGRES_DB=tdtp_test

# MS SQL
MSSQL_HOST=localhost
MSSQL_PORT=1433
MSSQL_USER=sa
MSSQL_PASSWORD=MyStr0ng@Passw0rd
MSSQL_DB=master

# MySQL
MYSQL_HOST=localhost
MYSQL_PORT=3306
MYSQL_USER=tdtp_user
MYSQL_PASSWORD=tdtp_pass
MYSQL_DB=tdtp_test

# RabbitMQ
RABBITMQ_HOST=localhost
RABBITMQ_PORT=5672
RABBITMQ_USER=guest
RABBITMQ_PASSWORD=guest
```

---

## Core Modules

### Packet Module

**Location:** `pkg/core/packet/`

**Purpose:** parsing and generating TDTP XML packets.

#### The main types

```go
// DataPacket is the top-level TDTP container
type DataPacket struct {
    Protocol     string        // "TDTP"
    Version      string        // "1.0"
    Header       Header        // header
    Schema       Schema        // data schema
    Data         Data          // the rows
    Query        *Query        // query, optional
    QueryContext *QueryContext // execution context, optional
    Alarm        *Alarm        // alarm, optional
}

// Header is the packet header
type Header struct {
    Type           string    // reference | delta | request | response | alarm
    TableName      string    // table name
    MessageID      string    // message UUID
    PartNumber     int       // part number
    TotalParts     int       // total parts
    RecordsInPart  int       // rows in this part
    Timestamp      time.Time // creation time
    Sender         string    // sending system
    Recipient      string    // receiving system
    InReplyTo      string    // request ID, for a response
}
```

#### API Parser

```go
import "github.com/ruslano69/tdtp-framework/pkg/core/packet"

// Create a parser
parser := packet.NewParser()

// Parse from a file
pkt, err := parser.ParseFile("data.tdtp.xml")
if err != nil {
    log.Fatal(err)
}

// Parse from []byte
xmlData := []byte(`<DataPacket>...</DataPacket>`)
pkt, err = parser.ParseBytes(xmlData)

// Parse from an io.Reader
file, _ := os.Open("data.tdtp.xml")
pkt, err = parser.Parse(file)

// Extract a row's values
for _, row := range pkt.Data.Rows {
    values := parser.GetRowValues(row)
    fmt.Println(values) // []string{"1", "John", "john@example.com"}
}
```

#### API Generator

```go
import "github.com/ruslano69/tdtp-framework/pkg/core/packet"

// Create a generator
generator := packet.NewGenerator()

// Set the maximum packet size, optional
generator.SetMaxMessageSize(3800000) // 3.8MB

// Generate a reference packet - a full table
schema := packet.Schema{
    Fields: []packet.Field{
        {Name: "id", Type: "INTEGER", Key: true},
        {Name: "username", Type: "TEXT", Length: 100},
        {Name: "email", Type: "TEXT", Length: 255},
    },
}

rows := [][]string{
    {"1", "john_doe", "john@example.com"},
    {"2", "jane_smith", "jane@example.com"},
}

packets, err := generator.GenerateReference("users", schema, rows)
if err != nil {
    log.Fatal(err)
}

// Write to a file
err = generator.WriteToFile(packets[0], "users.tdtp.xml")

// Or to an XML string
xmlData, err := generator.ToXML(packets[0], true) // true = indented
fmt.Println(string(xmlData))
```

#### Automatic splitting into parts

The generator splits a large result into parts of roughly 3.8 MB on its own:

```go
generator.SetMaxMessageSize(3800000)
packets, _ := generator.GenerateReference(tableName, schema, bigData)
// packets[0].Header.PartNumber = 1
// packets[0].Header.TotalParts = 3
// packets[1].Header.PartNumber = 2
// ...
```

#### Validation

The parser checks, without being asked:
- the required fields: Type, TableName, MessageID, Timestamp
- that the message type is one of the known ones
- that a response carries InReplyTo
- that PartNumber and TotalParts are consistent
- that Data is accompanied by a Schema

---

### Schema Module

**Location:** `pkg/core/schema/`

**Purpose:** validating data types, converting values, building schemas.

#### Supported types

```go
TypeInteger   // INTEGER, INT
TypeReal      // REAL, FLOAT, DOUBLE
TypeDecimal   // DECIMAL(precision, scale)
TypeText      // TEXT, VARCHAR, CHAR, STRING
TypeBoolean   // BOOLEAN, BOOL (0/1)
TypeDate      // DATE (YYYY-MM-DD)
TypeDatetime  // DATETIME (RFC3339 with a time zone)
TypeTimestamp // TIMESTAMP (RFC3339, always UTC)
TypeBlob      // BLOB (Base64)
```

#### Builder - assembling a schema

```go
import "github.com/ruslano69/tdtp-framework/pkg/core/schema"

builder := schema.NewBuilder()

// Add fields
schemaObj := builder.
    AddInteger("id", true).                    // key=true
    AddText("username", 100).
    AddText("email", 255).
    AddDecimal("balance", 12, 2).              // precision=12, scale=2
    AddBoolean("is_active").
    AddTimestamp("created_at", "UTC", false).
    Build()

// Use it
for _, field := range schemaObj.Fields {
    fmt.Printf("%s: %s\n", field.Name, field.Type)
}
```

#### Converter - converting values

```go
import "github.com/ruslano69/tdtp-framework/pkg/core/schema"

converter := schema.NewConverter()

// Parse a value
field := schema.FieldDef{
    Name: "balance",
    Type: schema.TypeDecimal,
    Precision: 12,
    Scale: 2,
}

value, err := converter.ParseValue("1234.56", field)
if err != nil {
    log.Fatal(err)
}

// Format it back to a string
formatted := converter.FormatValue(value)
fmt.Println(formatted) // "1234.56"
```

#### Validator - checking data

```go
import "github.com/ruslano69/tdtp-framework/pkg/core/schema"

validator := schema.NewValidator()

// Validate a whole row
row := []string{"1", "john_doe", "john@example.com", "1500.50", "1"}

err := validator.ValidateRow(row, schemaObj)
if err != nil {
    fmt.Println("Validation error:", err)
}

// Validate one value
err = validator.ValidateValue("1500.50", schemaObj.Fields[3])
```

---

### TDTQL Module

**Location:** `pkg/core/tdtql/`

**Purpose:** translating SQL to TDTQL, running queries in memory, generating SQL.

#### Translator (SQL → TDTQL)

```go
import "github.com/ruslano69/tdtp-framework/pkg/core/tdtql"

translator := tdtql.NewTranslator()

// Translate a SQL WHERE clause into TDTQL
sqlQuery := "SELECT * FROM users WHERE age >= 18 AND is_active = 1 ORDER BY balance DESC LIMIT 100"

query, err := translator.Translate(sqlQuery)
if err != nil {
    log.Fatal(err)
}

// query now holds the TDTQL structure
fmt.Printf("Filters: %+v\n", query.Filters)
fmt.Printf("OrderBy: %+v\n", query.OrderBy)
fmt.Printf("Limit: %d\n", query.Limit)
```

#### Supported operators

**Comparison:**
- `=`, `!=`, `<>` - equality and inequality
- `>`, `>=`, `<`, `<=` - ordering
- `LIKE`, `NOT LIKE` - patterns with the `%` and `_` wildcards

**Ranges and lists:**
- `IN (value1, value2, ...)`
- `NOT IN (...)`
- `BETWEEN value1 AND value2`

**NULL:**
- `IS NULL`
- `IS NOT NULL`

**Logical:**
- `AND`
- `OR`
- `NOT`
- parentheses for precedence

#### Executor (in-memory filtering)

```go
import "github.com/ruslano69/tdtp-framework/pkg/core/tdtql"

executor := tdtql.NewExecutor()

// Build a query
query := packet.NewQuery()
query.Filters = &packet.Filters{
    And: &packet.LogicalGroup{
        Filters: []packet.Filter{
            {Field: "age", Operator: "gte", Value: "18"},
        },
    },
}
query.OrderBy = &packet.OrderBy{Field: "age", Direction: "DESC"}
query.Limit = 10

// The data to filter
rows := [][]string{
    {"1", "john", "25"},
    {"2", "jane", "17"},
    {"3", "bob", "30"},
}

schema := packet.Schema{
    Fields: []packet.Field{
        {Name: "id", Type: "INTEGER"},
        {Name: "name", Type: "TEXT"},
        {Name: "age", Type: "INTEGER"},
    },
}

// Run it
result, err := executor.Execute(query, rows, schema)
if err != nil {
    log.Fatal(err)
}

// Results
fmt.Printf("Total rows: %d\n", len(rows))
fmt.Printf("Filtered rows: %d\n", len(result.FilteredRows))
```

#### SQL Generator (TDTQL → SQL)

```go
import "github.com/ruslano69/tdtp-framework/pkg/core/tdtql"

generator := tdtql.NewSQLGenerator()

// Can this be pushed down?
if generator.CanTranslateToSQL(query) {
    // Generate SQL
    sql, err := generator.GenerateSQL("users", query)
    if err != nil {
        log.Fatal(err)
    }

    fmt.Println(sql)
    // SELECT * FROM users WHERE age >= 18 ORDER BY age DESC LIMIT 10
}
```

---

## ETL Pipeline

**Location:** `pkg/etl/`

**Purpose:** extract, transform and load, through an in-memory SQLite workspace.

### Workspace Module

**Location:** `pkg/etl/workspace.go`

**What it is:** an in-memory SQLite database for transforming data without touching disk.

#### What it does

```go
import "github.com/ruslano69/tdtp-framework/pkg/etl"

ctx := context.Background()

// Create the workspace (in-memory SQLite)
ws, err := etl.NewWorkspace(ctx)
if err != nil {
    log.Fatal(err)
}
defer ws.Close(ctx)

// Load a TDTP packet into it
packet, _ := parser.ParseFile("data.tdtp.xml")
err = ws.LoadDataPacket(ctx, packet)

// Run the SQL transformation
results, err := ws.ExecuteSQL(ctx, "SELECT * FROM users WHERE age > 18")

// Build a new TDTP packet from the result
outputPacket, err := ws.CreateDataPacket(ctx, "adults", results)
```

#### CreateTable

**Do not write your own type mapper.**

The workspace already maps TDTP types to SQLite correctly:

```go
// Right: use the built-in CreateTable
err = ws.CreateTable(ctx, "users", packet.Schema.Fields)
// It maps the types for you:
// INTEGER → INTEGER ✅
// REAL, DECIMAL → REAL ✅
// TEXT → TEXT ✅
// BOOLEAN → INTEGER (0/1) ✅
// DATE, DATETIME, TIMESTAMP → TEXT ✅
// BLOB → BLOB ✅

// Wrong: do not write your own type mapper
func myCustomTypeMapper(tdtpType string) string {
    // Unnecessary - workspace.go already does this
}
```

#### LoadData

**Do not INSERT in a loop.**

```go
// Right: LoadData does a bulk insert
ws.LoadData(ctx, tableName, dataPacket)

// Wrong: INSERT in a loop - slow
for _, row := range rows {
    ws.ExecuteSQL(ctx, "INSERT INTO table VALUES (?)", row)
}
```

#### ExecuteSQL

```go
// SELECT
rows, err := ws.ExecuteSQL(ctx, "SELECT id, name FROM users WHERE active = 1")

// JOIN
rows, err := ws.ExecuteSQL(ctx, `
    SELECT u.name, o.total
    FROM users u
    JOIN orders o ON u.id = o.user_id
`)

// Aggregations
rows, err := ws.ExecuteSQL(ctx, "SELECT COUNT(*), AVG(balance) FROM accounts")
```

---

### Pipeline Processing

**Location:** `pkg/etl/pipeline.go`

**What it is:** multi-step transformations, chained together.

#### Pipeline Stages

```go
import "github.com/ruslano69/tdtp-framework/pkg/etl"

// Create the pipeline
pipeline := etl.NewPipeline()

// Add stages
pipeline.AddStage("extract", func(ctx context.Context, data interface{}) (interface{}, error) {
    // Extract
    adapter := data.(adapters.Adapter)
    return adapter.ExportTable(ctx, "source_table")
})

pipeline.AddStage("transform", func(ctx context.Context, data interface{}) (interface{}, error) {
    // Transform in the workspace
    packets := data.([]*packet.DataPacket)
    ws, _ := etl.NewWorkspace(ctx)
    defer ws.Close(ctx)

    ws.LoadDataPacket(ctx, packets[0])
    results, _ := ws.ExecuteSQL(ctx, "SELECT * FROM source_table WHERE valid = 1")

    return ws.CreateDataPacket(ctx, "cleaned_data", results)
})

pipeline.AddStage("load", func(ctx context.Context, data interface{}) (interface{}, error) {
    // Load into the target database
    pkt := data.(*packet.DataPacket)
    return nil, targetAdapter.ImportPacket(ctx, pkt, adapters.StrategyReplace)
})

// Run it
result, err := pipeline.Execute(ctx, sourceAdapter)
```

#### The built-in processors

**Do not write your own processors** - use `pkg/processors`:

```go
import "github.com/ruslano69/tdtp-framework/pkg/processors"

// ✅ Field Masking (PII protection)
masker := processors.NewFieldMasker(map[string]processors.MaskPattern{
    "email": processors.MaskPartial,      // j***@example.com
    "phone": processors.MaskMiddle,       // +7 (9**) ***-45-67
    "ssn":   processors.MaskFirst2Last2,  // 12*-**-**89
})

// ✅ Field Validation
validator, err := processors.NewFieldValidator(map[string][]processors.FieldValidationRule{
    "email": {{Type: processors.ValidateEmail}},
    "age":   {{Type: processors.ValidateRange, Param: "0,120"}},
    "phone": {{Type: processors.ValidateRegex, Param: `^\+\d{10,15}$`}},
}, false)

// ✅ Field Normalization
normalizer, err := processors.NewFieldNormalizer(map[string]processors.NormalizationType{
    "email": processors.NormalizeEmail,  // ToLower, trim
    "phone": processors.NormalizePhone,  // Remove formatting
})

// ✅ Processor Chain
chain := processors.NewChain()
chain.Add(validator)    // 1: validate
chain.Add(normalizer)   // 2: normalise
chain.Add(masker)       // 3: mask

// Apply the chain
result, err := chain.Process(ctx, packet.Data, packet.Schema)
```

---

### XLSX Adapter

**Location:** `pkg/xlsx/converter.go`

**What it is:** conversion both ways between TDTP and Excel (.xlsx).

#### Types are not lost

The XLSX adapter **preserves the types**, in two places:

1. **in the header row:** `field_name (TYPE)`
2. **in the cell formatting:** Excel's own number formats

```go
import "github.com/ruslano69/tdtp-framework/pkg/xlsx"

// ===== EXPORT: TDTP → XLSX =====

packets, _ := adapter.ExportTable(ctx, "users")

// Types are written into the headers
err := xlsx.ToXLSX(packets[0], "users.xlsx", "Sheet1")

// What Excel shows:
// | id (INTEGER) | name (TEXT) | balance (DECIMAL) | created_at (TIMESTAMP) |
// |--------------|-------------|-------------------|------------------------|
// | 1            | John        | 1500.50           | 2024-01-15T10:30:00Z  |

// ===== IMPORT: XLSX → TDTP =====

packet, err := xlsx.FromXLSX("users.xlsx", "Sheet1")

// Types are read back from the headers
fmt.Println(packet.Schema.Fields[0].Type)  // "INTEGER"
fmt.Println(packet.Schema.Fields[2].Type)  // "DECIMAL"
```

#### Do not write your own Excel converter

```go
// Wrong
func myExcelExport(data [][]string) {
    f := excelize.NewFile()
    for i, row := range data {
        for j, cell := range row {
            f.SetCellValue("Sheet1", fmt.Sprintf("%s%d", ...), cell)
        }
    }
}

// Right: use the one that exists
xlsx.ToXLSX(packet, "output.xlsx", "Sheet1")
```

#### Type-aware Excel Formatting

The converter applies the right formats itself:

| TDTP Type | Excel Format |
|-----------|--------------|
| INTEGER | Number (no decimals) |
| REAL | Number (2 decimals) |
| DECIMAL(p,s) | Number (s decimals) |
| DATE | Date (yyyy-mm-dd) |
| DATETIME | DateTime |
| TIMESTAMP | DateTime with timezone |
| BOOLEAN | TRUE/FALSE |
| TEXT | General |

---

## Database Adapters

**Do not write your own database connector.**

The framework already supports:
- ✅ SQLite (modernc.org/sqlite)
- ✅ PostgreSQL (pgx/v5)
- ✅ MySQL (go-sql-driver)
- ✅ MS SQL Server (go-mssqldb)

Every adapter presents **the same interface** and maps types **automatically**.

### Universal Interface

**Location:** `pkg/adapters/adapter.go`

**Purpose:** one interface for every database, with no code changes between them.

#### The Adapter interface

```go
type Adapter interface {
    // Connecting and closing
    Connect(ctx context.Context) error
    Close(ctx context.Context) error
    Ping(ctx context.Context) error

    // Metadata
    GetDatabaseType() string
    GetVersion(ctx context.Context) (string, error)
    ListTables(ctx context.Context) ([]string, error)
    TableExists(ctx context.Context, tableName string) (bool, error)
    GetTableSchema(ctx context.Context, tableName string) (packet.Schema, error)

    // Export
    ExportTable(ctx context.Context, tableName string) ([]*packet.DataPacket, error)
    ExportTableWithQuery(ctx context.Context, tableName string, query *packet.Query, sender, recipient string) ([]*packet.DataPacket, error)

    // Import
    ImportPacket(ctx context.Context, pkt *packet.DataPacket, strategy ImportStrategy) error

    // Transactions
    BeginTx(ctx context.Context) (Tx, error)

    // Utilities
    Exec(ctx context.Context, query string, args ...interface{}) error
}
```

#### The adapter factory

**Always go through `adapters.New()`.**

Do not construct an adapter directly with `postgres.NewAdapter()` — use the factory:

```go
import (
    "github.com/ruslano69/tdtp-framework/pkg/adapters"
    _ "github.com/ruslano69/tdtp-framework/pkg/adapters/sqlite"   // registers itself
    _ "github.com/ruslano69/tdtp-framework/pkg/adapters/postgres" // registers itself
    _ "github.com/ruslano69/tdtp-framework/pkg/adapters/mssql"    // registers itself
)

ctx := context.Background()

// Right: the factory
cfg := adapters.Config{
    Type:   "postgres",  // "sqlite", "postgres", "mysql", "mssql"
    DSN:    "postgresql://myuser:mypass@localhost:5432/mydb?sslmode=disable",
    Schema: "public",    // default schema, for PostgreSQL and MSSQL
    SSL: adapters.SSLConfig{
        Mode: "disable", // "disable", "require", "verify-ca", "verify-full"
    },
}

adapter, err := adapters.New(ctx, cfg)
if err != nil {
    log.Fatal(err)
}
defer adapter.Close(ctx)

// Wrong: direct construction
// adapter := postgres.NewAdapter(...)  // do not do this
```

#### The same code against any database

**The point of the interface:** this code runs against **any** of them, unchanged.

```go
// Works with PostgreSQL, MySQL, MSSQL and SQLite
func exportAndTransform(ctx context.Context, adapter adapters.Adapter) error {
    // 1. Export
    packets, err := adapter.ExportTable(ctx, "users")
    if err != nil {
        return err
    }

    // 2. Transform
    ws, _ := etl.NewWorkspace(ctx)
    defer ws.Close(ctx)

    ws.LoadDataPacket(ctx, packets[0])
    results, _ := ws.ExecuteSQL(ctx, "SELECT * FROM users WHERE age > 18")

    // 3. Load to another DB
    newPacket, _ := ws.CreateDataPacket(ctx, "adults", results)
    return adapter.ImportPacket(ctx, newPacket, adapters.StrategyReplace)
}

// Use it:
pgAdapter, _ := adapters.New(ctx, postgresConfig)
exportAndTransform(ctx, pgAdapter)  // ✅ PostgreSQL

mysqlAdapter, _ := adapters.New(ctx, mysqlConfig)
exportAndTransform(ctx, mysqlAdapter)  // ✅ MySQL

// The very same code
```

#### Import strategies

```go
const (
    StrategyReplace ImportStrategy = "replace" // full replacement through a temp table
    StrategyIgnore  ImportStrategy = "ignore"  // skip conflicting rows
    StrategyFail    ImportStrategy = "fail"    // abort on the first conflict
    StrategyCopy    ImportStrategy = "copy"    // plain INSERT
)

// Use it
err = adapter.ImportPacket(ctx, packet, adapters.StrategyReplace)
```

---

### SQLite Adapter

**Location:** `pkg/adapters/sqlite/`

**Notes:**
- Driver: `modernc.org/sqlite` — pure Go, no cgo
- Creates tables as needed
- TDTQL to SQL pushdown
- Transaction support

**Example:**

```go
import (
    "github.com/ruslano69/tdtp-framework/pkg/adapters"
    _ "github.com/ruslano69/tdtp-framework/pkg/adapters/sqlite"
)

cfg := adapters.Config{
    Type: "sqlite",
    DSN:  "file:./database.db",  // or simply "./database.db"
}

adapter, err := adapters.New(ctx, cfg)
if err != nil {
    log.Fatal(err)
}
defer adapter.Close(ctx)

// Export
packets, err := adapter.ExportTable(ctx, "users")

// Export with a filter
query := packet.NewQuery()
query.Filters = &packet.Filters{
    And: &packet.LogicalGroup{
        Filters: []packet.Filter{
            {Field: "balance", Operator: "gte", Value: "1000"},
        },
    },
}
packets, err = adapter.ExportTableWithQuery(ctx, "users", query, "", "")

// Import
err = adapter.ImportPacket(ctx, packets[0], adapters.StrategyReplace)
```

**Type mapping:**

| TDTP | SQLite |
|------|--------|
| INTEGER | INTEGER |
| REAL | REAL |
| DECIMAL | TEXT |
| TEXT | TEXT |
| BOOLEAN | INTEGER |
| TIMESTAMP | TEXT |
| BLOB | BLOB |

---

### PostgreSQL Adapter

**Location:** `pkg/adapters/postgres/`

**Notes:**
- Driver: `github.com/jackc/pgx/v5`, with a connection pool
- Schemas supported, public or otherwise
- COPY for bulk import, which is much faster
- Special types: UUID, JSONB, INET, ARRAY, NUMERIC
- ON CONFLICT backs the import strategies

**Example:**

```go
import (
    "github.com/ruslano69/tdtp-framework/pkg/adapters"
    _ "github.com/ruslano69/tdtp-framework/pkg/adapters/postgres"
)

cfg := adapters.Config{
    Type:   "postgres",
    DSN:    "postgresql://tdtp_user:password@localhost:5432/tdtp_db?sslmode=disable",
    Schema: "public",
    SSL: adapters.SSLConfig{
        Mode: "disable",
    },
}

adapter, err := adapters.New(ctx, cfg)

// Export with schema-aware SQL
packets, err := adapter.ExportTable(ctx, "users")

// Export with TDTQL filters pushed down into SQL
query := packet.NewQuery()
query.Filters = &packet.Filters{
    And: &packet.LogicalGroup{
        Filters: []packet.Filter{
            {Field: "balance", Operator: "gte", Value: "5000"},
        },
    },
}
query.OrderBy = &packet.OrderBy{Field: "balance", Direction: "DESC"}
query.Limit = 20

packets, err = adapter.ExportTableWithQuery(ctx, "users", query, "", "")
```

**Type mapping:**

| TDTP | PostgreSQL |
|------|------------|
| INTEGER | INTEGER, SERIAL |
| REAL | DOUBLE PRECISION |
| DECIMAL | NUMERIC(p,s) |
| TEXT | VARCHAR, TEXT |
| TEXT (subtype=uuid) | UUID |
| TEXT (subtype=jsonb) | JSONB |
| TEXT (subtype=inet) | INET |
| TEXT (subtype=array) | any array, as the literal `{a,b}` |
| TEXT | ranges, INTERVAL, BIT, geometry — PostgreSQL's own text form |
| BOOLEAN | BOOLEAN |
| TIMESTAMP | TIMESTAMP, TIMESTAMPTZ |

The types PostgreSQL alone has, and what import does with them, are described
in [the adapter's README](../pkg/adapters/postgres/README.md#data-types).

---

### MSSQL Adapter

**Location:** `pkg/adapters/mssql/`

**Notes:**
- Driver: `github.com/microsoft/go-mssqldb`
- IDENTITY_INSERT, for importing rows that carry their keys
- NVARCHAR, UNIQUEIDENTIFIER and DATETIME2 supported
- Compatible with MS SQL 2012 and later
- Parameterised queries throughout, against SQL injection

**Example:**

```go
import (
    "github.com/ruslano69/tdtp-framework/pkg/adapters"
    _ "github.com/ruslano69/tdtp-framework/pkg/adapters/mssql"
)

cfg := adapters.Config{
    Type:   "mssql",
    DSN:    "sqlserver://sa:YourStrong@Passw0rd@localhost:1433?database=TestDB&encrypt=disable&TrustServerCertificate=true",
    Schema: "dbo",  // default schema
}

adapter, err := adapters.New(ctx, cfg)

// Export
packets, err := adapter.ExportTable(ctx, "dbo.users")

// Import with IDENTITY_INSERT
err = adapter.ImportPacket(ctx, packets[0], adapters.StrategyReplace)
```

**Type mapping:**

| TDTP | MS SQL |
|------|--------|
| INTEGER | INT, BIGINT |
| REAL | FLOAT, REAL |
| DECIMAL | DECIMAL(p,s), NUMERIC |
| TEXT | NVARCHAR, VARCHAR |
| TEXT (subtype=uuid) | UNIQUEIDENTIFIER |
| BOOLEAN | BIT |
| TIMESTAMP | DATETIME2, DATETIME |

---

### MySQL Adapter

**Location:** `pkg/adapters/mysql/`

**Notes:**
- Driver: `github.com/go-sql-driver/mysql`
- LOAD DATA LOCAL INFILE for bulk import
- JSON and GEOMETRY types
- Auto-increment handling
- Charset UTF-8

**Example:**

```go
import (
    "github.com/ruslano69/tdtp-framework/pkg/adapters"
    _ "github.com/ruslano69/tdtp-framework/pkg/adapters/mysql"
)

cfg := adapters.Config{
    Type: "mysql",
    DSN:  "tdtp_user:password@tcp(localhost:3306)/tdtp_db?charset=utf8mb4&parseTime=true",
}

adapter, err := adapters.New(ctx, cfg)

// Export
packets, err := adapter.ExportTable(ctx, "users")

// Import
err = adapter.ImportPacket(ctx, packets[0], adapters.StrategyReplace)
```

---

## Message Brokers

### RabbitMQ Broker

**Location:** `pkg/brokers/rabbitmq.go`

**Notes:**
- AMQP 0.9.1
- Manual ACK, for delivery you can rely on
- Queue parameters (durable, auto_delete, exclusive)
- Connection pooling

**Example:**

```go
import "github.com/ruslano69/tdtp-framework/pkg/brokers"

config := brokers.BrokerConfig{
    Type:       "rabbitmq",
    Host:       "localhost",
    Port:       5672,
    User:       "guest",
    Password:   "guest",
    Queue:      "tdtp_queue",
    VHost:      "/",
    Durable:    true,
    AutoDelete: false,
    Exclusive:  false,
}

broker, err := brokers.NewBroker(config)
if err != nil {
    log.Fatal(err)
}
defer broker.Close()

// Publish
packets, _ := adapter.ExportTable(ctx, "users")
err = broker.PublishPackets(packets)

// Consume
packets, err = broker.ConsumePackets()
for _, pkt := range packets {
    err = adapter.ImportPacket(ctx, pkt, adapters.StrategyReplace)
    if err != nil {
        log.Printf("Import error: %v", err)
        continue
    }
    // The ACK is sent automatically once the import succeeds
}
```

---

## Production Features (v1.2)

### Circuit Breaker (pkg/resilience)

**Stops one failure cascading:**

```go
import "github.com/ruslano69/tdtp-framework/pkg/resilience"

// Configuration
config := resilience.Config{
    MaxFailures:        5,
    Timeout:            30 * time.Second,
    MaxConcurrentCalls: 100,
    SuccessThreshold:   2,
}

cb, err := resilience.NewCircuitBreaker(config)

// Run the operation through it
err = cb.Execute(ctx, func(ctx context.Context) error {
    return adapter.ExportTable(ctx, "large_table")
})

// States: Closed -> Open -> Half-Open -> Closed
```

### Retry Mechanism (pkg/retry)

**Automatic retries with backoff:**

```go
import "github.com/ruslano69/tdtp-framework/pkg/retry"

config := retry.Config{
    MaxAttempts:     5,
    InitialInterval: 1 * time.Second,
    MaxInterval:     30 * time.Second,
    Multiplier:      2.0,
    Strategy:        retry.BackoffExponential,
}

retryer, err := retry.NewRetryer(config)

// Retry, honouring the context
err = retryer.Do(ctx, func(ctx context.Context) error {
    return adapter.ExportTable(ctx, "users")
})
```

### Audit Logger (pkg/audit)

**Operation logging for GDPR and HIPAA:**

```go
import "github.com/ruslano69/tdtp-framework/pkg/audit"

// File appender
appender, err := audit.NewFileAppender(audit.FileAppenderConfig{
    FilePath:   "/var/log/tdtp/audit.log",
    MaxSize:    100 * 1024 * 1024, // 100MB
    MaxBackups: 10,
    Level:      audit.LevelFull,
    FormatJSON: true,
})

logger, err := audit.NewAuditLogger([]audit.Appender{appender})

// Log an operation
logger.Log(ctx, audit.Entry{
    Operation:  audit.OpExport,
    Table:      "users",
    Success:    true,
    RecordCount: 1000,
    Metadata: map[string]string{
        "user": "admin",
        "duration_ms": "1234",
    },
})
```

### Data Processors (pkg/processors)

**Masking, validation, normalisation:**

```go
import "github.com/ruslano69/tdtp-framework/pkg/processors"

// Field Masker (PII protection)
masker := processors.NewFieldMasker(map[string]processors.MaskPattern{
    "email": processors.MaskPartial,      // j***@example.com
    "phone": processors.MaskMiddle,       // +7 (9**) ***-45-67
    "card":  processors.MaskFirst2Last2,  // 12** **** **** **89
})

// Field Validator
validator, err := processors.NewFieldValidator(map[string][]processors.FieldValidationRule{
    "email": {{Type: processors.ValidateEmail}},
    "age":   {{Type: processors.ValidateRange, Param: "18,100"}},
}, false)

// Field Normalizer
normalizer, err := processors.NewFieldNormalizer(map[string]processors.NormalizationType{
    "email": processors.NormalizeEmail,      // ToLower, trim
    "phone": processors.NormalizePhone,      // Remove spaces, dashes
})

// Processor Chain
chain := processors.NewChain()
chain.Add(validator)
chain.Add(normalizer)
chain.Add(masker)

// Apply the chain to the data
result, err := chain.Process(ctx, data, schema)
```

### Incremental Sync (pkg/sync)

**Synchronisation with checkpoint tracking:**

```go
import "github.com/ruslano69/tdtp-framework/pkg/sync"

// State Manager
stateMgr, err := sync.NewStateManager("checkpoints.json", true)

// Read the last state
state := stateMgr.GetState("users")
lastValue := state.LastSyncValue

// Export what has changed
query := packet.NewQuery()
query.Filters = &packet.Filters{
    And: &packet.LogicalGroup{
        Filters: []packet.Filter{
            {Field: "updated_at", Operator: "gt", Value: lastValue},
        },
    },
}

packets, err := adapter.ExportTableWithQuery(ctx, "users", query, "", "")

// Move the checkpoint
newLastValue := extractMaxValue(packets, "updated_at")
stateMgr.UpdateState("users", newLastValue, len(packets))
```

---

## Security: Encryption (v1.3)

### Overview

xZMercury and the framework together implement zero-knowledge delivery: the encryption key never travels through the command line or the environment, only over HTTP with an HMAC to verify it.

```
ETL pipeline ──→ the UUID is generated at the start of Execute()
                     │
                     ▼
              POST /api/keys/bind {package_uuid, pipeline_name}
                     │
              xZMercury keeps the key in Redis under a TTL
                     │
                     ▼
              {key_b64, hmac} ←── Verify HMAC (MERCURY_SERVER_SECRET)
                     │
                     ▼
              AES-256-GCM encrypt(XML bytes, key)
                     │
                     ▼
              Write binary blob: [ver][algo][uuid][nonce][ciphertext]
```

### pkg/mercury

**Location:** `pkg/mercury/`

#### Types and errors

```go
import "github.com/ruslano69/tdtp-framework/pkg/mercury"

// Error codes
mercury.ErrCodeMercuryUnavailable     // "MERCURY_UNAVAILABLE"
mercury.ErrCodeMercuryError           // "MERCURY_ERROR"
mercury.ErrCodeHMACVerificationFailed // "HMAC_VERIFICATION_FAILED"
mercury.ErrCodeKeyBindRejected        // "KEY_BIND_REJECTED"

// Sentinel errors - test them with errors.Is
mercury.ErrMercuryUnavailable
mercury.ErrMercuryError
mercury.ErrHMACVerificationFailed
mercury.ErrKeyBindRejected
```

#### Production Client

```go
// Create a client
client := mercury.NewClient("http://mercury:3000", 5000) // URL, timeoutMs

// UUID binding: fetch the key from xZMercury
binding, err := client.BindKey(ctx, packageUUID, pipelineName)
if err != nil {
    // errors.Is(err, mercury.ErrMercuryUnavailable) — timeout/refused
    // errors.Is(err, mercury.ErrKeyBindRejected)    — HTTP 403/429
}

// Verify the HMAC
if !mercury.VerifyHMAC(packageUUID, binding.HMAC, serverSecret) {
    // the key is not trustworthy
}

// Decode the key
key, err := mercury.DecodeKey(binding.KeyB64) // []byte, 32 bytes

// Pull out the error code for the error packet
code := mercury.ErrorCode(err) // "MERCURY_UNAVAILABLE" | ...
```

#### Dev Client (!production)

```go
//go:build !production

// DevClient generates the key locally and never calls xZMercury
devClient := mercury.NewDevClient()
binding, err := devClient.BindKey(ctx, packageUUID, pipelineName)
// binding.HMAC = "dev-mode-no-hmac-verification"
// binding.KeyB64 = base64(random 32 bytes)
```

#### MercuryBinder interface

```go
// The interface to substitute in tests and in dev mode
type MercuryBinder interface {
    BindKey(ctx context.Context, packageUUID, pipelineName string) (*KeyBinding, error)
}

// Using it in a test
type MockBinder struct{}
func (m *MockBinder) BindKey(_ context.Context, uuid, _ string) (*mercury.KeyBinding, error) {
    key := make([]byte, 32)
    rand.Read(key)
    return &mercury.KeyBinding{KeyB64: base64.StdEncoding.EncodeToString(key), HMAC: "test"}, nil
}
```

### pkg/crypto

**Location:** `pkg/crypto/`

```go
import tdtpcrypto "github.com/ruslano69/tdtp-framework/pkg/crypto"

// Encrypt
// key is 32 bytes (AES-256); packageUUID is used as the additional authenticated data
blob, err := tdtpcrypto.Encrypt(key, xmlBytes, packageUUID)

// Decrypt
// Reads packageUUID out of the header and decrypts
uuid, plaintext, err := tdtpcrypto.Decrypt(key, blob)
```

**The binary blob layout:**
```
Offset  Size  Meaning
0       2     Format version (0x0001)
2       1     Algorithm (0x01 = AES-256-GCM)
3       16    Package UUID, binary
19      12    Nonce AES-GCM
31      N     Ciphertext plus the 16-byte GCM auth tag
```

### pkg/processors.FileEncryptor

```go
import "github.com/ruslano69/tdtp-framework/pkg/processors"

// Create a FileEncryptor
enc := processors.NewFileEncryptor(
    mercuryClient,   // a MercuryBinder: Client or DevClient
    serverSecret,    // MERCURY_SERVER_SECRET (env var)
    packageUUID,     // generated in Execute()
    pipelineName,    // config.Name
)

// Encrypt the XML blob
result, errCode, err := enc.Encrypt(ctx, xmlData)
if err != nil {
    // errCode: one of mercury.ErrCode*, for the error packet
}
// result.Encrypted is the binary blob to write

// Write the encrypted file with mode 0600
processors.WriteEncrypted("output.tdtp.enc", result.Encrypted)
```

### Wiring it into the ETL processor

```go
// The processor turns encryption on by itself when encryption: true
processor := etl.NewProcessor(config)

// Optional: substitute the Mercury client, for dev mode
processor.WithMercuryBinder(mercury.NewDevClient())

processor.Execute(ctx)
// Internally:
// 1. GenerateUUID() → packageUUID
// 2. initWorkspace() → exporter.WithSecurity() → exporter.WithMercuryBinder()
// 3. exportEncrypted() → FileEncryptor.Encrypt() → WriteEncrypted()
```

### Mock xZMercury Server

**Location:** `cmd/xzmercury-mock/`

A standalone HTTP server for end-to-end testing of the UUID-binding flow:

```bash
# Start it
go run ./cmd/xzmercury-mock/ --addr :3000 --secret dev-secret

# Or through environment variables
MOCK_ADDR=:3000 MERCURY_SERVER_SECRET=dev-secret go run ./cmd/xzmercury-mock/
```

**Endpoints:**
- `POST /api/keys/bind` — generates an AES-256 key, computes the HMAC, keeps it in memory
- `POST /api/keys/retrieve` — burn on read: the key is destroyed once it has been handed out
- `GET /healthz` — `{"status":"ok"}`

### Build Tags

```bash
# Dev build: includes --enc-dev and DevClient
go build ./cmd/tdtpcli/

# Production build: excludes every dev-only path
go build -tags production ./cmd/tdtpcli/
```

---

## Writing a new adapter

### The adapter template

```go
package mydb

import (
    "context"
    "github.com/ruslano69/tdtp-framework/pkg/adapters"
    "github.com/ruslano69/tdtp-framework/pkg/core/packet"
)

// Adapter for MyDB
type Adapter struct {
    db     *MyDBClient
    config adapters.DatabaseConfig
}

// Register with the factory
func init() {
    adapters.Register("mydb", func(ctx context.Context, cfg adapters.Config) (adapters.Adapter, error) {
        return NewAdapter(ctx, cfg.DatabaseConfig)
    })
}

// NewAdapter constructs the adapter
func NewAdapter(ctx context.Context, config adapters.DatabaseConfig) (*Adapter, error) {
    adapter := &Adapter{config: config}

    // Connection
    if err := adapter.Connect(ctx); err != nil {
        return nil, err
    }

    return adapter, nil
}

// Connect opens the database
func (a *Adapter) Connect(ctx context.Context) error {
    // Connection logic goes here
    return nil
}

// Close releases the connection
func (a *Adapter) Close(ctx context.Context) error {
    if a.db != nil {
        return a.db.Close()
    }
    return nil
}

// GetDatabaseType names the database
func (a *Adapter) GetDatabaseType() string {
    return "mydb"
}

// ExportTable exports one table
func (a *Adapter) ExportTable(ctx context.Context, tableName string) ([]*packet.DataPacket, error) {
    // 1. read the table's schema
    schema, err := a.GetTableSchema(ctx, tableName)
    if err != nil {
        return nil, err
    }

    // 2. read the rows
    rows, err := a.queryRows(ctx, fmt.Sprintf("SELECT * FROM %s", tableName))
    if err != nil {
        return nil, err
    }

    // 3. generate the packets
    generator := packet.NewGenerator()
    packets, err := generator.GenerateReference(tableName, schema, rows)

    return packets, err
}

// ImportPacket imports one packet
func (a *Adapter) ImportPacket(ctx context.Context, pkt *packet.DataPacket, strategy adapters.ImportStrategy) error {
    // 1. does the table exist?
    exists, err := a.TableExists(ctx, pkt.Header.TableName)
    if err != nil {
        return err
    }

    // 2. create it if it does not
    if !exists {
        if err := a.createTable(ctx, pkt.Header.TableName, pkt.Schema); err != nil {
            return err
        }
    }

    // 3. import according to the strategy
    switch strategy {
    case adapters.StrategyReplace:
        return a.importReplace(ctx, pkt)
    case adapters.StrategyIgnore:
        return a.importIgnore(ctx, pkt)
    case adapters.StrategyFail:
        return a.importFail(ctx, pkt)
    default:
        return fmt.Errorf("unknown strategy: %s", strategy)
    }
}

// ...and the rest of the interface
```

### Type mapping

Add a `types.go` mapping TDTP types onto MyDB's:

```go
func tdtpToMyDB(field packet.Field) string {
    switch field.Type {
    case "INTEGER":
        return "INT"
    case "REAL":
        return "DOUBLE"
    case "DECIMAL":
        return fmt.Sprintf("DECIMAL(%d,%d)", field.Precision, field.Scale)
    case "TEXT":
        if field.Length > 0 {
            return fmt.Sprintf("VARCHAR(%d)", field.Length)
        }
        return "TEXT"
    case "BOOLEAN":
        return "BOOLEAN"
    case "DATE":
        return "DATE"
    case "TIMESTAMP":
        return "TIMESTAMP"
    case "BLOB":
        return "BLOB"
    default:
        return "TEXT"
    }
}

func myDBToTDTP(mydbType string) string {
    // And the reverse
}
```

### Testing it

Add an `adapter_test.go`:

```go
func TestAdapter_ExportImport(t *testing.T) {
    ctx := context.Background()

    // Setup
    adapter, err := NewAdapter(ctx, testConfig)
    require.NoError(t, err)
    defer adapter.Close(ctx)

    // Export
    packets, err := adapter.ExportTable(ctx, "test_table")
    require.NoError(t, err)
    require.NotEmpty(t, packets)

    // Import
    err = adapter.ImportPacket(ctx, packets[0], adapters.StrategyReplace)
    require.NoError(t, err)
}
```

---

## Best Practices

### 1. Pass a context

Always pass a `context.Context`, so the work can be cancelled:

```go
ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
defer cancel()

packets, err := adapter.ExportTable(ctx, "large_table")
```

### 2. Handle errors

Check them at every step:

```go
adapter, err := adapters.New(ctx, cfg)
if err != nil {
    return fmt.Errorf("failed to create adapter: %w", err)
}
defer adapter.Close(ctx)

if err := adapter.Connect(ctx); err != nil {
    return fmt.Errorf("failed to connect: %w", err)
}
```

### 3. Close what you open

Use `defer`, so it happens on every path:

```go
adapter, _ := adapters.New(ctx, cfg)
defer adapter.Close(ctx)

broker, _ := brokers.NewBroker(config)
defer broker.Close()
```

### 4. Page through large tables

Use LIMIT and OFFSET:

```go
pageSize := 10000
offset := 0

for {
    query := packet.NewQuery()
    query.Limit = pageSize
    query.Offset = offset

    packets, err := adapter.ExportTableWithQuery(ctx, "large_table", query, "", "")
    if err != nil || len(packets) == 0 {
        break
    }

    // handle the packets

    offset += pageSize
}
```

### 5. Wrap batches in a transaction

```go
tx, err := adapter.BeginTx(ctx)
if err != nil {
    return err
}
defer tx.Rollback(ctx)

for _, pkt := range packets {
    if err := tx.ImportPacket(ctx, pkt, strategy); err != nil {
        return err
    }
}

return tx.Commit(ctx)
```

### 6. A production-ready configuration

```go
// Circuit Breaker + Retry + Audit
features := ProductionFeatures{
    CircuitBreaker: circuitBreaker,
    RetryManager:   retryer,
    AuditLogger:    logger,
}

err := features.ExecuteWithResilience(ctx, "export-users", func() error {
    return adapter.ExportTable(ctx, "users")
})
```

---

## Testing

### Unit Tests

```bash
# Everything
go test ./... -v

# One package
go test ./pkg/core/packet -v

# With coverage
go test ./pkg/core/... -cover

# Benchmarks
go test ./pkg/core/packet -bench=. -benchmem
```

### Integration Tests

```bash
# These need Docker with the databases up
export POSTGRES_HOST=localhost
export POSTGRES_PORT=5432
export POSTGRES_USER=tdtp_user
export POSTGRES_PASSWORD=tdtp_pass

go test ./tests/integration/... -v
```

### End-to-End Tests

```bash
# The full cycle: export -> broker -> import
go test ./tests/e2e/... -v
```

---

## Common mistakes and antipatterns

### 1. Duplicating what exists

#### Wrong: writing your own type converter

```go
// Do not do this
func convertTDTPType(value string, fieldType string) (interface{}, error) {
    switch fieldType {
    case "INTEGER":
        return strconv.Atoi(value)
    case "REAL":
        return strconv.ParseFloat(value, 64)
    // ...
    }
}
```

#### Right: use schema.Converter

```go
import "github.com/ruslano69/tdtp-framework/pkg/core/schema"

converter := schema.NewConverter()
value, err := converter.ParseValue(stringValue, fieldDef)
```

---

### 2. Bypassing the adapters

#### Wrong: database/sql directly

```go
// Do not do this
db, _ := sql.Open("postgres", connString)
rows, _ := db.Query("SELECT * FROM users")

// Parsing types by hand, building TDTP packets by hand...
```

#### Right: use the adapters

```go
adapter, _ := adapters.New(ctx, config)
packets, _ := adapter.ExportTable(ctx, "users")
// The types are mapped for you
```

---

### 3. Moving data inefficiently

#### Wrong: INSERT in a loop

```go
// Slow. Do not do this.
for _, row := range rows {
    db.Exec("INSERT INTO table VALUES (?, ?)", row[0], row[1])
}
```

#### Right: bulk operations

```go
// The adapters bulk-insert without being asked
adapter.ImportPacket(ctx, packet, adapters.StrategyReplace)

// So does the workspace
ws.LoadData(tableName, rows)
```

---

### 4. "UI adapters" - when a second service is legitimate

**ConnectionService in tdtp-xray is not a duplicate.**

#### Why it exists

```go
// UI-specific methods, which pkg/adapters does not have:
type ConnectionService interface {
    GetTables(ctx context.Context) ([]string, error)      // for a dropdown
    GetViews(ctx context.Context) ([]string, error)       // for a dropdown
    GetTablePreview(ctx, table, limit) (PreviewResult, error)  // for the preview pane
}

// pkg/adapters.Adapter:
type Adapter interface {
    ListTables(ctx context.Context) ([]string, error)     // no GetViews here
    ExportTable(ctx, table) ([]*DataPacket, error)        // and no Preview
}
```

**So:** the UI layer may have services of its own. That is **not** duplication.

---

### 5. Re-implementing the XLSX converter

#### Wrong: reaching for an Excel library directly

```go
// Do not do this
f := excelize.NewFile()
for i, row := range data {
    for j, cell := range row {
        axis, _ := excelize.CoordinatesToCellName(j+1, i+1)
        f.SetCellValue("Sheet1", axis, cell)
    }
}
// The types are gone
```

#### Right: use pkg/xlsx

```go
xlsx.ToXLSX(packet, "output.xlsx", "Sheet1")
// The types survive, in the headers and in the cell formats
```

---

### 6. Mapping database types by hand

#### Wrong: one mapper per database, written by you

```go
// Do not do this
func postgresTypeToTDTP(pgType string) string {
    switch pgType {
    case "int4": return "INTEGER"
    case "float8": return "REAL"
    // ...
    }
}

func mysqlTypeToTDTP(mysqlType string) string {
    // Duplicated logic
}
```

#### Right: the adapters already do it

```go
// The adapter knows its own types
schema, _ := adapter.GetTableSchema(ctx, "users")
// schema.Fields[0].Type is already a TDTP type

// In the UI layer (tdtp-xray):
func mapDatabaseTypeToSQLite(dbType string, sourceDB string) string {
    // Fine for the UI: the input is a string, not a schema.DataType
}
```

**The rule:** a function taking a `string` — the database's own type name — rather than a `schema.DataType` is legitimate in the UI layer.

---

### 7. Ignoring TDTQL

#### Wrong: filtering after loading

```go
// Wasteful
packets, _ := adapter.ExportTable(ctx, "users")  // all million rows

// ...then filtered in memory
filtered := []Row{}
for _, row := range packets[0].Data.Rows {
    if row.Age > 18 {
        filtered = append(filtered, row)
    }
}
```

#### Right: filter in SQL

```go
// Efficient
query := packet.NewQuery()
query.Filters = &packet.Filters{
    And: &packet.LogicalGroup{
        Filters: []packet.Filter{
            {Field: "age", Operator: "gt", Value: "18"},
        },
    },
}

packets, _ := adapter.ExportTableWithQuery(ctx, "users", query, "", "")
// Only the rows you asked for ever leave the database
```

---

### 8. Using the context wrongly

#### Wrong: context.Background() everywhere

```go
// No timeout
packets, _ := adapter.ExportTable(context.Background(), "huge_table")
// This can hang forever
```

#### Right: a timeout on anything slow

```go
ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
defer cancel()

packets, err := adapter.ExportTable(ctx, "huge_table")
if err != nil {
    if errors.Is(err, context.DeadlineExceeded) {
        log.Println("Timeout! Table too large.")
    }
}
```

---

## Architectural principles

### 1. Separation of Concerns

**Framework (pkg/):**
- data types (schema)
- the protocol (packet)
- database adapters (adapters)
- transformations (etl, processors)

**UI Layer (cmd/tdtp-xray/):**
- UI-specific services (ConnectionService, PreviewService)
- HTTP handlers
- Frontend integration

**The rule:** the UI may have its own services, as long as they build on the framework's primitives.

---

### 2. Type Safety

**Always** use typed values:

```go
// Right
converter := schema.NewConverter()
typedValue, _ := converter.ParseValue("123", intField)

// Wrong
value := "123"  // a string where an int belongs
```

---

### 3. Reuse Framework Primitives

**Before writing anything, ask:**

1. Is it in `pkg/core`? Use it.
2. Is it in `pkg/adapters`? Use it.
3. Is it in `pkg/etl`? Use it.
4. Is it in `pkg/processors`? Use it.

**Only if none of them has it** should you write something new.

---

## 🎓 Best Practices Summary

| Task | Use | Do not use |
|--------|--------------|-----------------|
| Type conversion | `schema.Converter` | your own switch |
| Data validation | `schema.Validator` | your own function |
| XML parsing | `packet.Parser` | encoding/xml |
| SQL generation | `tdtql.SQLGenerator` | fmt.Sprintf |
| Database access | `adapters.New()` | database/sql |
| XLSX export | `xlsx.ToXLSX()` | an Excel library directly |
| In-memory SQL | `etl.Workspace` | your own SQLite |
| Data masking | `processors.FieldMasker` | your own function |
| Bulk insert | `adapter.ImportPacket()` | INSERT in a loop |
| Filtering | TDTQL + ExportTableWithQuery | In-memory filter |

---

## Further reading

- **[SPECIFICATION.md](SPECIFICATION.md)** — the TDTP and TDTQL specification
- **[USER_GUIDE.md](USER_GUIDE.md)** — the CLI reference
- **[CHANGELOG.md](../CHANGELOG.md)** — what changed in each release
- **GitHub:** https://github.com/ruslano69/tdtp-framework
- **Issues:** https://github.com/ruslano69/tdtp-framework/issues

---


