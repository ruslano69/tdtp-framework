# PostgreSQL Adapter - TDTP Framework

The PostgreSQL adapter: two-way integration with PostgreSQL 12 and later.

## Status

**In development** (v0.9)

**Done:**
- `types.go` — PostgreSQL to TDTP type mapping
- `adapter.go` — connection through a pgx pool
- `export.go` — table export (in progress)
- `import.go` — data import (in progress)
- `integration_test.go` — integration tests (in progress)

---

## What it does

### Data types

**Standard types:**
```
PostgreSQL          TDTP            Back again
─────────────────────────────────────────────
INTEGER             INTEGER         INTEGER
BIGINT              INTEGER         BIGINT
NUMERIC(18,2)       DECIMAL         NUMERIC(18,2)
VARCHAR(100)        TEXT            VARCHAR(100)
TEXT                TEXT            TEXT
BOOLEAN             BOOLEAN         BOOLEAN
DATE                DATE            DATE
TIMESTAMP           TIMESTAMP       TIMESTAMP
BYTEA               BLOB            BYTEA
```

**PostgreSQL-specific types, carried through `subtype`:**
```
PostgreSQL          TDTP                        Back again
───────────────────────────────────────────────────────────
UUID                TEXT (subtype="uuid")       UUID
JSONB               TEXT (subtype="jsonb")      JSONB
JSON                TEXT (subtype="json")       JSON
INET                TEXT (subtype="inet")       INET
CIDR                TEXT (subtype="cidr")       CIDR
MACADDR             TEXT (subtype="macaddr")    MACADDR
any array           TEXT (subtype="array")      TEXT[] (new table), own type (existing)
TIMESTAMPTZ         TIMESTAMP (subtype="tz")    TIMESTAMPTZ
SERIAL              INTEGER (subtype="serial")  SERIAL
```

**Types that exist only in PostgreSQL**

Arrays, ranges, `interval`, bit strings and geometry have no counterpart in
MSSQL, MySQL, SQLite, Oracle or Access. They travel as TEXT, holding exactly
what PostgreSQL itself prints for the value:

| PostgreSQL | In the packet | `subtype` | Example of a value |
|---|---|---|---|
| `text[]`, `integer[]`, `uuid[]`, any other array | TEXT | `array` | `{a,"b c",NULL}` |
| multi-dimensional array, array with its own bounds | TEXT | `array` | `{{1,2},{3,4}}`, `[5:6]={7,8}` |
| `int4range`, `daterange`, `tstzrange`, ... | TEXT | none | `[1,5)`, `empty` |
| `int4multirange`, ... | TEXT | none | `{[1,3),[5,8)}` |
| `interval` | TEXT | none | `1 mon 2 days 03:04:05.6` |
| `bit`, `varbit` | TEXT | none | `101` |
| `point`, `box`, `line`, `lseg`, `path`, `polygon`, `circle` | TEXT | none | `(1.5,2)` |

What happens on import:

- **Into an existing PostgreSQL table** (strategies `replace`, `ignore`,
  `fail`) the server converts the text to the type of the column, so the value
  comes back unchanged. Create the table first if the exact type matters.
- **Into a table the import creates** (the table was missing, or the strategy
  is `copy`, which always rebuilds it) an array becomes `TEXT[]`, and the
  types without a `subtype` become `TEXT`. The element type is not in the
  packet.
- **Into any other database** the value stays text. An array is not JSON:
  `{a,b}` has to be parsed as a PostgreSQL array literal.

**Columns PostgreSQL fills by itself**

- `GENERATED ALWAYS AS (...) STORED`: the packet carries the value, so other
  databases get it, but import into a table where the column is generated
  leaves it out and PostgreSQL computes it again. A table the import creates
  has an ordinary column with the exported value.
- `GENERATED ALWAYS AS IDENTITY`: the value from the packet is kept
  (`OVERRIDING SYSTEM VALUE`), so references to the row stay valid. The
  sequence behind the column is not moved: before inserting new rows, set it
  with `setval`.

The export always includes these columns. This differs from the MSSQL adapter,
which leaves identity, computed and `timestamp` columns out unless
`--readonly-fields` is given; that flag has no effect on PostgreSQL.

A JSON list inside a `json`/`jsonb` column is not an array and stays JSON.

Versions up to 1.28.1 did not follow this. A table that had an array and no
`uuid`, `json` or `jsonb` column failed to export with
`U+0000 at offset 0, which XML 1.0 does not allow`; with such a column the
array was written as a JSON list (`["a","b"]`) without a `subtype`, and import
rejected it with `malformed array literal`. Export those tables again to get a
packet that can be loaded back.

### Migration scenarios

**SQLite → PostgreSQL:**
```go
source := sqlite.NewAdapter("app.db")
target := postgres.NewAdapter("postgresql://user:pass@localhost/db")

packets, _ := source.ExportTable("Users")
target.ImportPackets(packets, postgres.StrategyReplace)
// Types are converted for you
```

**PostgreSQL → SQLite (downgrade):**
```go
source := postgres.NewAdapter("postgresql://...")
target := sqlite.NewAdapter("backup.db")

// UUID and JSONB become TEXT on export
packets, _ := source.ExportTable("Users")
target.ImportPackets(packets, sqlite.StrategyReplace)
```

---

## Usage

### Connecting

```go
import "github.com/queuebridge/tdtp/pkg/adapters/postgres"

// The ordinary case (schema: public)
adapter, err := postgres.NewAdapter(
    "postgresql://tdtp_user:password@localhost:5432/tdtp_test"
)
defer adapter.Close()

// Naming a schema
adapter, err := postgres.NewAdapterWithSchema(
    "postgresql://...",
    "myschema",
)
```

### Export (TODO)

```go
// A full export
packets, err := adapter.ExportTable("Users")

// With a filter
translator := tdtql.NewTranslator()
query, _ := translator.Translate("SELECT * FROM Users WHERE active = true")
packets, err := adapter.ExportTableWithQuery("Users", query, "App", "Server")
```

### Import (TODO)

```go
// Import, replacing
err := adapter.ImportPacket(packet, postgres.StrategyReplace)

// Import, ignoring duplicates
err := adapter.ImportPacket(packet, postgres.StrategyIgnore)

// Several packets, imported atomically
err := adapter.ImportPackets(packets, postgres.StrategyReplace)
```

---

## Installing dependencies

```bash
go get github.com/jackc/pgx/v5
go get github.com/jackc/pgx/v5/pgxpool
```

---

## Testing

### PostgreSQL in Docker (already running)

```bash
# Check the container
docker ps | grep postgres

# Connect, to confirm
docker exec -it tdtp-postgres psql -U tdtp_user -d tdtp_test
```

**Connection string for tests:**
```
postgresql://tdtp_user:tdtp_dev_pass_2025@localhost:5432/tdtp_test
```

### Running the tests, once they exist

```bash
cd pkg/adapters/postgres
go test -v
go test -bench=. -benchmem
```

---

## Implementation notes

### Connection Pooling

- **MaxConns:** 10 — the connection ceiling
- **MinConns:** 2 — kept warm
- **Driver:** pgx/v5 — current and fast

### Working with schemas

```go
// List every schema
schemas, _ := adapter.GetSchemas()

// Switch schema
adapter.SetSchema("custom_schema")

// Check for a table in the current schema
exists, _ := adapter.TableExists("Users")
```

### Identifier handling

PostgreSQL is case-sensitive for quoted identifiers:
```go
// Quoted for you
QuoteIdentifier("User")   → "User"
QuoteIdentifier("user")   → user
QuoteIdentifier("order")  → "order" (reserved word)
```

---

## Roadmap

### v0.9 (current)
- [ ] `export.go` — read the schema through information_schema
- [ ] `export.go` — export data, every type supported
- [ ] `import.go` - COPY-based bulk insert
- [ ] `import.go` — handle sequences
- [ ] `integration_test.go` — full coverage
- [x] Array support (PostgreSQL-specific)
- [ ] Benchmark PostgreSQL vs SQLite

### v1.0 (planned)
- [ ] Partitioned tables
- [ ] Foreign keys and constraints
- [ ] Schema migration (ALTER TABLE)
- [ ] Incremental synchronisation

---

## Worked examples

### A migration involving PostgreSQL types

```go
// A PostgreSQL table with UUID and JSONB
CREATE TABLE users (
    id UUID PRIMARY KEY,
    name VARCHAR(100),
    metadata JSONB,
    ip INET
);

// Export through TDTP
packets, _ := pgAdapter.ExportTable("users")

// In the TDTP packet:
<Schema>
  <Field name="id" type="TEXT" subtype="uuid" key="true"/>
  <Field name="name" type="TEXT" length="100"/>
  <Field name="metadata" type="TEXT" length="-1" subtype="jsonb"/>
  <Field name="ip" type="TEXT" subtype="inet"/>
</Schema>

// Import back into PostgreSQL
pgAdapter2.ImportPacket(packet, postgres.StrategyReplace)
// → UUID, JSONB and INET are restored
```

### Cross-platform migration

```go
// PostgreSQL (source)
pgSrc, _ := postgres.NewAdapter("postgresql://src/db")
packets, _ := pgSrc.ExportTable("products")

// SQLite as the target — types downgrade automatically
sqliteTgt, _ := sqlite.NewAdapter("products.db")
sqliteTgt.ImportPackets(packets, sqlite.StrategyReplace)
// UUID → TEXT, JSONB → TEXT, etc.
```

---

## Known limitations

1. **Arrays:** stored as TEXT with `subtype="array"`; the exact element type is
   not preserved, so a table created by the import gets `TEXT[]`
2. **Composite types:** unsupported (TODO v1.1)
3. **Domains:** treated as their base type
4. **Enums:** stored as TEXT (TODO v1.1)

---

**The PostgreSQL adapter** is the workhorse for enterprise migrations.

*Part of TDTP Framework v0.9*
