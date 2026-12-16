# ETL Pipeline — guide and scenarios

Reference for `tdtpcli --pipeline`.

> **Encryption in this document is the v1.3 whole-blob format** (`.tdtp.enc`).
> Protocol v1.5 adds section-level encryption, where the `Header` stays plain so
> a broker can still route the message while `Schema` and `Data` are ciphertext.
> See [SPECIFICATION.md](./SPECIFICATION.md). Both formats work; the examples
> below have not yet been rewritten for v1.5.

---

## Contents

1. [Overview](#overview)
2. [Configuration reference](#configuration-reference)
3. [Masking the output](#masking-the-output)
4. [XLSX output limits](#xlsx-output-limits)
5. [Workspace cache](#workspace-cache)
6. [Pipeline variables](#pipeline-variables)
7. [Scenario 1: two TDTP sources, joined](#scenario-1-two-tdtp-sources-joined)
8. [Scenario 2: PostgreSQL to TDTP](#scenario-2-postgresql-to-tdtp)
9. [Scenario 3: encrypted output through xZMercury](#scenario-3-encrypted-output-through-xzmercury)
10. [Scenario 4: Redis orchestration](#scenario-4-redis-orchestration)
11. [Scenario 5: graceful degradation](#scenario-5-graceful-degradation)
12. [Pipeline CLI flags](#pipeline-cli-flags)
13. [Exit codes](#exit-codes)

---

## Overview

A pipeline runs in three phases:

```
Extract                Transform              Load
────────               ────────────           ────────
TDTP File ──┐                                 TDTP File
PostgreSQL ─┼─→ SQLite Workspace ─→ SQL ─┬─→ RabbitMQ
MSSQL ──────┘    (:memory:)         JOIN  └─→ Kafka
MySQL ──────┘                              └─→ XLSX
SQLite ─────┘
```

Every source is loaded as a table into an in-memory SQLite workspace. One SQL
transformation joins them and produces the result. The export writes that result
wherever the output section points.

---

## Configuration reference

### Full YAML schema

```yaml
name: "pipeline-name"       # required
version: "1.0"              # optional
description: "..."          # optional

# ─── SOURCES ──────────────────────────────────────────────────────────────────
sources:
  - name: table_alias       # table name in the SQLite workspace (required)
    type: sqlite            # sqlite | postgres | mssql | mysql | oracle (v2) | tdtp | tdtp-enc | tdtp-s3 | csv
    dsn: "path/to/db.db"    # DSN, or path to a TDTP/CSV file (or S3 key for tdtp-s3)
    query: |                # SQL query (not used by type: tdtp/tdtp-enc/tdtp-s3/csv)
      SELECT id, name FROM users
    timeout: 30             # seconds (0 = no timeout)
    multi_part: false       # type: tdtp/tdtp-s3 — load every part of the set
    fast: false              # skip SpecialValues detection for this source's own export path
    no_date_sentinels: []    # e.g. ["1900-01-01", "1753-01-01"] — DB-specific "no date" values
    sanitize:                # field-name sanitizer, applied on this source's own import paths
      translit: false        # transliterate non-ASCII names
      clear: false           # replace unsafe characters (spaces, %, $, ...)
    mercury_url: ""          # type: tdtp-enc only — xZMercury URL for burn-on-read decrypt
    mercury_timeout_ms: 5000 # type: tdtp-enc only
    s3:                      # type: tdtp-s3 only — S3-compatible storage config
      bucket: "my-bucket"
      endpoint: "http://localhost:9000"
      access_key: "..."
      secret_key: "..."
    csv:                     # type: csv only — values stay TEXT for validation in transform.sql
      columns: [id, name, date_start] # required, in file order
      delimiter: ";"          # default: comma
      encoding: utf-8        # or windows-1251
      header: true           # default: true; names must match columns

# ─── WORKSPACE ────────────────────────────────────────────────────────────────
workspace:
  type: sqlite
  mode: ":memory:"          # ":memory:" or a file path ("workspace.db")
  # cache:                  # optional, tdtp sources only — see "Workspace cache"
  #   path: "cache/report.wscache.zst"
  #   indexes:
  #     - table: table_alias          # a source name
  #       columns: [city, balance]    # in index order

# ─── TRANSFORM ────────────────────────────────────────────────────────────────
transform:
  result_table: "result"    # name of the result table (optional)
  timeout: 60               # seconds
  sql: |
    SELECT ...
    FROM table_alias_1 t1
    JOIN table_alias_2 t2 ON t1.id = t2.fk_id
    WHERE ...

# ─── OUTPUT ───────────────────────────────────────────────────────────────────
output:
  type: tdtp                # tdtp | rabbitmq | kafka | xlsx

  tdtp:
    destination: "out/result.xml"
    format: "xml"           # xml (the only supported value)
    compression: false      # zstd — same setting as `compress` below; SetDefaults folds compress into it
    compress_algo: "zstd"   # zstd (default) | kanzi
    compress_level: 3       # zstd 1-19, kanzi 6-7
    encryption: false       # AES-256-GCM through xZMercury (v1.5 section-level by default)
    encryption_v13: false   # true = legacy v1.3 whole-blob format instead of v1.5
    integrity: false        # v1.4 xxh3_128 hashes (Schema+Data+Packet), independent of encryption
                             # — equivalent to --integrity on the CLI. Registers with xZMercury
                             # only when security.mercury_url is set; local hashes otherwise.
                             # (encryption: true always stamps these too, whether or not this is set.)
    compact: false          # v1.3.1 compact format (carry-forward fixed fields)
    compact_tail: false     # v1.3.1: write an explicit tail row
    fixed_fields: []        # v1.3.1: explicit fixed-field names; empty = auto-detect from `_` prefix
    columnar: false         # Data layout="columns" — see --columnar on the CLI
    packet_size_mb: 0       # part size in MB of real XML; 0 = library default (~1.9 MB)
    fast: false             # skip SpecialValues detection for this output; overrides performance.fast
    s3:                     # S3-compatible destination instead of a local path
      bucket: "my-bucket"
      endpoint: "http://localhost:9000"
      access_key: "..."
      secret_key: "..."

  rabbitmq:                 # when type: rabbitmq
    host: localhost
    port: 5672
    user: guest
    password: guest
    queue: etl_results
    vhost: "/"

  kafka:                    # when type: kafka
    brokers: "localhost:9092"
    topic: etl_results
    packet_kb: 750          # packet size before compression, KB (see "Message size")
    batch_send: 10          # packets per produce request
    spool_dir: ""           # "" = os.TempDir()/tdtp-kafka-spool; a path makes the spool persistent
    mem_limit_mb: 0         # 0 = disk-spool (resumable); >0 = in-memory path with backpressure, no resumability
    compress_algo: "zstd"   # zstd (default) | none
    compress_level: 3       # zstd level

  xlsx:                     # when type: xlsx
    destination: "out/result.xlsx"
    sheet: "Sheet1"

# ─── SECURITY (for encryption: true) ──────────────────────────────────────────
security:
  mercury_url: "http://mercury:3000"  # xZMercury URL
  key_ttl_seconds: 86400              # key TTL in Redis (default 86400)
  mercury_timeout_ms: 5000            # request timeout (default 5000)
  recipient_resource: ""              # recipient queue/resource name, for the audit trail
  server_secret: ""                   # HMAC key for xZMercury responses; falls back to $MERCURY_SERVER_SECRET

# ─── RESULT LOG ───────────────────────────────────────────────────────────────
result_log:
  type: redis               # redis (empty = disabled)
  address: "127.0.0.1:6379"
  name: "PIPELINE_V001"     # Redis key/channel
  password: ""              # optional
  db: 0                     # Redis database index
  ttl: 3600                 # seconds

# ─── PERFORMANCE ──────────────────────────────────────────────────────────────
performance:
  batch_size: 10000
  parallel_sources: true    # load sources concurrently
  max_memory_mb: 2048
  fast: false                # global --fast: skip SpecialValues detection everywhere; ~5x faster GenerateReference

# ─── ERROR HANDLING ───────────────────────────────────────────────────────────
error_handling:
  on_source_error: "fail"        # fail | continue — what to do when a source still fails after retries (see below)
  on_transform_error: "fail"     # accepted, validated, not yet acted on
  on_output_error: "fail"        # accepted, validated, not yet acted on
  retry_attempts: 3              # total attempts per source load (1 = no retry), exponential backoff via pkg/retry
  retry_delay_seconds: 5         # initial delay between source-load retries (doubles each attempt)
```

**`on_source_error` plus source-load retries change what actually happens.**
Each source load is retried up to `retry_attempts` times (default 3, first
delay `retry_delay_seconds`, then exponential backoff — `pkg/retry`, the same
combination as `cmd/tdtpcli/production.go`'s circuit-breaker+retry pair, minus
the breaker). Only source loading is retried: it is side-effect free (pure
read), while repeating a transform or an output is not idempotent. Two source
types always get a single attempt: `tdtp-enc`, because its Mercury key is
burn-on-read (a retry after the key was taken reports `KeyBurnedError` — a
theft signal — instead of the real failure), and `tdtp`, a local file with
nothing transient to wait out. Note that every other error is retried,
permanent ones included: with the defaults a typo in `query` fails after
about 15 s of backoff, not at once. When the
attempts run out, `continue` skips the failed source and carries on with the
rest; `fail` (default) stops the pipeline — both are real, both are exercised
by tests. `on_transform_error` and `on_output_error` are parsed, defaulted,
and validated for their allowed values, but nothing in the pipeline runner
reads them at the point a transform or an output actually fails — such a
failure always stops the pipeline immediately, regardless of what these two
say. Filed as an open item in `TODO_NEXT.md`. `performance.timeout` is
not a real field at all — earlier revisions of this document described one
that was never implemented.

**Note the two spellings of the same field:** `output.tdtp.compression` and
`output.tdtp.compress` set the same thing (the loader folds `compress` into
`compression`); either works, but reading `compress` back after `SetDefaults`
runs will show `false` even when compression is on — read `compression`.

### Kafka: message size

Kafka rejects a produce request against `message.max.bytes`, and what it
measures is **the whole compressed record batch**, not the individual record.
Two consequences follow, and both have been hit in practice.

**The batch counts as one.** Ten packets of 270 KB are 2.7 MB in a single
request, and a broker with the default 1 MB limit rejects all ten — though any
one of them would have passed alone. The setting to reduce is `batch_send`, not
`packet_kb`.

**Compression does not always save you.** The client compresses with Snappy, and
ordinary tabular data shrinks about threefold, which is why this went unnoticed
for years. But the ratio belongs to the data: UUIDs, base64, ciphertext and
already-compressed fields do not shrink at all, and the same export is rejected
on them. Test against your data, not against the demo set.

**Recommended broker setting is 4 MB per message:**

```properties
message.max.bytes=4194304
replica.fetch.max.bytes=4194304   # must not be lower than message.max.bytes
```

Four megabytes cover a whole TDTP part (roughly 1.9 MB of uncompressed XML) even
when compression does nothing, and leave room for a batch of several small ones.

`replica.fetch.max.bytes` must rise with `message.max.bytes` and never sit below
it. Otherwise the leader accepts a message the replicas cannot fetch and the
partition goes under-replicated — invisible at replication factor 1, and a quiet
loss of fault tolerance on a real cluster.

Where broker settings cannot be changed — managed services such as Confluent
Cloud, Event Hubs and MSK keep the 1 MB default — reduce `packet_kb` and
`batch_send`. `tdtpcli` warns before exceeding the limit, and on rejection
prints the size of every packet in the batch.

### Source types

| type | DSN format | query |
|------|-----------|-------|
| `sqlite` | `path/to/db.sqlite` | SQL SELECT |
| `postgres` | `postgres://user:pass@host:5432/db?sslmode=disable` | SQL SELECT |
| `mssql` | `server=host;user id=sa;password=X;database=DB` | SQL SELECT |
| `mysql` | `user:pass@tcp(host:3306)/db?parseTime=true` | SQL SELECT |
| `tdtp` | `path/to/file.tdtp.xml` | not used |
| `tdtp-enc` | `path/to/file.tdtp.enc` | not used — needs `mercury_url` |
| `tdtp-s3` | `s3://bucket/key`, or just `key` with `s3.bucket` set | not used |
| `csv` | local file path; configure `csv.columns` | not used |

**NULL.** A NULL reaches the workspace as SQL NULL, and an empty string stays an
empty string. What counts as NULL depends on the source:

| Source | NULL is |
|---|---|
| `tdtp`, `tdtp-enc`, `tdtp-s3` | the field's NULL marker (declared, or `[NULL]` when none is declared) |
| database | the database's NULL; the text `[NULL]` stays text |
| `csv` | an empty cell or the word `NULL`; CSV has no other way to say it |

In a column that is not text, an empty value is NULL too, except from a `sqlite`
source: SQLite can store an empty string in any column, and it stays one. A NULL in
the result, including one made by the transform (an unmatched `LEFT JOIN`), is
written with the field's declared NULL marker; in XLSX it is a blank cell.
`field_masker` and `field_normalizer` leave NULL cells alone; `field_validator`
checks a NULL cell as an empty value, so `required` rejects it.

**SQLite source column types.** A column keeps its declared type (`DECIMAL`,
`BOOLEAN`, `DATE`, `DATETIME`, …), as in `--export`.

**DECIMAL in the workspace.** SQLite has no exact decimal type. Only whole
values can be held exactly:

| Column | Whole values | Fractional values |
|---|---|---|
| any `DECIMAL`, `sqlite` source | exact 64-bit integer, as in SQLite itself | a double |
| scale 0, precision over 15 (e.g. `DECIMAL(19,0)`), other sources | exact 64-bit integer | a double |
| any other `DECIMAL`, other sources | a double | a double |

**Known limitations.**

- A column that holds whole values exactly divides them like an integer: `5 / 2`
  is `2`. From a `sqlite` source this is every `DECIMAL` column, including money
  such as `DECIMAL(12,2)`, where `5.00` is stored as `5`; SQLite does the same.
  Write `amount / 2.0` or `CAST(amount AS REAL) / 2` for a fractional result.
  This also applies to expressions over it, such as `SUM(amount) / COUNT(*)`.
- `SUM` over an exact column stops with `integer overflow` when the total leaves
  the 64-bit range (about 9.2 × 10¹⁸). `TOTAL` returns an approximate sum
  instead.
- A whole number outside the 64-bit range, possible from `DECIMAL(20,0)` up, is
  rounded to a double.
- A double is exact to about 15 significant digits. Longer fractional values,
  such as `DECIMAL(30,6)`, are rounded in the pipeline result.
- In XLSX, a number with more than 15 significant digits is written as text, so
  Excel formulas such as `SUM` skip it.
- Computed columns (`SUM`, `COUNT`, `AVG`) of any source are typed `TEXT` in the
  result, so XLSX stores them as text.
- `DATETIME` values are held as text in the form `2026-08-21T14:38:11Z`. A
  literal written with a space (`seen > '2026-08-21 12:00:00'`) therefore compares
  wrongly within the same day. Write the literal with `T`, or wrap both sides in
  `datetime()`.

A `tdtp` source is loaded part by part: each part is read, inserted into the
workspace and released before the next one is read. The parts of a set are
described by the schema of the first one, so every part must have the same
fields in the same order, with the same names, types and subtypes. Parts may
declare different NULL markers (compact export chooses them per part): each part
is read with its own. Other special-value markers (NaN, infinity, "no date") may
differ only if the part holds no value the first part's markers would read
differently. Either mismatch, like any unreadable part, stops the pipeline
before the transform runs. The loaded tables stay in memory: on files of
1 M and 5 M rows × 10 columns the peak memory of `tdtpcli` was about 0.44 GB and
1.9 GB.

CSV cells enter the SQLite workspace as raw TEXT. Use `transform.sql` to check
business types and rules before casting; this preserves invalid input for a
single TDTP result with diagnostic columns. The reader supports quoted fields,
embedded newlines, UTF-8 (with optional BOM), and Windows-1251. Invalid CSV
structure, header mismatches, and invalid UTF-8 stop the source. See
the [practical CSV validation case](../examples/pfu-csv/README.md) for a
reproducible date-and-duration validation example.

---

## Masking the output

```yaml
processors:
  pre_export:
    - type: field_masker
      params:
        fields:                  # result column: pattern
          full_name: initials    # "Petrenko Ivan" -> "P*** I."
          tax_id: hash           # stable pseudonym
          phone: partial
```

Masking changes only what is written out. Sources, `transform.sql` (filters,
joins, aggregates, ordering) and the workspace see the full values. It applies to
every output type.

- A masked column is declared `TEXT`, because a mask is not a valid number, date
  or UUID. NULL cells stay NULL.
- Names are the result columns, exact case. A name missing from the result stops
  the export, so a typo cannot publish open data. `strict: false` under `params`
  skips missing names instead.
- Patterns: `partial`, `middle`, `stars`, `first2_last2`, `initials`, `hash`,
  `blank`.
- `hash` is HMAC-SHA256 keyed with `TDTP_MASK_SALT`. Without the variable the key
  is random for each run, and pseudonyms do not match between runs.
- Only listed columns are masked. Pipeline variables are recorded in the output
  packet as PipelineContext: do not pass personal data as `@name=value` to a
  masked pipeline.

---

## XLSX output limits

`output.type: xlsx` writes one worksheet, so the result has to fit Excel. A
result that does not is refused before any file is written:

| Limit | Value |
|---|---|
| data rows | 1 048 575 (plus the header row) |
| columns | 16 384 |
| characters in a cell | 32 767, counted as Excel does, in UTF-16 units: most emoji take two |

There is no splitting into several sheets or files. Narrow the result in
`transform.sql`, or write TDTP.

**Numbers Excel cannot hold exactly are written as text.** Excel keeps 15
significant digits. An integer past that, a `DECIMAL` with more significant
digits, and a number beyond ±9.99999999999999E+307 go into text cells with all
their digits. `SUM` and other numeric functions skip text cells. In a pipeline a
`DECIMAL` has already passed through the SQLite workspace as a floating-point
number, so precision beyond a double is lost before the export; `--to-xlsx` and
`--export-xlsx` do not go through the workspace.

A sheet name is adjusted to Excel's rules: at most 31 UTF-16 units, `: \ / ? * [ ]`
replaced by `_`, no apostrophe at either end, `History` becomes `History_`, a
blank name becomes `Sheet1`.

The whole sheet is built in memory. A run that wrote 1 048 575 rows of one
column peaked at about 0.74 GB; wide results will need more.

---

## Workspace cache

A pipeline that reads the same TDTP files again and again can keep the loaded
workspace between runs: the SQLite database with its tables and indexes,
compressed with zstd level 3. A later run restores it into memory and skips
parsing, inserting and index building.

```yaml
workspace:
  type: sqlite
  mode: ":memory:"
  cache:
    path: "cache/report.wscache.zst"
    indexes:
      - table: users
        columns: [Email]
      - table: users
        columns: [City, Balance]
```

**Only `type: tdtp` sources.** A database cannot be checked for changes by
hashing, and caching decrypted (`tdtp-enc`) or downloaded (`tdtp-s3`) data is
not supported. A config with any other source type is rejected.

**When the cache is rebuilt.** The key covers the content of every source file
(all parts of a multi-part set), the source settings, the index list and the
`tdtpcli` executable itself. A change in any of them loads the sources again
and replaces the cache. File size and modification time are not trusted: the
content is hashed on every run. Changing only `transform` or `output` keeps the
cache.

**Failures.** A damaged or unreadable cache prints a warning, and the pipeline
loads the sources as if there were no cache. A cache that cannot be written
also only warns. `path` is never overwritten if it holds a file that is not a
workspace cache. An index naming an unknown column fails the pipeline.

**The cache holds the source data unencrypted** (compression is not
protection). A matching key proves which inputs the cache was built from, not
that nobody edited it: keep it in a directory you trust as much as the sources.
While restoring, an uncompressed copy of the database is written to a private
temporary directory next to `path` and removed afterwards; a process killed at
that moment leaves a `.tdtp-wscache-*` directory behind. Saving normally writes
no uncompressed copy, except for a database too large to copy in memory (about
2 GB). Saving also needs memory for a second copy of the database.

**Is it worth it?** Measured on one source of 1 M rows × 10 columns (85 parts,
zstd) with three indexes, i7-7700, `GROUP BY`, whole `tdtpcli` process, three
runs each:

| Run | Time |
|---|---|
| no cache | 4.6–5.5 s |
| first run, builds and saves the cache | 10.1–10.2 s |
| later runs | 1.7–1.9 s |

The cache file was 83 MB. Here the first run's extra cost is repaid by the
second or third repeat; other data and queries will differ.

**Choose indexes by measuring.** An index speeds up selective filters and
joins, and can slow down a query that selects a large share of a table: on the
same data an aggregate over 35 % of the rows took twice as long through an index
as with a full scan. `EXPLAIN QUERY PLAN` shows that an index is used, not that
the query got faster.

---

## Pipeline variables

Variables make a pipeline parametric: one YAML file, many runs with different
filters — department, period, object code and so on.

### Passing them

```bash
# One variable
./tdtpcli.exe --pipeline report.yaml @dept=97-256

# Quotes around the value are stripped automatically — equivalent
./tdtpcli.exe --pipeline report.yaml @dept="97-256"

# Several
./tdtpcli.exe --pipeline report.yaml @dept=97-256 @date_from=2025-01-01 @date_to=2025-12-31
```

### Using them in YAML

| Context | Pattern | Example |
|---------|---------|---------|
| SQL — string literal | `'@name'` | `WHERE dept = '@dept'` |
| SQL — numeric or bare | `@name` | `WHERE year = @year` |
| YAML fields | `{{name}}` | `destination: "out/dept_{{dept}}.tdtp.xml"` |

The same variable may be used in both contexts at once.

### Fields that accept substitution

- `sources[].query` — source SQL (`'@name'` and `@name`)
- `sources[].dsn` — connection string (`{{name}}`)
- `transform.sql` — transformation SQL (`'@name'` and `@name`)
- `description` — pipeline description (`{{name}}`)
- `output.tdtp.destination` — output path (`{{name}}`)
- `output.xlsx.destination` — XLSX path (`{{name}}`)
- `output.fallback.tdtp.destination` — fallback chain (`{{name}}`)

### Validation

- Declared in the config (`'@dept'` or `{{dept}}`) but **not passed** on the CLI → **error**, the pipeline does not start.
- Passed on the CLI but **not used** in the config → **warning**, the pipeline continues.

### Safety

Substitution happens **before** the SQL validator, so injection attempts through
a variable value are blocked by the existing validator (`SELECT`/`WITH` only in
safe mode). Inside string literals (`'@name'`) single quotes in the value are
escaped automatically (`'` → `''`).

### Example: a departmental report over a period

```yaml
name: "dept-staff-hiredate"
description: "Department {{dept}} roster, {{date_from}} - {{date_to}}"
version: "1.0"

sources:
  - name: data
    type: mssql
    dsn: "server=sql-srv1;database=ZTR;trusted_connection=yes"
    query: |
      SELECT
          s.[ТабНомер],
          s.[ФИО],
          s.[ПолнаяДолжність],
          CONVERT(varchar(10), eh.[Employment Date], 104) AS ДатаПриема
      FROM dbo.vw_ActiveStaff s
      JOIN [ZTR$Employment History] eh
          ON eh.[Employee No_] = s.[КодСотрудника]
         AND eh.[Termination Date] = '1753-01-01'
      WHERE s.[КодПодразділення] = '@dept'
        AND eh.[Employment Date] >= '@date_from'
        AND eh.[Employment Date] <= '@date_to'
        AND s.[ТипЗанятості] = 1
      ORDER BY s.[ФИО]

workspace:
  type: sqlite
  mode: memory

transform:
  sql: SELECT * FROM data

output:
  type: tdtp
  tdtp:
    destination: "pipelines/out/dept_{{dept}}_{{date_from}}_{{date_to}}.tdtp.xml"
    compress: true
    compress_level: 3
```

> The Cyrillic identifiers above are deliberate: they are the real column names
> in the system this example came from, and renaming them would leave an example
> that does not run. Non-ASCII identifiers work wherever the underlying database
> supports them.

```bash
./tdtpcli.exe --pipeline pipelines/dept_staff_hiredate.yaml \
  @dept=97-256 @date_from=2025-01-01 @date_to=2025-12-31
```

Output on start:

```
Pipeline: dept-staff-hiredate
   Department 97-256 roster, 2025-01-01 - 2025-12-31
   Version: 1.0
   Mode: 🔒 SAFE (READ-ONLY: SELECT/WITH only)
   Variables: @date_from=2025-01-01, @date_to=2025-12-31, @dept=97-256
   Sources: 1
   ...
```

The result lands in `pipelines/out/dept_97-256_2025-01-01_2025-12-31.tdtp.xml`.

---

## Scenario 1: two TDTP sources, joined

**Goal:** join two TDTP files (employees and departments), compute salary
statistics per department, write a new TDTP file.

**Inputs:**
- `employees.tdtp.xml` — 10 records (employee_id, full_name, department_id, salary, …)
- `departments.tdtp.xml` — 4 records (department_id, department_name, …)

**`pipeline-basic.yaml`:**

```yaml
name: "employee-dept-report"
version: "1.0"
description: "Salary report by department"

sources:
  - name: employees
    type: tdtp
    dsn: "examples/encryption-test/employees.tdtp.xml"

  - name: departments
    type: tdtp
    dsn: "examples/encryption-test/departments.tdtp.xml"

workspace:
  type: sqlite
  mode: ":memory:"

transform:
  result_table: "dept_salary_report"
  sql: |
    SELECT
      d.department_name,
      COUNT(e.employee_id)    AS headcount,
      ROUND(AVG(e.salary), 2) AS avg_salary,
      SUM(e.salary)           AS total_salary,
      MIN(e.salary)           AS min_salary,
      MAX(e.salary)           AS max_salary
    FROM employees e
    JOIN departments d ON e.department_id = d.department_id
    WHERE e.is_active = 1
    GROUP BY d.department_id, d.department_name
    ORDER BY total_salary DESC

output:
  type: tdtp
  tdtp:
    destination: "out/dept_salary_report.xml"

error_handling:
  on_source_error: "fail"
```

**Run:**
```bash
mkdir -p out
./tdtpcli --pipeline pipeline-basic.yaml
```

**Result** (`out/dept_salary_report.xml`):
```xml
<DataPacket protocol="TDTP" version="1.0">
  <Header>
    <Type>reference</Type>
    <TableName>dept_salary_report</TableName>
    ...
  </Header>
  <Schema>
    <Field name="department_name" type="TEXT"></Field>
    <Field name="headcount"       type="INTEGER"></Field>
    <Field name="avg_salary"      type="REAL"></Field>
    <Field name="total_salary"    type="REAL"></Field>
    <Field name="min_salary"      type="REAL"></Field>
    <Field name="max_salary"      type="REAL"></Field>
  </Schema>
  <Data>
    <R>Engineering|5|98000.00|490000|70000|120000</R>
    <R>Product|2|101000.00|202000|92000|110000</R>
    <R>Finance|1|88000.00|88000|88000|88000</R>
    <R>Human Resources|1|75000.00|75000|75000|75000</R>
  </Data>
</DataPacket>
```

---

## Scenario 2: PostgreSQL to TDTP

**Goal:** export orders from PostgreSQL, keep the active ones, write a TDTP file.

**`pipeline-pg-orders.yaml`:**

```yaml
name: "active-orders-export"
version: "1.0"

sources:
  - name: orders
    type: postgres
    dsn: "postgres://user:password@localhost:5432/shop_db?sslmode=disable"
    query: |
      SELECT
        order_id,
        customer_id,
        order_date,
        total_amount,
        status
      FROM orders
      WHERE status IN ('pending', 'processing')
        AND order_date >= NOW() - INTERVAL '30 days'
      ORDER BY order_date DESC

  - name: customers
    type: postgres
    dsn: "postgres://user:password@localhost:5432/shop_db?sslmode=disable"
    query: |
      SELECT customer_id, name, email, city
      FROM customers
      WHERE active = true

workspace:
  type: sqlite
  mode: ":memory:"

transform:
  result_table: "active_orders_with_customers"
  sql: |
    SELECT
      o.order_id,
      o.order_date,
      o.total_amount,
      o.status,
      c.name     AS customer_name,
      c.email    AS customer_email,
      c.city
    FROM orders o
    JOIN customers c ON o.customer_id = c.customer_id
    ORDER BY o.total_amount DESC
    LIMIT 500

output:
  type: tdtp
  tdtp:
    destination: "out/active_orders.xml"
    compression: true     # zstd, for large files

performance:
  parallel_sources: true  # load both tables at once
  timeout: 120
```

**Run:**
```bash
./tdtpcli --pipeline pipeline-pg-orders.yaml
```

**Sources from different database engines** need nothing special: give each one
its own `type` and `dsn`. The workspace joins them regardless of where they came
from.

---

## Scenario 3: encrypted output through xZMercury

**Goal:** export confidential data (salaries), encrypt it with AES-256-GCM
through xZMercury, write `.tdtp.enc`.

### Step 1: start the xZMercury mock

```bash
go run ./cmd/xzmercury-mock/ --addr :3000 --secret dev-secret
# or with Docker:
# docker run -p 3000:3000 -e MERCURY_SERVER_SECRET=dev-secret xzmercury-mock
```

### Step 2: set the shared secret

```bash
export MERCURY_SERVER_SECRET=dev-secret
```

### Step 3: write `pipeline-enc.yaml`

```yaml
name: "employee-dept-report-encrypted"
version: "1.0"
description: "Salary report — AES-256-GCM through xZMercury"

sources:
  - name: employees
    type: tdtp
    dsn: "examples/encryption-test/employees.tdtp.xml"

  - name: departments
    type: tdtp
    dsn: "examples/encryption-test/departments.tdtp.xml"

workspace:
  type: sqlite
  mode: ":memory:"

transform:
  result_table: "dept_salary_report"
  sql: |
    SELECT
      d.department_name,
      COUNT(e.employee_id) AS headcount,
      SUM(e.salary)        AS total_salary
    FROM employees e
    JOIN departments d ON e.department_id = d.department_id
    WHERE e.is_active = 1
    GROUP BY d.department_id, d.department_name

output:
  type: tdtp
  tdtp:
    destination: "out/dept_salary_report.tdtp.enc"
    encryption: true          # AES-256-GCM through xZMercury

security:
  mercury_url: "http://localhost:3000"
  key_ttl_seconds: 86400
  mercury_timeout_ms: 5000

result_log:
  type: redis
  address: "127.0.0.1:6379"
  name: "EMP_DEPT_RPT_V001"
  ttl: 3600
```

### Step 4: run it

```bash
./tdtpcli --pipeline pipeline-enc.yaml
```

**Output:**
```
Pipeline: employee-dept-report-encrypted
   Version: 1.0
   Mode: SAFE (READ-ONLY: SELECT/WITH only)
   Sources: 2
   Workspace: sqlite (:memory:)
   Output: tdtp [ENC: xZMercury]

Starting ETL pipeline execution...

ETL Pipeline completed successfully!
   Duration: 0.54s
   Sources loaded: 2
   Rows loaded: 14
   Rows exported: 4
   Package UUID: 550e8400-e29b-41d4-a716-446655440000
```

### Alternative: `--enc-dev`, without xZMercury

Development builds accept `--enc-dev`, which generates the key locally:

```bash
./tdtpcli --pipeline pipeline-enc.yaml --enc-dev
```

Useful for development and CI with no xZMercury deployed. The flag does not
exist in a production build (`-tags production`).

### `--enc`: turning encryption on from the CLI

Encryption can be enabled without editing the YAML — in CI/CD, for instance:

```bash
./tdtpcli --pipeline pipeline-basic.yaml --enc
# equivalent to output.tdtp.encryption: true
# still requires the security.mercury_url section in the YAML
```

---

## Scenario 4: Redis orchestration

**Goal:** several pipelines run in parallel and an orchestrator follows their
status through Redis.

**`pipeline-with-resultlog.yaml`:**

```yaml
name: "daily-summary-v2"
version: "2.1"

sources:
  - name: sales
    type: postgres
    dsn: "postgres://user:pass@db:5432/warehouse"
    query: "SELECT * FROM daily_sales WHERE sale_date = CURRENT_DATE"

workspace:
  type: sqlite
  mode: ":memory:"

transform:
  sql: |
    SELECT
      region,
      SUM(amount) AS total_sales,
      COUNT(*)    AS orders_count
    FROM sales
    GROUP BY region

output:
  type: tdtp
  tdtp:
    destination: "out/daily_summary.xml"

result_log:
  type: redis
  address: "redis:6379"
  name: "DAILY_SUMMARY_V2"   # Redis key
  password: "redispass"
  db: 0
  ttl: 7200                  # 2 hours
```

**Run:**
```bash
./tdtpcli --pipeline pipeline-with-resultlog.yaml
```

**What lands in Redis when it finishes:**

```json
{
  "pipeline":      "daily-summary-v2",
  "status":        "success",
  "started_at":    "2026-02-26T10:00:00Z",
  "finished_at":   "2026-02-26T10:00:05Z",
  "duration":      "5.12s",
  "sources_loaded": 1,
  "rows_loaded":   1500,
  "rows_exported": 8,
  "package_uuid":  ""
}
```

**Statuses:**
- `success` — finished with no errors
- `failed` — finished with an error
- `completed_with_errors` — finished, but xZMercury was unreachable and an error packet was written

**Reading the status from Python:**

```python
import redis, json

r = redis.Redis(host='redis', port=6379, password='redispass')
result = json.loads(r.get('pipeline:DAILY_SUMMARY_V2'))
print(result['status'])        # "success"
print(result['package_uuid'])  # UUID for decryption, when encryption: true
```

**If Redis is down**, the pipeline logs a warning and exits 0. A missing result
log is not treated as a failure.

---

## Scenario 5: graceful degradation

**Goal:** understand what happens when xZMercury is unreachable.

**Condition:** `encryption: true`, xZMercury down.

**Behaviour:**

1. Data is loaded and the SQL transformation runs — all normal
2. `POST /api/keys/bind` gets connection refused, or times out
3. Unencrypted data is **not written**
4. An `error` packet goes to the destination (`Type=error`, table `tdtp_errors`)
5. The result log records `completed_with_errors` with a `package_uuid`
6. The pipeline exits **0**

**Output:**
```
Pipeline: employee-dept-report-encrypted
   ...
Starting ETL pipeline execution...

WARNING: Encryption degraded: bind key: MERCURY_UNAVAILABLE: connect: connection refused
   Error packet written to output. Pipeline completed with errors (exit 0).
```

**What the destination contains** (`out/dept_salary_report.tdtp.enc`):

```xml
<?xml version="1.0" encoding="UTF-8"?>
<DataPacket protocol="TDTP" version="1.0">
  <Header>
    <Type>error</Type>
    <TableName>tdtp_errors</TableName>
    <MessageID>ERR-2026-a1b2c3d4-P1</MessageID>
    ...
  </Header>
  <Schema>
    <Field name="package_uuid"  type="TEXT" length="36" key="true"></Field>
    <Field name="pipeline"      type="TEXT" length="255"></Field>
    <Field name="error_code"    type="TEXT" length="64"></Field>
    <Field name="error_message" type="TEXT" length="1000"></Field>
    <Field name="created_at"    type="TIMESTAMP" timezone="UTC"></Field>
  </Schema>
  <Data>
    <R>550e8400-...|employee-dept-report-encrypted|MERCURY_UNAVAILABLE|connect: connection refused|2026-02-26T10:00:00Z</R>
  </Data>
</DataPacket>
```

A **downstream consumer** receives an ordinary TDTP packet, and can:
- insert the row into a `tdtp_errors` table
- tell the orchestrator a retry is needed
- carry on — an `error` packet has the same Schema-plus-Data structure as any other

**Error codes:**

| Code | Situation |
|------|-----------|
| `MERCURY_UNAVAILABLE` | connection refused, timeout |
| `MERCURY_ERROR` | HTTP 5xx from xZMercury |
| `HMAC_VERIFICATION_FAILED` | signature mismatch — wrong `MERCURY_SERVER_SECRET` |
| `KEY_BIND_REJECTED` | HTTP 403 (not permitted) or 429 (rate limited) |

---

## Pipeline CLI flags

```
--pipeline <file>     Path to the YAML configuration
--unsafe              Allow any SQL (requires admin; use sudo)
--enc                 Override: set output.tdtp.encryption=true (v1.5 section-level)
--enc13               Override: same, but the legacy v1.3 whole-blob format
--enc-dev             Dev mode: local key (non-production builds only)
--mask <fields>       Mask sensitive fields, comma-separated (email,phone,card)
--validate <file>     Validate fields against a YAML rules file
--normalize <file>    Normalize fields against a YAML rules file
```

**Precedence:**
- `--enc` and `--enc-dev` **override** `output.tdtp.encryption` in the YAML
- `encryption: true` in the YAML behaves exactly like `--enc`
- `--enc` without `security.mercury_url` in the YAML is a configuration error

**Production build:**
```bash
# Excludes --enc-dev, DevClient, and every other dev-only path
go build -tags production -o tdtpcli ./cmd/tdtpcli/
```

---

## Exit codes

| Code | Situation |
|------|-----------|
| 0 | Pipeline succeeded |
| 0 | `completed_with_errors` — Mercury unreachable, error packet written |
| 1 | Configuration, SQL validation, source or export failure |
| 1 | Unsafe mode without admin rights |
