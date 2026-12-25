# Changelog

All notable changes to tdtp-framework are documented in this file.

## [Unreleased]

### Fixed

- PostgreSQL: a table with an array column can be exported and loaded back.
  Without a `uuid`, `json` or `jsonb` column next to it the export failed with
  `U+0000 at offset 0, which XML 1.0 does not allow`; with one, the array was
  written as a JSON list and import refused it with `malformed array literal`.
  An array is now written as the specification describes it, a PostgreSQL
  literal with `subtype="array"`, dimensions and bounds included.
- PostgreSQL: ranges, `interval`, bit strings and geometry are written in
  PostgreSQL's own text form. They failed or came out as the fields of a Go
  structure, depending on the other columns of the table.

- PostgreSQL: a packet can be loaded into a table with generated columns. The
  import wrote them like any other column and PostgreSQL refused with `cannot
  insert a non-DEFAULT value into column` (SQLSTATE 428C9). `GENERATED ALWAYS
  AS (...) STORED` columns are now left to the server; for `GENERATED ALWAYS AS
  IDENTITY` the value from the packet is kept.

### Changed

- **The text of an array in a packet changes from `["a","b"]` to `{a,b}`.**
  Code that parsed the JSON list has to be adjusted. Readers of any version
  load the new form into PostgreSQL; files written before keep the old form and
  have to be exported again to be loaded back.

## [1.28.1] - 2026-12-21

### Changed

- A packet whose `compression` is an unknown variant of zstd or kanzi (for
  example a future `zstd-col-delta-v2`) is now refused up front with
  `compression "…" is not supported by this reader … the packet was written by
  a newer tdtp version, upgrade the reader`, in `--import`, `--test`, `--stream`
  and `tdtpcli_v2`. Before, it went to the plain codec and failed with a
  message that did not name the cause. Readers 1.28.0 and older keep the old
  message.

### Fixed

- `tdtp-validate --stamp-integrity` now stamps files exported with
  `--column-delta` (`compression` ending in `-col-delta-v1`, Zstd or Kanzi).
  It re-encodes the column deltas and compresses them with the base codec.
  In 1.28.0 it passed the suffixed name to the compressor, which fell back to
  plain Zstd, so re-validation rejected the result and no file was written.

### Removed

- The `SLSA Go releaser` workflow. It was the unconfigured GitHub template
  (no `.slsa-goreleaser.yml`, Go 1.17, slsa-github-generator v1.4.0) and
  failed on every tag since 1.8.1, the last ones because GitHub refuses its
  deprecated `actions/upload-artifact` v3. Release files are published by the
  `Release` workflow, which is unchanged.

## [1.28.0] - 2026-12-18

### Added — optional delta preprocessing for compressed columnar exports

- `tdtpcli --export … --columnar --compress --column-delta` can store
  differences between consecutive signed integers before Zstd or Kanzi.
  Off by default; each part keeps the ordinary encoding unless the delta
  candidate is smaller after compression.
- **Minimum reader version: 1.28.0**, for `tdtpcli`, `tdtpcli_v2` and
  `libtdtp` alike. Update readers before enabling the flag on exporters. Only
  packets that actually selected the new encoding (`compression` ending in
  `-col-delta-v1`) require the update; row-major exports and the TDTP root
  protocol version are unchanged. An older reader refuses such a packet and
  never returns wrong values, but its message does not name the cause: 1.27.x
  says `columnar layout: 7 column(s) in Data, 6 field(s) in Schema` for zstd
  and `failed to decompress zstd: invalid input: magic number mismatch` for
  kanzi.
- Date and time columns (`DATE`, `DATETIME`, `TIMESTAMP`) are stored as numbers
  too (mode `2`): days or fractions of a second since 1970 with the same
  differences, only when every value prints back byte for byte. On 50 000
  timestamped events this saved a further 17–35% on top of the integer delta
  (zstd and kanzi). The writer compares the packet with and without it.
  A field that declares a NULL marker may hold it: the cell is stored as the
  token `N` and the next difference counts from the last real value. On the
  one-million-row benchmark this took the zstd export from 47.9 MB to 45.6 MB
  (the nullable `LastLoginAt` column had stayed as text).
- `tdtpcli_v2 export` takes the same flag; a test now compares every flag v1
  reads per command against its v2 counterpart.
- See [when to use it and how to test it](docs/USER_GUIDE.md#delta-preprocessing-for-columnar-exports).

## [1.27.1] - 2026-12-16

### Fixed — a misspelt masked field published open data

A `field_masker` field, or a `--mask` name, that was not in the data was skipped
and the run succeeded. It now fails the run. In a pipeline, `strict: false` keeps
the old behaviour; `mask` rules from the config file are unchanged.

### Fixed — masked columns kept their type in pipeline output

A pipeline `field_masker` on an `INTEGER`, `DECIMAL`, `DATE` or `UUID` column left
that type in the schema, so the packet did not match its own values. Masked
columns are now `TEXT`, as with `--export --mask`.

### Added — mask patterns `initials`, `hash`, `blank`

`hash` is keyed with `TDTP_MASK_SALT`.

## [1.27.0] - 2026-11-30

### Fixed — pipelines compared SQLite-source columns as text

**Check reports built from a `sqlite` source.** Its `DECIMAL`, `NUMERIC`,
`BOOLEAN`, `DATE` and `DATETIME` columns reached the workspace as `TEXT`. With
the amounts 1500.25, 2 and 100, `MAX(amount)` returned 2, `amount > 50` matched
nothing and `ORDER BY amount` sorted alphabetically. They now keep their
declared types, as in `--export`.

What changes in the output of a `sqlite` source:

- the schema declares those types instead of `TEXT`; a renamed `DECIMAL` column
  has no precision or scale;
- a `DECIMAL` column behaves as in SQLite: whole values stay exact at any scale
  and **divide like integers** (`5 / 2` is `2`; write `/ 2.0`);
- an empty string stays an empty string in a column of any type;
- a `DATE` is written as `1990-05-15`, no longer as `1990-05-15T00:00:00Z`, and
  a `DATETIME` as `2026-08-21 14:38:11.527`, as other sources already were.

Fixed for every source along the way:

- a date-time kept no fraction of a second in the pipeline result;
- a `BOOLEAN` value other than 1/0/true/false became false; it now stays as is.
- an integer `DECIMAL` with more than 15 digits was rounded: 9007199254740993
  came out as 9007199254740992. It is now exact. **From other sources such a
  column divides like an integer** too, and `SUM` past 64 bits stops with
  `integer overflow`. Fractional values are still doubles; see "Known
  limitations" in `docs/ETL_PIPELINE.md`.

### Fixed — pipelines computed wrong results over NULL

**Check reports built over columns that can be empty.** The workspace took only
`""` and the word `NULL` for NULL. A database NULL was stored as a one-byte text,
a TDTP NULL as the text `[NULL]`, and an empty string became NULL. `AVG`,
`COUNT(column)`, `IS NULL`, `COALESCE`, comparisons, `MIN`/`MAX` and joins on
such columns were silently wrong; a NULL `BOOLEAN` from a TDTP source became
false. In XLSX output a database NULL showed as `U+FFFD`. The condition dates
from the first version of the pipeline.

Seen on PostgreSQL and SQLite: with one NULL and one empty string in five rows,
`COUNT(qty)` returned 5 instead of 4.

What changes:

- NULL is NULL and `""` is `""`. The text `NULL` from a database or a TDTP file
  stays text. CSV reads empty cells and `NULL` as NULL, as before.
- A NULL made by the transform is written as NULL, not as an empty string.
  `tdtpserve` views mark it the same way.
- `field_masker` and `field_normalizer`, and `--mask`, no longer rewrite NULL
  cells: a masked NULL turned into asterisks.
- `field_validator`, and `--validate`, treat a NULL cell as an empty value, so
  `required` rejects NULL. Before, a NULL marked by the source passed it.
- Parts of a multi-part set may use different NULL markers; each is read with
  its own.

Computed columns are still typed `TEXT` for every source.

### Security — `pre_export` processors were skipped on some outputs

Masking, normalizing and validation from `processors.pre_export` were applied by
the TDTP writer, the Kafka spool and broker streaming only. **A batch delivery to
RabbitMQ, or to Kafka without `packet_kb`, `spool_dir` and `mem_limit_mb`, sent
the rows unprocessed.** Brokers are delivered in batch when `output.fallback` is
configured. The chain now runs once, before the output is chosen, so every
channel gets processed rows and a fallback does not apply it a second time.

If such a pipeline used `pre_export` masking with a fallback, check what was
delivered to the broker.

### Fixed — pipeline XLSX output, and Excel limits

- `output.type: xlsx` failed with `unsupported output type: xlsx`: the
  exporter's own config check did not know the type.
- A `DECIMAL` with more than 15 significant digits was rounded on the way into a
  number cell (`9007199254740993` became `…992`), in `--to-xlsx` and
  `--export-xlsx` too. It is now written as text.
- The cell limit counted characters, not UTF-16 units: a cell of 20 000 emoji
  was accepted and Excel 2010 refused to open the file.
- Numbers beyond Excel's range are written as text.
- Sheet names with an apostrophe at either end, `History`, blank names and long
  names with emoji are adjusted to Excel's rules.

### Changed — pipelines load TDTP files part by part

A `type: tdtp` source used to be merged into one packet before loading. Each
part is now inserted into the workspace and released. Peak memory of the
`tdtpcli` process on one source of 10 columns fell from about 1.0–1.1 GB to
0.44–0.50 GB on 1 M rows and from 4.8–5.3 GB to 1.9–2.2 GB on 5 M rows, with
about the same run time and identical output. Several TDTP sources are now read
one after another, not in parallel.

**A set whose parts disagree is now refused.** Rows were taken by position under
the first part's schema without any check. A part with a different number,
order, name, type or subtype of fields now fails the pipeline, and so does one
whose special-value markers differ from the first part's while it contains a
value they would read differently.

### Changed — in-memory filtering runs in parallel

The TDTQL filter (`--where` on TDTP files, the adapters' in-memory fallback,
`pkg/tdtpjson`, the Python bindings) splits 512 rows or more across
`GOMAXPROCS` goroutines. Row order, filter statistics and the reported error
(that of the first bad row) are unchanged. On 1 M rows, i7-7700, filtering
alone got 2.3–3.1× faster; below 512 rows nothing changes.

### Added — pipeline workspace cache (`workspace.cache`)

For pipelines whose sources are all local TDTP files, the loaded workspace —
SQLite tables plus the indexes listed in `workspace.cache.indexes` — can be
saved between runs, compressed with zstd level 3, and restored into memory. The
cache is keyed by the content of every source file, the source settings, the
index list and the executable. It holds the data unencrypted. Off unless
configured. On 1 M rows with three indexes a `GROUP BY` pipeline took
1.7–1.9 s from the cache against 4.6–5.5 s without it; the run that builds the
cache took about 10 s. See `docs/ETL_PIPELINE.md`.

### Changed — faster in-memory `ORDER BY`

- The TDTQL sorter parses each sort value once instead of on every comparison.
  With `LIMIT` (and `OFFSET` or tail mode) covering less than half of the rows
  it selects them with a heap instead of sorting everything; columns holding
  values that do not parse still get the full sort. Row order is unchanged. On
  66k rows by one REAL column: 200 ms → 31 ms, and 2.8 ms with `LIMIT 1000`.
- The SQLite `*_InMemory` benchmarks now follow the real fallback path (read,
  filter and sort, build packets). They used to include a test-only row parser
  that took more than half of the measured time.

## [1.26.7] - 2026-11-10

### Fixed — masking and TDTP row escaping

- `--mask` works on runes, not bytes. Cyrillic (and any non-ASCII) values were
  cut in the middle of a UTF-8 sequence (`Іван` → `Ð***½`); `first2_last2` and
  `middle` also changed the length of the value. Both now keep it.
- A masked column is retyped to `TEXT` in the packet schema (length, precision,
  scale, timezone and subtype cleared). A mask such as `3***8` is not an
  INTEGER, DATE or UUID, and can be longer than the original `VARCHAR(n)`.
- `--sync` took the maximum of the tracking field with `strings.Split(row, "|")`;
  an escaped `\|` in an earlier column shifted the index. It now uses the
  packet parser.
- `FromXLSX` joined cells with a bare `|`, so a cell holding `|`, `\` or a
  line break broke the row. Rows are now escaped like every other writer
  (`packet.JoinRowEscaped`), symmetric with `ToXLSX`.

### Added — orchestrator job events (outbox; `log`, webhook and RabbitMQ sinks)

The orchestrator publishes `job.started` and `job.finished` for each job, to
the sinks named in an events file (`--events events.yaml`). Without the flag
nothing changes: no sinks, no outbox rows.

Each event is written to an `outbox` table in the same transaction as the job
state it describes, so a finished job cannot exist without its event. A
dispatcher delivers pending rows with backoff; after `max_attempts` a row is
dead and kept, not dropped. Delivery is at-least-once; order is kept per job
and sink. The job log is never part of an event.

Webhook sink: a POST per event, signed with HMAC-SHA256 over
`timestamp + "." + body` (`X-TDTP-Signature`), with `X-TDTP-Event-ID` and
`X-TDTP-Timestamp`. The secret comes from an environment variable, never a
literal; redirects are not followed; plain http only for localhost with
`allow_insecure_http`.

Admin routes: `GET /events/sinks` (totals per sink, no URL),
`GET /events/outbox?status=&sink=&limit=`, and
`POST /events/outbox/{id}/retry`, which moves a dead event back to pending.

Metrics: `orchestrator_events_sent_total{sink,type}`,
`orchestrator_events_failed_total{sink,class}`, `orchestrator_outbox_pending`,
`orchestrator_outbox_dead`.

Also: a job's status, its artifact hash and its schedule's `last_status` are
now written in one transaction. Before, a crash between the status update and
the schedule update could leave them disagreeing.

RabbitMQ sink: publishes to an exchange the administrator declared, with
publisher confirms; an event counts as sent only once a queue has taken it.
An unroutable event is retried until a queue is bound, then delivered.
It never declares anything (`publish_only`), and it reconnects after a lost
connection. Credentials come from environment variables only.

`pkg/brokers` gains the pieces the sink needs, all opt-in: `publisher_confirms`
and `publish_only` on `brokers.Config`, `PublishWith` for a publish with an
explicit route and message id, and `ErrorClass` for a broker error's failure
class. Existing callers of `Send` see no change.

### Added — orchestrator endpoint inventory

`orchestrator --inventory-once` probes every endpoint the scenarios depend on
(databases, files, S3 objects and buckets, RabbitMQ queues, Kafka, Redis) and
prints the result; it exits 1 if any endpoint is degraded. `--inventory-interval`
runs it while serving. Probes only connect, stat, HEAD or passively declare: they
create and write nothing, and they never run a scenario.

Admins see every endpoint with its class, through `GET /inventory`, and can start
a run with `POST /inventory/run` (the TTL applies). A consumer sees one word per
scenario, through `GET /scenarios/{name}/inventory`, and no host. Each run is kept,
so "unreachable since when" can be answered; runs older than 30 days are pruned.

An endpoint's key carries no credentials. Two scenarios that reach the same
endpoint with different credentials are probed separately, and the second key
gets a ` #2` suffix. A probe error's text goes to the log; the snapshot keeps only
its class (`auth`, `network`, `timeout`, `not_found`, `permission`, `config`,
`other`).

### Fixed — multipart compact preserves empty strings and supports parallel export

Compact now copies each part's field definitions before changing names or
fixed flags. Generated parts shared that slice: one part could rename a field
or mark it fixed in every other part. A later part containing `Sales, ""`
then came back as `Sales, Sales`, or failed the tail check. Excluding a field
with empty values now clears an existing fixed flag too, and `_`-prefixed
selectors keep matching after a rename.

Parallel file/S3 export also shared an unprotected compact warning map.
Concurrent exclusions could terminate the export with `concurrent map writes`.
Warning deduplication is now locked, while packet transformations run in
parallel. Each excluded field is reported once per export.

### Fixed — literal `[NULL]` survives even when a column has no SQL NULL

Special-value detection now declares a collision-free NULL marker for raw text
containing `[NULL]`, even without a NULL sentinel. Previously it left the
marker undeclared, so JSON, XLSX and database import interpreted that text as
NULL. Already declared markers and other schema metadata are preserved during
regeneration; readers still accept legacy undeclared NULL markers.

Regressions cover actual multipart generation and parallel file export/import,
tail, integrity, zstd/kanzi, JSON/CSV/XLSX, TDTQL NULL filters, and live
PostgreSQL/MySQL/MSSQL/Oracle round trips. Focused concurrency tests run clean
under `-race`; the warning test reproduced the original runtime crash.

## [1.26.6] - 2026-10-10

### Fixed — `IS NULL` on a packet file returned the opposite rows

In a packet NULL is the field's marker (`[NULL]`, or `[NULL1]` where the
column also holds that text). The in-memory TDTQL filter — `--where` on
`--to-json`, `--to-csv`, merge and every other command that filters a packet
file, plus the export fallback when SQL pushdown fails — compared against
`""` and the adapters' 0x00 sentinel only. So `note IS NULL` skipped every
NULL and returned the rows with an empty string; `IS NOT NULL` the reverse.

It now uses the field's marker (`packet.NullMarkerOf`: the declared one, or
the legacy `[NULL]` older writers used undeclared) and still the sentinel for
rows straight from an adapter. `""` counts as NULL only where it cannot be a
value: in a field that declares no marker (older packets, `--fast`) or in a
non-text field. Where a marker is declared, `""` in a TEXT field is a real
empty string, as the spec says. SQL pushdown was never affected — the
database evaluates `IS NULL` there.

### Fixed — MySQL could not import its own export of a TEXT column

A TEXT column exports as length 65 535, and the import turned any text field
up to 65 535 into `VARCHAR(n)` — beyond what utf8mb4 allows ("Column length
too big … max = 16383"). Every MySQL→MySQL transfer of a table with a TEXT
column failed at `CREATE TABLE`. VARCHAR is now used only up to 16 383
characters; MySQL's own TEXT and MEDIUMTEXT lengths come back as those
types, and any other longer text gets the smallest type that holds it at four
bytes a character (MEDIUMTEXT or LONGTEXT), so text from another engine is
never cut. VARCHAR, STRING and CHAR past their limits follow the same rule.

Found with it, the same shape as the DECIMAL bug: the export declared every
`CHAR(n)` as `CHAR(1)` and every `VARCHAR(n)` as `VARCHAR(255)` —
`data_type` carries no length, and the length the query already read was
never used. The import then refused any CHAR value longer than one character.

`TestMySQLTextRoundTrip` (TINYTEXT, TEXT, MEDIUMTEXT, LONGTEXT, VARCHAR,
CHAR, multi-byte data) runs live on CI.

## [1.26.5] - 2026-10-10

### Changed — TDTP text is UTF-8 that XML 1.0 can carry, enforced both ways

The requirement existed; nothing enforced it, and each section broke it
differently:

- **Header, Query and Schema** went through `xml.Marshal`, which silently
  replaces a forbidden character with U+FFFD. A table named `ta\x01ble` was
  exported as `ta�ble` and imported under that name; a column read from a
  single-byte source as `caf\xe9` became `caf�`.
- **Rows** were written raw, so such a file was not XML at all — `encoding/xml`,
  an XSD validator or any third-party reader refused it. It was readable only
  while our fast parser handled it; the moment that path fell back, ours
  refused it too.
- **`--fast` wrote every NULL as a raw 0x00 byte**, since it skips the step
  that turns NULL into a marker. PostgreSQL refuses 0x00 in text on import.

Now the writer refuses such text before writing, naming where it is —
`part 1, row 2, field "note": U+0001 at offset 1` or
`Schema.Fields[1].Name: invalid UTF-8 (byte 0xE9 at offset 3)` — and a failed
file write leaves no truncated file behind. Compression refuses it before it
disappears into a blob. The reader refuses it on the fast path exactly as
`encoding/xml` does on the ordinary one, and after decompression. `--fast`
writes NULL as the empty value, which is how the spec reads a NULL with no
marker declared. Tab, LF and CR are legal and unaffected; C1 controls and
NBSP are legal in XML 1.0 and pass.

Cost: none measurable end to end (100k rows, interleaved, ASCII 484 vs 479 ms,
Cyrillic 493 vs 491 ms; output byte-identical). In isolation the writer is
about 2× slower on all-Cyrillic values — UTF-8 decoding is per character —
and `ParseBytes` about 15%.

### Security — a 60-byte kanzi packet made every reader but `--import` allocate ~1 GB

A kanzi stream with an honest header — level-6 codecs, 1 MiB blocks, valid
checksum — and one block whose length prefix declares 6.8 Gbit made
`DecompressKanzi` allocate about 810 MB before failing; the prefix allows up
to 2^34 bits. The strict forgery gate that catches it ran only on `--import`.
`--to-csv`, `--to-xlsx`, `--to-tdtp`, merge, map, `--test`, broker
listen/drain, pipeline sources, `tdtpserve` and libtdtp all reached the
decoder with nothing but a block-size check. The decoder-side guard now walks
every block prefix — bounded to 1.5× the block size and to the bytes present,
decoding nothing — so the library is safe on its own. Found by fuzzing: 32
workers each allocating a gigabyte took the process down.

### Security — the fast parser read rows the XML did not contain

`ParseBytes` took the first `<Data>` it found in the bytes and read its `<R>`
as the packet's rows — wherever that `<Data>` was: in a comment, in a CDATA
section, inside `<Query>`, or as the document root. `encoding/xml`, and so any
XSD validator or other XML reader, saw no rows there. A packet whose only rows
sat in `<!-- <Data><R>…</R></Data> -->` was imported with those rows: one
file, two readings, with the import on the side nobody else could see. The
fast path now checks that the `<Data>` it cut out is a direct child of the
root (tokenising Header/Query/Schema only — the cost is inside benchmark
noise) and hands anything else to the ordinary parse. A raw `]]>` in a row,
which XML forbids and our writer never emits, is likewise left to the
ordinary parse, which refuses it; so is `<Data>` under a second top-level
element, and `&#X20;` — XML spells hex references `&#x` only, and
`xmlchar.DecodeRef` (shared with the XLSX reader) accepted the capital.
Found by fuzzing.

### Fixed — a single all-empty row vanished from a columnar packet

One row whose values are all empty lays out by column exactly like no rows at
all, and was read back as none — after which `VerifyRowCount` refused the
packet (header declares 1, found 0). `RecordsInPart` now tells the two apart.
Found by fuzzing.

### Fixed — a compressed packet lost a single empty entry

Compression joins entries with `\n`, so no entries and one empty entry both
compress to an empty payload. A one-column packet whose one row held `""`
came back with no rows and was refused by `VerifyRowCount`; a compressed
columnar packet of an empty one-column table did not read at all
(`0 column(s) in Data, 1 field(s) in Schema`). `Parser.DecompressData`
now restores the empty entry when the header expects exactly one (one row,
or one column in the columnar layout). Both zstd and kanzi. Found by fuzzing.

### Added — fuzz targets for the read side

`pkg/core/packet`: the fast parser against `encoding/xml`, `ParseBytes` on
arbitrary bytes, row escaping, compact, columnar, and write→parse round
trips. `pkg/processors`: decompression of arbitrary input (bounded by
`MaxDecompressedBytes`) and compress→decompress. Seeds run with every
`go test`; `.github/workflows/fuzz.yml` fuzzes weekly and on demand.

## [1.26.4] - 2026-10-10

### Fixed — values that did not convert were reported one log line per cell

A value the converter cannot read as its field's declared type — text in a
`DECIMAL` column, a malformed date — still goes into the packet as it came.
What changes is the report. It used to be one `log.Printf` per cell and an
export that ended in success; the wrong `(p,s)` the MySQL export declared for
every `DECIMAL` went unnoticed that way for months, because the raw values
still round-tripped. Each export now ends with one line per affected field:

```
⚠ amount (DECIMAL): 2 value(s) did not convert and were written to the packet unchanged — first "n/a": …
```

`--export`, `--export-broker`, `--sync-incremental`, `--export-xlsx`, the
request processor and pipeline sources (`⚠ source sales: …`) all report it.
A PostgreSQL JSON value that cannot be serialised was silently replaced with
`{}`/`[]`; that is counted too, as a replacement. Library callers get the
tally through `base.ParseFailureReporter`, implemented by every adapter.
`INTEGER`, `TEXT` and `BOOLEAN` are not parsed on export (identity fast path)
and so never appear here.

### Fixed — `tests/integration` did not compile on Windows

`syscall.SysProcAttr.Setpgid` exists only on Unix, so the whole package
failed to build on the project's main platform. Process-group handling moved
into `procgroup_unix_test.go` / `procgroup_windows_test.go`; on Windows the
child tree is ended with `taskkill /T`. `TestXzmercuryPipeline` passes on
Windows and leaves no orphaned `xzmercury.exe`.

### Security — `golang.org/x/text` 0.39.0 → 0.41.0

GO-2026-6629, reported by `govulncheck` on every branch once the advisory
was published. `golang.org/x/sync` moves to 0.22.0 with it (required by the
new x/text). No code changes.

`cmd/tdtp-xray` (x/text 0.30.0) and `examples/05-streaming-rabbitmq`
(0.28.0) are separate modules the Security workflow does not scan; both are
moved to 0.41.0 too. Neither built on its own before (`GOWORK=off`: stale
`go.mod`/`go.sum`), so `go mod tidy` also caught them up with the root module
they replace. `tdtp-xray` gains the root's `replace` for `jacoelho/xsd`:
replace directives are not inherited, and upstream xsd v0.5.1 needs go 1.27.

### Fixed — compact rewrote empty strings; the text `[NULL]` became NULL

Found by importing an exported SQLite table back and comparing it cell by
cell. Neither was visible to `--integrity`: the hash covers the compact rows.

- **An empty string in a fixed field came back as the previous group's
  value.** In compact a gap means "same as above", and `""` was written as
  that same gap: `Sales, "", ""` imported as three `Sales`. With
  `--compact-tail` an empty fixed value in the last row wrote a packet our own
  import refused (`CompactTailError`). A field holding `""` is now left
  ordinary — `⚠ compact: dept is not fixed — it holds empty strings…` — and
  the others are still compacted. The format is unchanged, so every existing
  reader reads these packets correctly; a new spelling for `""` would have
  been read as a gap by all of them. NULL was never affected: it travels as a
  marker.
- **The text `[NULL]` in a column that also holds NULL was imported as NULL**,
  with or without compact: value and marker were the same bytes. Such a column
  now declares another marker (`<Null marker="[NULL1]"/>`); importers already
  compare against the declared one. `--to-json` and `--to-xlsx` compared
  against a hard-coded `[NULL]` and now use the declaration too (falling back
  to `[NULL]` when a field declares none, as older packets do).

Multi-part, zstd and `--integrity` with compact were checked end to end and
were already correct; they are now covered by a round-trip test.

### Fixed — database adapter round trips

- DECIMAL values now retain their exact digits and declared precision/scale
  across PostgreSQL, MySQL, MSSQL and Oracle; scale zero is no longer treated
  as an unspecified default. Large integers keep their `bigint` subtype
  through Oracle and are rejected when they exceed an `int64` target.
- Oracle's v2 adapter now pushes filters and sorting down for imported tables
  with quoted or mixed-case columns, compares dates independently of the
  session's NLS format, supports lengthless text keys, and checks keyless
  `replace`/`ignore` before creating a table.
- MySQL and MSSQL exports report DECIMAL precision and scale from the actual
  column declaration. Oracle maps TDTP `REAL` to `BINARY_DOUBLE` to avoid
  truncating source precision.

### Fixed — DECIMAL was rounded through float64, and scale 0 meant 2

Found by importing the same packet into five live engines (SQLite,
PostgreSQL 16, MySQL 8, MSSQL, Oracle 21c) and exporting it back.
`DECIMAL(20,4)`, `(38,10)`, `(19,0)`, `(10,2)`; only Oracle came back
intact, because its adapter already bypassed the converter.

- **Every DECIMAL went through a float64**, ~16 significant digits. MSSQL
  stored `1234567890123450.1234` as `1234567890123450`, a 28-digit value
  as `…6900000000000`, `-9007199254740993` as `…992` — silently.
  `TypedValue.DecimalValue` now carries the exact text (exponents are
  expanded by shifting digits, not by a float), and every writer and
  `FormatValue` use it. `FloatValue` stays, as a convenience.
- **Scale 0 meant "default 2", precision 0 meant "18".** `DECIMAL(19,0)`
  was validated as `(19,2)` and refused its own 19-digit values; PostgreSQL
  and MySQL created it as `NUMERIC(19,2)`. Scale 0 is now a scale, and
  precision 0 is an unconstrained column: PostgreSQL and SQLite create a
  bare `NUMERIC`, MySQL `DECIMAL(65,30)`, MSSQL `DECIMAL(38,18)` — not
  `DECIMAL(18,0)`, which rounded every fraction away. A bare PostgreSQL
  `numeric` and SQLite `NUMERIC` export as precision 0 instead of
  inventing `(18,2)`.
- **Two exports declared the wrong (p,s), unseen** because a cell that
  fails to parse is passed through raw: MySQL read `data_type`, which has
  no parameters, and declared every DECIMAL `(18,2)`; MSSQL spelled
  `decimal(19,0)` as `decimal(19)`, which parsed back as a length, so
  precision fell to 18. Both now declare the column as created.
- `--to-json` writes a DECIMAL as a number while a double holds it
  exactly and as a string past that — the rule BIGINT already followed.
  TDTQL compares DECIMALs exactly: as floats `9007199254740993 = …992`.

**SQLite stays limited, by design of its storage.** It has no decimal
type: NUMERIC affinity keeps a non-integer as REAL, so fractional values
past 15–17 significant digits round there. Integers up to int64 are
exact. The live test pins "no worse than float64" for those cells.

### Fixed — TDTQL string literals with a quote inside

A value containing an apostrophe could not be filtered on reliably:

| `--where` | Before | Now |
|---|---|---|
| `name = 'O''Brien'` (SQL standard) | error | matches `O'Brien` |
| `name = 'O\'Brien'` | value `O\'Brien` — **0 rows, no error** | matches `O'Brien` |
| `name = 'plain` (no closing quote) | **accepted** as `'plain'` | error: the closing quote is missing |

The lexer returned the raw span between the quotes: the backslash stayed in
the value, the doubled quote was not an escape, and the end of the input was
taken as a closing quote. Any other backslash is still kept as written
(`'C:\temp'`), and `"O'Brien"` keeps working. A doubled quote inside a
double-quoted identifier (`"a""b"`) is now `a"b`, as in ANSI SQL. Two lexer
tests pinned the old behaviour (`'it\'s'` → `it\'s`, an unterminated literal
as a string); they now assert the fix. Reaches the CLI (v1, v2),
`tdtpserve` and the Python bindings.

### Fixed — `--map --quiet` one-shot reports its row total

The one-shot mapping path suppressed progress but also omitted the final
row count. It now prints the same one-line result as `--drain` and
`--listen`. Broker shutdown also stops its signal watcher when a run ends.

### Fixed — concurrent audit opens raced on the WAL switch

`PRAGMA journal_mode` bypasses the SQLite busy handler (fails in ~1ms
under lock, proven live), so concurrent first-opens of one audit
database failed all but one — and the old `db.Exec` pragmas could land
on a pooled connection without `busy_timeout` at all. The shared
`OpenDatabaseSink` now carries `busy_timeout` in the DSN (every pooled
connection), pins one connection per pool, and takes the WAL switch
through a bounded busy-only retry. Found by `-race` on parallel audit
writers; fixes both CLIs.

### Fixed — process-wide license raced under concurrent runs

`commands.ResolveLicense` reassigned the package-level license on every
run; concurrent in-process runs (tests, embedding orchestrator) raced on
it despite the "safe for concurrent reads" comment. Now `atomic.Pointer`,
same lock-free shape as the neighbouring `quietOutput`. Found by `-race`
on the new v2 audit parallel-writers test; fixes both CLIs.

### Security — `tdtpserve` answered a broken filter with the whole dataset

`GET /api/data/<name>` and `/data/<name>` failed OPEN: an unparsable `where`
or `order_by`, `limit=abc`, or a negative `limit`/`offset` returned HTTP 200
with **every row** of the dataset and the error in a side field
(`filter_error`). A client with a typo in its condition got the whole table,
behind authentication. Now `400 {"error": "filter: ..."}` with no rows; the
HTML page renders the form and the error with no rows, also 400. The
`filter_error` field is gone: 200 means the filter was applied.

### Fixed — `tdtpserve` had its own WHERE parser, and it was wrong

It split the condition on `" AND "` / `" OR "`: `id BETWEEN 100 AND 200` —
the example from its own README — was refused, while mixed AND/OR,
parentheses and `a = = 'b'` were accepted and silently turned into wrong
filters. Removed; the server now uses the shared TDTQL translator the CLI's
`--where`/`--order-by` use (`pkg/cliquery`), so one language has one parser
and its errors are 400s.

### Fixed — TDTQL dropped whatever followed the last clause it understood

The shared translator (`pkg/core/tdtql`) returned as soon as it had parsed
WHERE / ORDER BY / LIMIT / OFFSET and never checked it had reached the end
of the input. Anything after was discarded in silence — and the worst case
widened the result: `--where "dept = 'hr' AMD id > 5"` (a typo for AND)
filtered on `dept` alone and returned more rows than asked. `dept = 'hr')`,
`--order-by "dept SIDEWAYS"` and `"dept DESC extra"` passed too. Now an
error naming the stray token; one trailing `;` stays accepted.

Two related drops closed alongside: a WHERE condition carrying its own
`ORDER BY`/`LIMIT`/`OFFSET` had them parsed and thrown away
(`TranslateWhere` now refuses), and `--order-by "id LIMIT 5"` kept the sort
and lost the limit (new `TranslateOrderBy`, used by `pkg/cliquery`).

Reaches every caller: the CLI's `--where`/`--order-by` (v1 and v2),
`tdtpserve` (now a 400), and the Python bindings' filter functions (now
`TDTPFilterError`).

## [1.26.3] - 2026-09-26

### Security — `--mask`/`--validate`/`--normalize` did not do what they said

Found porting the flags to v2. The processors themselves (`pkg/processors`)
were right and tested; every bug was in the untested glue that feeds them
packet rows. Its tests checked only that a processor had been configured —
none ever looked at the rows that came out.

- **`--export-broker --mask` sent data in clear.** `ExportToBroker` took the
  processor chain and never called it; the flag table listed `--mask` for
  the command, so nothing warned. Now applied first, before compression and
  encryption, as `--export` does.
- **`on_error: filter` passed the rows it removed.** Only the first N rows
  were overwritten with the chain's output, so the tail of the original rows
  stayed in the packet; with every row invalid, all of them were exported.
  Rows are now replaced whole and `RecordsInPart` follows.
- **`--mask` could mask the wrong column.** Rows were split on a bare `|`,
  ignoring the `\|` escape: a value holding a pipe shifted later columns, so
  `--mask email` masked part of a neighbouring field and left the address.
  Rows are now split and re-joined the way the parser does.
- **A rules file without its section was silently ignored** — `--validate`
  naming a file with no `rules:` (or `--normalize` without `fields:`)
  validated nothing. Now an error; the test that pinned the silence as
  expected behaviour asserts the error instead.
- **`--pipeline` accepted the three flags and ignored them** (its processors
  come from the YAML). The flag table no longer claims them for pipeline, so
  v1 now prints its "does not read" notice. `--import` and `--import-xlsx`
  do apply them but were not listed, and warned wrongly; now listed.
- The "Added field masker/validator/normalizer" lines respect `--quiet`.

The chain moved from `cmd/tdtpcli` to `pkg/cli/commands` (`RowProcessors`)
so both CLIs build the same one. New tests assert on output only: rows after
the chain, messages actually sent to the broker, files written.

### Fixed — `--test` said "Integrity check passed" without checking xxh3

`--test` (`check-integrity` in v2) compared row counts and the compression
checksum and never touched the v1.4 hashes. A packet with one row altered,
or a plain packet relabelled `version="1.4"` with no hashes at all, printed
`✓ Integrity check passed`. It now verifies xxh3 on every v1.4+ packet
(`, xxh3 OK` in the per-part line) and refuses one that declares 1.4+
without hashes.

It also reads packets the way import does. `ParseFile` unfolds compact rows
on read, but the hash covers them folded (the export chain runs compact →
integrity), so the first version of this check refused every uncompressed
compact+integrity export. Local and S3 inputs now share one parse path —
S3 used to skip the columnar expansion.

### Fixed — one packet, three verdicts on its version

The "v1.4+ must carry xxh3" rule lived only inside
`pipeline.VerifyAndPrepare`, so a relabelled packet was refused by import,
VALID for `validate`, and passed by `--test`. It is now
`packet.CheckDeclaredIntegrity`, used by all three; the validator checks
version ↔ features in both directions. `--stamp-integrity` still repairs
such a packet (its pre-check skips the version rules).

### Changed — `docs/tdtp.xsd`: `Field/@type` is a closed list

`DataTypeValue` was a union with `xs:string`, so any spelling validated.
It rejected nothing the framework accepts: a type outside
`schema.IsValidType` fails every typed reader anyway — import refused it
with `unsupported type`, after `CREATE TABLE` had already run. The list is
exactly the 16 values `IsValidType` accepts, case included. `subtype`
stays open (no central vocabulary — TODO_NEXT 2.7).

### Fixed — smaller

- The shared read gate said "export blocked" on import, the converters,
  the broker and `listen` — it never guards export. Now "packet refused".
- The schema drift test told you to run `go generate ./cmd/tdtp-validate/`,
  a no-op since the validator moved; the directive lives in
  `./pkg/validate/`. Same stale path fixed in its README, `gen.go` and
  `third_party/xsd/README.md`.

### Pipeline source loads now honor `retry_attempts` / `retry_delay_seconds`

`error_handling.retry_attempts` and `retry_delay_seconds` were parsed,
defaulted (3 / 5 s) and validated — but nothing read them: a source load
failed once and the pipeline stopped. `Loader` now wraps each source load
(`LoadAll`, `LoadOne`) in `pkg/retry` with exponential backoff, the same
combination `cmd/tdtpcli/production.go` uses for CLI operations. Only the
source load is retried — it is side-effect free, while repeating a transform
or an output is not idempotent (`on_transform_error` / `on_output_error`
stay accepted-but-inert, see `TODO_NEXT.md` 2.4). `retry_attempts` counts
total attempts including the first; `<= 1` (including zero on hand-built
`Loader`s that skip `SetDefaults`) keeps the old single-try behavior, so
existing unit tests are unaffected. Pinned by
`pkg/etl/loader_retry_test.go`; `docs/ETL_PIPELINE.md` updated.

Not retried, ever: `tdtp-enc` sources (the xZMercury key is burn-on-read —
a second attempt after the first one took the key gets 410 and reports
`KeyBurnedError`, a theft signal, in place of the real failure) and plain
`tdtp` files (a local path has nothing transient to wait out; with the
defaults a wrong path would otherwise fail after ~15 s instead of at once).

## [1.26.2] - 2026-09-25

### Fixed — `merge` on compressed/columnar/compact files merged blobs, not rows

`MergeFiles` fed raw `Data.Rows` straight into the merger: a compressed
packet contributed its single opaque blob as one "row", columnar Rs went
in as columns. Found live merging two identical 25,908-row
kanzi+columnar files into a 1-row result. Inputs are now normalized to
plain rows first (decompress → columnar → compact expansion, the same
order readers use). Merged output with stamped inputs is re-stamped
fresh (`BumpVersion` 1.4 + `ComputeIntegrity`) instead of carrying the
inputs' now-stale hashes; plain inputs keep byte-identical 1.0 output.
Also new: deterministic order via shared `SortFields`/`SortDesc`
(`merge --sort` in the v2 CLI) with type-aware comparison.

### Fixed — `--export-xlsx` wrote empty sheets

`GenerateReference` keeps rows in the unexported `rawRows` fast-path with
`Data.Rows` empty, and `ExportTableToXLSX` merged `Data.Rows` alone —
every row silently dropped. Fixed by materializing each packet before
the merge, plus a defensive `MaterializeRows` at the top of `xlsx.ToXLSX`
covering all present and future callers. Found porting the command to
the v2 CLI; pinned by a `GenerateReference`→`ToXLSX`→`FromXLSX`
round-trip test.

## [1.26.1] - 2026-09-24

### Compressed exports stamp version 1.2 (were 1.0); version is now max-of-features

A compressed packet declaring `version="1.0"` describes itself incorrectly —
compression is a v1.2 feature. `compressPacketData` (CLI), `Exporter.
compressDataPacket` (pipelines) and `compressAndSign` (Python C-ABI) never
stamped anything, so every `--compress` file shipped 1.0. New `packet.
BumpVersion` raises the version to a floor without ever lowering a higher
stamp (integrity-over-compression stays 1.4); the pre-existing direct
assignments (compact → 1.3.1, dictionary/integrity → 1.4, encryption → 1.5)
were converted to it, except `Downgrade`, which is a deliberate downgrade.
Verified end to end: plain → 1.0, `--compress` → 1.2, `--compact` → 1.3.1,
`--integrity` → 1.4, `--compress --integrity` → 1.4. Old 1.0-compressed
archives keep reading as before (see `warnVersionBelowFeatures`).
Tests: `packet/TestBumpVersion`, `commands/export_version_test.go`,
`etl/exporter_version_test.go`.

### New tool: `tdtp-validate` checks a .tdtp.xml against the spec

`cmd/tdtp-validate` (separate binary, `tdtp-validate file.tdtp.xml [-q]`)
validates structure with the real `docs/tdtp.xsd`, executed by a pure-Go
XSD 1.0 engine (vendored fork of `github.com/jacoelho/xsd` v0.5.1 in
`third_party/xsd` — upstream requires Go ≥ 1.27, the fork is mechanically
ported to the repo's Go 1.25 with zero behavior change, proven by building
and testing under a real 1.25 toolchain; wired via `replace`, so `go.mod`
gains two lines, while the `go 1.25.0` directive, `go.work` and the CI
matrix stay exactly as they were). The schema is embedded via a generated constant refreshed by
`go generate`, with a test failing on drift, so the file stays the single
source of truth instead of a hand transcription. A small overlay adds the
stricter-than-XSD rules (non-blank names, no structured children under
ciphertext), plus semantics no XSD can express: row shape vs
Schema after decompression and compact/columnar expansion (in reverse
production order), RecordsInPart, duplicate field names, Dictionary validity,
checksum-without-compression, version-vs-features consistency (compression → 1.2
and up, now that producers stamp it), three-level xxh3 verification,
QueryContext counter consistency and OriginalQuery fields against the Schema.
Encrypted sections are reported, not judged (opaque). Exit 0/1, `-q` for exit-code-only use in scripts.
`--stamp-integrity` / `--strip-integrity` (with `--output`, never in-place)
raise or lower the stamped version: stamping computes the three-level xxh3
and sets 1.4 (round-tripping compressed/columnar packets so hashes cover
plaintext row-major values, like the export chain), stripping removes the
hashes and resolves the version down to the remaining features. Both refuse
unsound input and re-validate before writing.

### `--to-xlsx` enforces Excel worksheet limits instead of writing a corrupt file

`xlsx.ToXLSX` accepted any packet: past 1_048_576 rows (header included),
16_384 columns (XFD) or 32_767 characters per cell Excel reports the file as
corrupt and drops data silently. All three are now refused loudly, with the
table name and the offending count/cell address in the error — from the one
place both `--to-xlsx` and `--export-xlsx` funnel through, so no new flags
were needed. Character counting is in runes, not bytes (`utf8.RuneCountInString`),
and a refused conversion leaves no file behind. Tests: `pkg/xlsx/limits_test.go`
(limits are package vars so the real `ToXLSX` path is exercised without
million-row fixtures); CLI side covered by the new TC17 wide-table group below
(the true spec limits can't be triggered through the CLI — SQLite itself caps
a table at 2000 columns).

### `--to-xlsx`/`--from-xlsx` no longer demand a config file

Both are file-only operations, like `--to-csv`/`--to-html`/`--to-tdtp` — but
they were missing from the `noDBRequired` list in `cmd/tdtpcli/main.go`, so
running them outside a project directory died with `Failed to load config:
open config.yaml`. Added both flags to the list.

### New CLI suite `tests/cli/test_xlsx.py`, mirroring `test_csv.py`

TC1–TC16 with the same fixtures and numbering (basic, sheet name instead of
delimiters, Cyrillic instead of `--cp`, special-characters instead of `--bom`,
fields, where incl. IN and filter-on-non-projected-column, order-by, limit/tail,
offset, zstd, compact v1.3.1, v1.4 integrity, combined queries, `-l` alias,
`--output`, error cases) plus TC17 for wide tables (41 columns: refs past Z
stay aligned). The XLSX reader is stdlib-only (`zipfile` + `ElementTree`), no
`openpyxl` dependency. 51 checks, all green; `test_csv.py` still 43/43.

### Security — a kanzi packet could exhaust importer memory before any check

An imported packet is decompressed before the Mercury integrity audit runs
(the audit hashes the plain rows, so it cannot act earlier). The kanzi
decoder allocates a block buffer sized by the stream header's block-size
field before reading a single byte of content, so a ~100 KB packet that
declares a 1 GiB block drove `tdtpcli --import` to ~2.7 GB of commit — and
to a fatal, unrecoverable Go out-of-memory on a memory-tight host. The
payload can be entirely genuine (it decompresses to real rows, its checksum
and integrity hash both match), so nothing downstream stopped it; with
several imports running at once, one such packet from anyone who can write
to the broker was a denial-of-service vector. `MaxDecompressedBytes` did not
help — it bounds the output, not the header-driven allocation.

Two defenses, sharing one allocation-free header parser
(`pkg/processors/kanzi_header.go`, mirroring kanzi-go's v6 `readHeader` and
its 24-bit header checksum, then walking every block-length prefix without
decoding):

- Import forgery gate (`rejectForgedCompression` in
  `cmd/tdtpcli/commands/security.go`, called from `import.go` before
  decompression): admits only what tdtp itself writes — version 6, an L6/L7
  preset, a 1 MiB block, a declared output within `MaxDecompressedBytes`, a
  valid header checksum and in-bounds block prefixes — and rejects anything
  else as a forgery before a byte is allocated. The allowed preset set is
  derived from `kanziPresets` via kanzi-go's factories, so it cannot drift.
- Decompressor guard (`DecompressKanzi`): refuses a header whose block size
  exceeds 1 MiB before creating the reader, so the library API and the
  broker path are safe on their own.

Verified end to end: a genuine packet still imports (7280 rows, 63 MB); the
bomb is rejected at 53 MB (was exit 0 / 2776 MB), and under a 384 MiB cap it
is rejected instead of crashing. zstd was checked and is not affected — its
decoder is already built with `WithDecoderMaxMemory`, which bounds output
and window before allocation (a 9.6 KB → 300 MB frame is refused at 45 MB).
Tests: `pkg/processors/kanzi_header_test.go`.

### Security — amqp091-go bumped to v1.13.0 (GO-2026-6372)

`govulncheck` flags GO-2026-6372 in `github.com/rabbitmq/amqp091-go@v1.10.0`:
a broker-controlled oversized payload can exhaust memory or violate the
protocol, reachable from every `pkg/brokers/rabbitmq.go` entry point. Fixed
in v1.13.0; the upgrade touches only the module version and its checksums.

### `output.tdtp.integrity` — pipelines had no way to request a checksum without encrypting

Two related gaps, both meaning a plain (unencrypted) pipeline export almost
never carried any checksum at all:

- The v1.4 integrity step (xxh3_128 over Schema+Data+Packet) only ever
  entered the export chain as a side effect of `encryption: true`
  (`pkg/etl/export_chain.go`). `TDTPOutputConfig` had no independent
  `integrity` field — unlike the CLI, where `--integrity` works on its own,
  without `--enc`. New `output.tdtp.integrity: true` mirrors it; registers
  with xZMercury only when `security.mercury_url` is set, local hashes
  otherwise (`Exporter.resolveHashRegistrar` now returns `nil` for an empty
  URL instead of a `mercury.Client` that would dial it and fail — the same
  local-only fallback the CLI already had).
- `compressDataPacket` never set `Data.Checksum` (xxh3-64 of the compressed
  bytes) at all, even though the CLI's equivalent path has done so
  unconditionally since `--hash` became a no-op (`EnableChecksum: compress`
  in `cmd/tdtpcli/main.go`). Since `compress: true` is the documented
  pipeline default, this was the larger of the two gaps — most pipeline
  exports were missing even the basic decompression-integrity checksum, not
  only the tamper-evidence one. Fixed the same way: set unconditionally
  whenever compression actually runs.

Found investigating why pipeline output "almost never" had a checksum.
Tests: `pkg/etl/exporter_integrity_test.go`.

### Fixed — `output.rabbitmq.vhost` was documented and did nothing

`RabbitMQOutputConfig` had no `VHost` field at all, so a pipeline naming any
vhost other than `/` silently connected to `/` instead — the YAML key was
accepted (unknown keys are dropped, not rejected) and simply had no effect.
Found rereading `docs/ETL_PIPELINE.md` end to end against the actual config
structs, which also turned up several sections documenting fewer fields than
actually exist (`output.tdtp`, `output.kafka`, `security`), one documenting a
field that was never implemented (`performance.timeout`), and three
`error_handling` YAML keys that don't match their real names
(`on_export_error`/`retry_count`/`retry_delay_sec` vs. the code's
`on_output_error`/`retry_attempts`/`retry_delay_seconds`) — all corrected.
Separately, `on_transform_error`, `on_output_error`, `retry_attempts` and
`retry_delay_seconds` turned out to be accepted and validated but never acted
on by the pipeline runner; documented as such rather than fixed (see
`TODO_NEXT.md` — real retry semantics need their own design pass).

### `--packet-size` had no pipeline equivalent either

Same shape of gap `--columnar` had: `output.tdtp.packet_size_mb` is new — the
YAML config had no way to size a pipeline's TDTP parts at all, always taking
the library default (~1.9 MB). Wired the same way the CLI's `--packet-size`
does, and now shares its exact formula: `packetSizeBudget` moved out of
`cmd/tdtpcli/commands` into `packet.PacketSizeBudget`, so this didn't need a
second copy of it.

### Eight hand-written copies of "decompress a TDTP packet" collapsed into one

Found while chasing the columnar bugs below: the same ~15-line sequence
(validate checksum, decompress, expand a columnar layout, verify
`RecordsInPart`) had been copied by hand into `pkg/etl`, the CLI's `--test`
and its export/import paths, both Python C-ABI readers, `pkg/xlsx`, and
`cmd/tdtp-svg` — eight independent rewrites of one another. Two had drifted
into real bugs: `pkg/xlsx/converter.go`'s `ToXLSX` and `cmd/tdtp-svg`'s
`decompressDataSection` never expanded a columnar layout at all, so
`--to-xlsx`/`--export-xlsx` or `tdtp-svg` on a `--columnar --compress` file
would have hit the same silent corruption fixed in the Python bindings
(previous entry) — column data returned as if it were rows, no error. A
third, `pkg/etl/loader.go`, hardcoded zstd regardless of what the packet
actually declared, so a pipeline reading a kanzi-compressed source would
have failed outright.

`processors.DecompressPacket` (new, `pkg/processors/decompress_packet.go`)
is now the one implementation; all eight call sites use it. Also merged
`DecompressDataForTdtpAlgo` into `DecompressDataForTdtpWithAlgo` — the two
were byte-for-byte identical.

### `--columnar` had no pipeline equivalent, and its compressed form couldn't be read back by one either

`output.tdtp.columnar` is new — the YAML config had no way to ask for the
column-major layout at all. Wired the same way `--export --columnar` already
does it: `SetColumnarLayout` before splitting into parts, and an explicit
`EnsureColumnar` before compression, since compression happens outside the
writer's own materialization step.

Two bugs surfaced while wiring it. `compressDataPacket` in `pkg/etl` replaced
`Data` with a fresh struct literal after compressing, dropping `Layout` along
with it — a columnar pipeline export would have written a compressed packet
with no `layout="columns"` attribute at all. And `pkg/etl/loader.go`'s own
decompression routine, a third hand-written copy of the same decompress-then-
verify logic already fixed twice elsewhere, never called `ExpandColumnarRows`
— a pipeline reading its own `--columnar --compress` output as a source
failed on the row-count check that follows.

Both fixed. `TestExporter_TDTP_Columnar` covers plain and compressed through
the real writer and the real `pkg/etl` reader; mutation-tested against all
three fixes.

### Changed — `pkg/etl`'s TDTP writer orders its steps from `pkg/transform` now, not a hand-coded chain

`exportToTDTP` used to be its own manually ordered `if` sequence, a second
copy of the ordering `cmd/tdtpcli/commands/export.go` already gets from
`transform.Plan`. No behavior change — same steps, same order, same
error-packet-on-integrity-failure path (a new test pins that one
specifically) — just one source of truth for the order instead of two that
had to be kept in sync by hand.

## [1.26.0] — 2026-08-31

### `LoadData` stops re-boxing a value the slot already holds

`convertValue` boxes a decoded value into `any` on every call. A reused slot now
skips the rebox when the value hasn't changed since the last row.

### PostgreSQL `ReadAllRows` stops going through `rows.Values()`

`rows.Values()` allocates a fresh `[]any` per row and boxes every decoded value
into it. `ReadAllRows` now scans into reused typed `pgtype.*` destinations
instead, converting each back to the same shape `Values()` used to produce so
the rest of the read pipeline is unchanged. Scoped to `ReadAllRows` only, where
the adapter builds its own query against a schema it just read; `ReadRowsWithSQL`
(caller-built queries) is unaffected. Excludes `REAL`/`FLOAT`/`DOUBLE`, and
`TEXT` columns carrying a Postgres-specific subtype (uuid/json/...).

### The workspace bypasses database/sql on both the write and the read

`LoadData` and `ExecuteSQL` now go straight to the driver — prepared
statements, `[]driver.NamedValue`, `driver.Rows` — instead of through
`database/sql`, removing bookkeeping and a per-cell type conversion. Falls back
to the generic path when a driver doesn't offer those interfaces; the fallback
is only safe before the first write or read.

### Two pipeline sources on one SQLite file could not open it

Two sources pointing at the same file, opened concurrently by per-source
goroutines, raced on WAL mode and failed with "database is locked". Fixed by
pooling one connection per (type, DSN, settings) and moving `busy_timeout` into
the DSN, since it can't be set as a pragma before the ping that triggers the
conflict.

### `--stream` produced parts larger than `--packet-size` asked for

The streaming partitioner measured a NULL as it arrives from the adapter rather
than as it's written (`[NULL]`), so streamed parts could run over the requested
size on NULL-heavy data. The estimator now measures a value as it will be
written; the buffered path was already correct.

### Opening a pipeline in tdtp-xray and saving it dropped ten of its thirteen output settings

tdtp-xray declared its own three-field output config instead of the real
thirteen-field one, so loading and re-saving a pipeline silently dropped most
of its settings. The local copy is now a type alias to the real struct.

### `--offset` did not work on SQL Server below compatibility level 110

MSSQL paging used `OFFSET/FETCH` (2012+ syntax), which fails below
compatibility level 110 and silently fell back to reading the whole table into
memory. Paging is now built on `ROW_NUMBER()`, which older compatibility levels
accept.

### `--offset` without `--order-by` now says the order is undefined

Paging without an explicit sort has no defined meaning across pages. The
export now prints a notice and `--help` recommends pairing the two.

### A NULL date in a pipeline result killed the whole query

`Workspace.ExecuteSQL` bound date columns to `*string` to dodge the driver's
own parsing, but a NULL in such a column failed the whole query — reproducible
through an ordinary `LEFT JOIN` with unmatched rows. Everything now scans into
`any`, and NULL becomes the empty string.

### Workspace load: multi-row INSERT

`LoadData` now batches rows into a multi-row `INSERT` instead of one `Exec` per
row, sized to roughly 60 placeholders per statement — a larger batch measured
worse.

### A flag that no command reads now says so

Several flags were accepted by commands that never read them (`--columnar` on
the query path, `--packet-size` on a file export, `--limit` on `--to-compact`,
`--fields` on `--to-html`/`--to-xlsx`), each exiting zero having silently done
something other than what was asked. A new check compares the flags the user
typed against a declared command→flags table and prints a notice for anything
the command doesn't claim.

### `--offset` without `--limit` fell back to reading the whole table

`OFFSET` without `LIMIT` is a syntax error in SQLite and MySQL, so the pushdown
failed and the export silently loaded the whole table into memory. The
generator now emits a sentinel `LIMIT` when only an offset is given; MSSQL
strips it since it expresses the same thing natively.

### `--to-html` and `--to-xlsx` ignored `--fields`

`--fields` worked reading from a table but was silently dropped by both
rendering commands when reading from a packet. Both now project through the
same helper `--to-tdtp` uses.

### `--limit -N` returned the first N rows from a database, not the last N

Tail mode worked correctly against a packet on disk but returned the first N
when reading from a database, because the query generator degraded silently
without an `ORDER BY`. A default sort key is now supplied when tail mode has
none, with a notice naming it.

### `--to-compact` ignored `--where`, `--limit` and `--offset` entirely

Unlike its siblings, `--to-compact` never applied the query at all. The filter
now runs before fixed-field detection, which has to see the filtered rows to
know what's actually constant.

### `--import` and `--map` take no row window, and now say so

Both accept `--limit` on the command line — flags are global — and have never
applied it, by design: they write the packet through as-is. Now documented in
`--help` and pinned by a test.

### `--packet-size` was accepted everywhere and honoured almost nowhere

It only worked for MSSQL exporting to a broker — the file path never applied
it, and the broker path worked only through a type assertion one adapter
satisfied. All adapters now implement the setter; one that doesn't is refused
rather than silently ignored.

### Known: the two partitioners disagree on NULL-bearing data

A streamed export can fit slightly more rows per part than a buffered one on
NULL-heavy tables, because the streaming path measures a row's size before
markers are applied. No data is affected — same rows, same order — but the two
paths aren't guaranteed to produce byte-identical files.

### Security — a configured field_masker exported unmasked data

A pipeline with `field_masker` (or `field_normalizer`/`field_validator`) in
`processors.pre_export` wrote the original values anyway: the processors ran
and produced correct output, but the output was discarded because the row
setter left an internal fast-path field pointing at the originals. Anyone
relying on `pre_export` masking should treat past exports as unmasked.

### Security — a v1.4 packet could lie about how many rows it carried

Nothing checked the declared row count against the actual rows from v1.4 on.
Now checked at every version, wherever the rows are readable; a v1.4+ packet
whose header disagrees with its rows is refused.

### Fixed — `--enc-dev` failed in the situation it exists for

The dev-mode key bypass required a second, undocumented environment variable
to actually take effect, so a production server enabled it, failed, and
degraded to an error packet. The exemption now travels with the flag alone.

### Fixed — `compress: true` was dropped when a pipeline was saved from tdtp-xray

`compress` and `compression` are two YAML spellings of one setting; tdtp-xray
read only the second, on load and on save. The loader now folds one into the
other, matching the exporter.

### Fixed — RecordsInPart lied after a filtering processor

A filter that removed rows left the header still declaring the original count.
Fixed by the same row-setter change above.

### Added — `--columnar`, a column-major Data layout

Puts a whole column in each row element instead of a row, which compresses
considerably better with zstd (kanzi gains little, since it already groups
values regardless of stream order). Off by default — the attribute changes
what a row element means, and a reader that doesn't know it will misread the
data. Readers in this version understand it and expand it transparently.

### Added — compression without the join copy

The old compression path joined every value into one big string first, purely
to hand it to the codec. A new entry point streams the pieces in directly
instead.

### Added — `pkg/transform`: the order of packet transformations is declared, not implied

The order transformations run in used to live in the order function calls
happened to be written, plus comments. It's now a declared registry with
explicit ordering and incompatibility rules, so the sequence can't drift by
moving a line, and an incompatible combination is refused up front instead of
corrupting data silently.

### Fixed — the CLI test suites were verifying a binary eleven versions behind

All suites defaulted to a fixed binary path and never checked it was current.
They now refuse a binary that isn't built from the current tree.

### Changed — the benchmark database generator

Rewritten to build the fixture in one transaction instead of many, and to stop
silently swallowing insertion errors. A seed option makes a run reproducible
byte for byte; the fixture now includes proper date-typed columns rather than
dates stored as text.

### Tests

CLI suites grew substantially this branch — SQLite gained coverage for date
types, `--packet-size`, and `--limit`/`--offset` correctness; PostgreSQL gained
coverage for its own date/numeric types and the columnar/transformation
matrix. `pkg/etl` gained regression tests for the NULL-date failure and
multi-row insert alignment. Remaining coverage gaps are tracked in
`TODO_NEXT.md`.

---

## [1.25.1] — 2026-08-22

Version handling put in order: three defects that each silently switched an
integrity check off instead of failing loudly.

### Fixed — protocol versions were compared as strings

Version comparison was lexical, which breaks past a two-digit component — a
1.10 packet would sort as older than 1.3.1 and be silently treated as pre-1.4,
skipping the integrity checks it requires. Now compared as numbers; the key
server carried the identical bug and is fixed the same way.

### Fixed — the version attribute was never validated

Any non-empty string passed, and garbage then sorted as "newer than any known
version," moving a packet onto the integrity-required path without saying so.
Malformed values are now refused; a well-formed but unknown version is still
accepted, since a reader is supposed to degrade gracefully on features it
doesn't recognize.

### Changed — a packet whose features outrun its version is read, with a warning

Compression never bumped the protocol version, so years of archives carry
compressed packets declaring `1.0`. They remain readable — the reader now
warns, naming the feature and the version that introduced it, rather than
refusing them.

### Fixed — a v1.4+ packet with no hashes was reported as integrity-verified

Verification only ran when hashes were present, so an unstamped v1.4+ packet
skipped the check entirely and was reported as OK. Such a packet is now
refused, since v1.4 has no feature other than those hashes.

---

## [1.25.0] — 2026-08-22

### Fixed — a large PostgreSQL `NUMERIC` exported in scientific notation

Large values were formatted in a style that switches to exponent notation, and
the scale check downstream then misread the exponent as a huge fractional part
and gave up, writing the exponent form to the packet untouched. Fixed by
formatting consistently in plain decimal; the same bug existed in SQLite for a
`DECIMAL` backed by `REAL` storage. MySQL and MSSQL were not affected — their
drivers hand back `DECIMAL` as text already.

### Fixed — SQLite export aborted on the first NULL date

A nullable date/datetime/timestamp column with any empty cell failed the whole
export, because those columns were bound to a type that can't hold NULL. Every
column now scans generically.

### Fixed — sub-second precision and DATE type lost on import

Export carried fractional seconds through; import threw them away again, and a
plain date column was written back as a timestamp at midnight. Both are now
preserved — for MySQL, import writes exactly as many fractional digits as the
column declares, since an unspecified-precision column rounds rather than
truncates what it can't store.

### Fixed — PostgreSQL `TIME` columns could not round-trip

Formatted with a pattern that dropped microseconds, and rendered through the
wrong branch once the value's subtype was ignored — import failed outright.
Now carries its subtype through and renders correctly.

### Fixed — PostgreSQL `infinity` never became a marker

An infinite date came back from the driver in a shape nothing handled, fell
through to a generic formatter, and printed in a spelling the marker detector
doesn't recognize. Both read and write now use the marker path.

### Fixed — MySQL `TIME` columns were rejected outright

Schema inspection refused any table with a TIME column. MySQL TIME is a signed
duration, not a time of day, so it now maps to text with a "time" subtype and
travels verbatim.

### Changed — PostgreSQL export skips the round-trip for numbers and dates

PostgreSQL used to pass an empty field descriptor into the value converter, so
it couldn't tell a DATE from a TIMESTAMP and formatted both the same way,
needing a corrective second pass. The field is now passed for real, producing
the canonical form directly — the same fast path every other adapter already
had via `database/sql`, which PostgreSQL doesn't go through.

### Changed — SQLite reads date columns as text

`ReadAllRows` now selects date columns through a text cast, sidestepping the
driver's own type-based parsing, and converts the raw text with a direct
string splice instead of a parse/format round trip.

### Changed — cheaper row splitting when values are escaped

Row splitting copies unescaped runs in bulk instead of byte by byte. Output is
unchanged; the old byte-at-a-time parser is kept as a reference implementation
for testing.

### Added — a row-splitting variant that reuses a caller-supplied slice

Useful for callers that consume and discard each row immediately instead of
retaining it.

### Added — hand-rolled MSSQL datetime formatters

Not yet wired into any adapter, since `database/sql` doesn't expose the wire
bytes needed to use them.

---

## [1.24.1] — 2026-08-10

### Fixed — pipeline TDTP output silently dropped compact-format fixed-field values

Any pipeline writing a compact-format file with fixed fields produced output
where every row but the first in each group had its fixed field silently
blanked, because the compact encoding ran before the packet was split into
parts, and the part actually written never carried the marker telling a reader
to expand it. Fixed by encoding per part, after the split. Any file produced by
an affected pipeline should be regenerated.

---

## [Unreleased] — refactor/orchestrator-route-groups

### Changed — the orchestrator database opens in WAL mode

Faster, and lets the health check run concurrently with writes. Two visible
side effects: WAL/SHM files now sit beside the database file (back them up
together), and durability on power loss relaxed slightly — a lost job row is
possible after an unclean shutdown, never a corrupt database.

### Changed — opening the orchestrator database no longer costs over a second

Startup ran its schema and migrations as many separate, individually
committed statements, each paying a full fsync. They now run in one
transaction.

### Changed — internal: route registration split by group

No behavior change. The router had grown into the package's one complexity
outlier as new endpoints kept landing in the same function; each route group
now registers itself separately.

---

## [1.24.0] — 2026-07-29

### Added — job log retention in the orchestrator

Job logs were kept forever and had become the majority of the database's
size. A retention flag clears old finished jobs' log text on a schedule; the
job rows themselves stay, since they're the only record of when a scenario
last ran. A companion flag reclaims the freed space at startup, sized off
actual database size rather than SQLite's freelist estimate — the estimate
badly undercounts for this data shape.

### Added — `--drain <duration>` for `--map`

A mode between "process one message and exit" and "run forever until
killed": consumes until the queue has been empty for the given window, then
exits with a total — a unit of work an orchestrator schedule can actually own.

### Fixed — audit entries lost when processes run in parallel

Audit IDs combined a timestamp with a per-process sequence counter, so several
processes launched together by one orchestrator step could produce colliding
IDs and lose entries to a primary-key conflict — precisely when the most work
is running in parallel. IDs now carry a per-process random component.

### Changed — `--quiet` now covers every path that moves rows

Previously reduced only incremental sync to one line per table; the other
paths, including broker export, printed banners and per-packet detail
regardless. All now report the same one-line shape.

### Changed — travel-agency runs its import under the orchestrator

The example's long-lived listener daemons are replaced by a scheduled
workflow, so the receiving half of the pipeline is now governed the same way
the sending half already was — with a job record, an approval, and a visible
failure.

---

## [1.23.0] — 2026-07-29

### Added — a config setting for the xZMercury URL

Previously flag-only, which meant repeating one URL across every workflow
step and listener — a single stale copy silently produces packets the other
side can't open. The flag still overrides it for a one-off run.

### Changed — travel-agency transports encrypted packets

Encryption was code-complete on both sides and simply not switched on in the
example; it now is. The packet header stays readable so a broker can still
route it and an operator can see which table a stuck packet belongs to without
holding a key.

### Fixed — a guard test for the version constant

The version file had been accidentally truncated to zero bytes by a bad edit,
twice, breaking the whole build both times. It's now under test.

---

## [1.22.2] — 2026-07-29

### Fixed — a schedule health metric reported every healthy schedule as never run

The metric was written at dispatch time with a status meaning "still
running," and nothing ever revisited it — so a schedule completing
successfully on every tick reported, permanently, that it had never run. Now
written only once a run reaches an outcome, from the same place the schedule's
own status is updated.

---

## [1.22.1] — 2026-07-29

### Fixed — the XLSX scanner accepted character references XML forbids

The byte-level XLSX scanner decoded character references that the standard
XML decoder — its own fallback — refuses outright, so the same file could
parse differently depending on which path happened to run. Both now share one
implementation of the XML character-validity rule.

---

## [1.22.0] — 2026-07-29

### Performance — byte-level scanner for XLSX cell data

XLSX reading and writing now use a hand-written scanner for the bulk cell data
instead of a third-party library, in the same style already used for TDTP's
own data section: the small structural parts stay with the standard decoder,
the bulk is scanned over raw bytes, and anything unrecognized falls back to
the full decoder rather than guessing.

### Changed — XLSX is written and read in-house; the excelize dependency is gone

Removes a large binary-size cost — a reflection-heavy formula engine had
forced the linker to stop pruning almost entirely — and one dependency with a
CVE history. Every behavioral trap the old code had documented is preserved.

---

## [1.21.0] — 2026-07-28

### Added — `--quiet`

Most of a captured run's output was preamble and banners. `--quiet` drops both
and leaves one line per operation — name, rows, elapsed — while never
suppressing warnings. A failing command still prints in full, since that's the
one case the log is actually read for.

---

## [1.20.4] — 2026-07-28

### Fixed — the SQLite adapter refused concurrent writers instead of waiting

WAL mode was enabled but a busy timeout was never set, so a second process
against the same file got an immediate refusal instead of waiting its turn —
the ordinary way this tool is used. The same gap had already been closed for
the audit sink.

### Fixed — a schedule's status never reached its outcome

The scheduler marked a job "running" at dispatch and never revisited it, so
the schedules endpoint reported every healthy schedule as permanently mid-run.
The terminal outcome is now carried back from the single method every job's
completion goes through.

### Fixed — disabling the Go workspace broke the integration suite

One integration test starts a sibling module by path, which only resolves
with the workspace active; disabling it for CI broke that test alone. That job
now keeps the workspace; every other job still resolves independently.

---

## [1.20.3] — 2026-07-28

### Added — a limit parameter on the jobs listing endpoint

The listing was fixed at the last hundred, and each job carries a large output
blob. Callers can now ask for fewer.

### Added — a read-only operations dashboard for the travel-agency example

Joins the orchestrator's runs and schedules, the broker's queue depth, and the
audit trail on one page — aimed at the failure with no other symptom: a queue
with messages and no consumer, which looks identical to an idle queue unless
something is actually watching for it.

---

## [1.20.2] — 2026-07-28

### Fixed — timestamps lost their sub-second precision on export

TDTP's canonical timestamp format was whole-second, though every database the
framework talks to stores more. Beyond the precision loss itself, this broke
incremental sync outright: a watermark coarser than the data it's compared
against never converges, so an affected table resynced its newest row on
every run. The canonical form now keeps sub-second precision. Checkpoints
written before this fix hold truncated watermarks and will resend one row on
the first run after upgrading.

---

## [1.20.1] — 2026-07-28

### Fixed — the audit log's time filter dropped records, and retention deleted the wrong ones

Timestamps were bound into SQL as local time on a driver that stores them as
text, so comparisons were lexical across writers' different local zones —
records could sort out of chronological order. That silently dropped rows
from time-range queries and, worse, could make retention delete records newer
than its cutoff. Every timestamp entering SQL is now normalized to UTC first.
Existing SQLite audit databases keep their old, unreliable rows until
rewritten or aged out.

---

## [1.20.0] — 2026-07-28

### Added — incremental sync can send straight to a broker

Incremental sync could only write files; broker export could only send. This
connects them directly, so a watermark-tracked sync can feed a queue without
external state. The checkpoint advances only after the send succeeds.

### Added — an audit record per message in `--map --listen`

The daemon previously wrote one audit entry per run regardless of how many
messages it processed; each message now gets its own.

### Changed — the travel-agency example has no Python left in its data path

The example's two orchestration scripts are replaced by the framework doing
the same work directly: a long-lived listener per queue with proper
ACK-after-commit semantics, and the orchestrator standing in for what used to
be a hand-rolled coordinator script, which had its own quiet data-loss bug in
how it set its watermark.

### Fixed — incremental sync failed on every run after the first

The query builder emitted a comparison operator the query language has never
accepted in that spelling, so every run past the first — the first has no
watermark and builds no filter — failed outright.

### Fixed — "no changes" was reported as an error

An unchanged table returns one empty packet rather than zero packets, and a
guard checking for zero packets missed that shape.

---

## [1.19.2] — 2026-07-27

### Fixed — the fast parser's two ways of being more permissive than the reference

The fast XML parser is supposed to fall back to the full decoder on anything
unexpected, but two checks were too lenient in the direction that matters: a
schema-size scan stopped at the first near-miss element name instead of
skipping past it, silently disabling a read-size limit, and a
character-reference check accepted values XML itself forbids. Both now match
the reference parser's rules exactly.

---

## [1.19.1] — 2026-07-27

### Fixed — a carriage return in a cell value no longer changes on the way through the format

XML obliges every parser to fold raw line endings, so a value with Windows
line endings silently changed on a round trip, and the hand-rolled fast parser
didn't even fold consistently with the standard one. Carriage returns are now
escaped on write and restored on read.

### Fixed — a re-filter command refuses encrypted input instead of quietly decrypting it

It previously accepted an encrypted file and, with no explicit output, could
overwrite it with the plaintext — burning the encryption key and leaving a
readable file still named as encrypted. It now refuses encrypted input
outright, by content as well as by filename.

---

## [1.19.0] — 2026-07-27

### Added — re-filter or re-version an existing TDTP file without a DB round-trip

A new command sibling to the CSV/HTML/XLSX converters, except the output stays
TDTP XML — filtering, sorting, projecting, or changing protocol version
without re-running the original database query.

---

## [1.18.3] — 2026-07-22

### Added — a SQL sink for the audit logger

Audit entries can now be written to their own SQL database, deliberately a
separate connection from the pipeline's own — reusing the same credentials
would let the audited process rewrite its own trail.

### Fixed — two real bugs found while wiring this up

Audit ID generation could collide under tight, I/O-free loops (fixed with an
atomic counter); a failed batch write left the same poisoned entries queued to
fail forever instead of being cleared; and the SQLite audit sink hit the same
missing-busy-timeout concurrency bug as the main adapter.

---

## [1.18.2] — 2026-07-22

### Fixed — the Python-facing library silently returned garbage for v1.5 encrypted packets

It had no awareness that section-level encryption exists, so it "successfully"
parsed an encrypted packet's ciphertext as one opaque row of data, with no
error. All read entry points now detect an encrypted packet and refuse it with
a clear error, since decrypting requires the full CLI plus a reachable key
server this library was never meant to talk to.

---

## [1.18.1] — 2026-07-22

### Security — two dependency vulnerabilities

Upgraded a text-processing library carrying an infinite-loop denial-of-service
reachable through XLSX and the PostgreSQL driver, and fixed the workspace's
toolchain pin, which had been silently letting builds use an older, vulnerable
Go toolchain than declared.

---

## [1.18.0] — 2026-07-22

### Added — TDTP v1.5: section-level encryption

Encryption redesigned to mirror how compression already works: instead of
wrapping the whole packet in an opaque binary blob, the query context, schema,
and data sections are each individually replaced with ciphertext while the
header stays plain, so routing and multi-part reassembly need no key.
Standalone encryption now produces this format by default; the legacy
whole-blob format is still available for consumers not yet updated.

### Fixed — two real bugs found via live end-to-end testing

A caller that skipped compression could leave the original plaintext rows
sitting in an internal fast-path field the writer preferred over the encrypted
data — a packet that looked encrypted while leaking every row in the clear.
And an embedded dictionary entry was written after the integrity hash was
already stamped, so any packet combining integrity and encryption failed
verification on import. Both fixed; caught by live round-trips against a real
key server, not unit tests alone.

---

## [1.17.2] — 2026-07-02

> Rebuild the shared library before upgrading — this release changes a C
> struct's binary layout.

### Fixed — JSON casing drift, a boolean serialization bug, and a v1.4 gate bypass in the shared library

JSON field names had drifted from the documented convention; the pandas
bridge wrote booleans in a spelling the framework's own validator rejects; and
stamping a packet with real integrity hashes never bumped its declared
version, so it read back as pre-1.4 and silently skipped the whole v1.4
security gate.

### Added — four previously unreachable exports, plus network-verifying integrity

Several functions were compiled into the library but had no Python binding
wired up, and there was no way for a non-Go consumer to verify a packet's
integrity hash against the key server rather than only locally.

### Changed — row storage in the C-struct API is now a flat buffer (breaking change)

The old per-row layout cost one cross-language call per cell, which made the
supposedly faster low-level API slower than the JSON one on real workloads.
Replaced with a single flat buffer plus an offsets array — this specifically
fixes the interpreter-boundary overhead; a native C consumer with no such
boundary in the loop is better off with the old per-row layout.

### Fixed — a write path trusted a caller-supplied row count instead of deriving it

A hand-assembled multi-part packet could declare a row count inconsistent
with its actual data with no error at write time. The count is now always
derived from the payload.

### Security — SQL injection in the PostgreSQL driver

Upgraded past a placeholder-confusion vulnerability with dollar-quoted string
literals, which required bumping the minimum Go version.

---

## [1.17.1] — 2026-06-15

### Fixed — loop guard conflict in parallel step execution

The "already running" check scoped only to source/target system, so
independent mappings sharing a target database blocked each other even though
they had nothing to do with one another. Now scoped to the specific mapping.
Also recovers gracefully from a corrupted loop-guard log left by a prior crash.

---

## [1.17.0] — 2026-06-15

### Added — multi-step workflow orchestration

Runs a sequence of CLI sub-commands defined in a YAML file, replacing
hand-written shell scripts for multi-stage pipelines — DAG execution with
parallel waves, and per-step error policies (stop/skip/retry).

---

## [1.16.1] — 2026-06-15

### Fixed — RabbitMQ daemon resilience

Four separate reliability bugs in listener daemon mode, found by comparing
against a production broker bridge: a dropped connection sent the consumer
into an infinite fast error loop instead of reconnecting; reconnection had no
backoff; there was no flow-control limit on how many messages the broker
could push at once; and dead-connection detection relied on a long default
heartbeat.

---

## [1.16.0] — 2026-06-15

### Added — a standalone listener daemon mode

Turns any mapping config into a persistent daemon: one long-lived broker
connection, processing messages in a continuous loop with requeue-on-failure
and graceful shutdown — no external coordinator process required.

---

## [1.15.0] — 2026-06-15

### Added — sourcing the field-mapping command from a broker queue

Reads a packet directly from a queue, remaps its fields per a mapping config,
and upserts into the target database — no staging table, no separate merge
procedure.

### Changed — the example consumer migrated fully to the new pattern

All remaining entity handlers in the travel-agency example moved off a legacy
three-step flow (staging table plus a stored-procedure merge) onto the
single-call pattern above.

---

## [1.14.0] — 2026-06-13

### Added — sourcing the field-mapping command from S3

Reads its input packet from S3-compatible object storage instead of a local
file only.

---

## [Unreleased] — feature/sprint4-map

### Added — cross-system field mapping

A new command reads a packet, remaps fields and enum values per a mapping
config, and upserts into a target database — on-demand record sync between
systems without a hand-written importer. Supports compressed and
key-server-encrypted input, and a loop guard preventing a mapping from
re-triggering itself.

### Fixed — a "no date" marker wasn't decoded to NULL on PostgreSQL import

The adapter honored the NULL marker but not the sentinel used for
Navision/MSSQL zero-dates, so it reached a date column raw and failed.

### Fixed — Cyrillic double-encoding on PostgreSQL import

Row values were accumulated byte by byte into a string, which re-encodes any
byte above ASCII as if it were its own character — double-encoding every
multi-byte UTF-8 character. Affected all non-ASCII PostgreSQL imports.

---

## [1.13.0] — 2026-06-12

### Refactoring — the visual pipeline tool aligned with the framework core

It no longer duplicates its own SQL and in-memory logic; it now delegates to
the same adapter and workspace code the CLI uses.

### Added — deploy a pipeline straight to the orchestrator

Writes a generated pipeline directly into the orchestrator's scenarios
directory, where it's picked up automatically.

---

## [1.12.0] — 2026-06-03

Operational maturity: air-gap enrollment, seat policy, structured audit log,
per-job artifacts, orchestrator LDAP auth, metrics, and a Docker deployment
stack.

### Added — CA operational maturity

Offline certificate issuance for isolated networks, a one-license-per-
environment seat policy, a mock clock for testing certificate auto-renewal
without waiting on real time, and an admin tool for issuing capability
certificates for unsafe pipeline operations.

### Added — observability and SIEM

A structured audit log (text or JSON, optional syslog sink), per-job output
artifacts retrievable from the orchestrator with a checksum, and LDAP
authentication for its API.

### Added — monitoring

Metrics for job counts, durations, queue depth, and schedule health, plus an
extended health endpoint suitable for a readiness probe.

### Added — a Docker deployment stack

Minimal worker and key-server images, and separate dev/prod compose files —
dev brings up a metrics dashboard; prod adds the CA and separates cache
instances by role.

### Fixed

A missing schema migration, an offline certificate that could incorrectly be
accepted at the online enrollment endpoint, use of a deprecated cache method,
and a private-key loader that only understood one of the two key formats
actually in use.

---

## [1.11.0] — 2026-06-02

Full trust chain closed: a hardware-anchored CA authorizes the runtime
environment via the key server, an offline license file governs CLI
capabilities, and the orchestrator gates scenario execution on both.

### Added — CA wiring, admin tooling, offline licensing, and orchestrator trust gates

The key server now authorizes itself against a CA on startup, with automatic
renewal. A new admin CLI issues and revokes licenses and certificates. A new
offline, signed license file governs which adapters, features, and row limits
a CLI binary may use — entirely without network access. The orchestrator gates
every scenario run against the intersection of what the license and the CA
session both permit.

---

## [1.10.0] — 2026-06-01

### Fixed — tail mode on SQL Server

Getting `--limit -N` right on MSSQL needed several passes: plain syntax
translation wasn't enough, the semantics needed a proper subquery, and
combining it with `--fields` could reference a column outside the projection.

### Added — key-server security hardening

A retrieval audit trail; the server mode is now cryptographically bound into a
key's signature rather than self-reported; the server secret is mandatory
unless explicitly opted out for development; and burned/expired keys are now
distinguishable states.

### Added — a CA server and an orchestrator service

A standalone certificate authority with challenge-response enrollment and a
DDoS-resistant handshake gate. A new orchestrator wraps pipeline execution
behind an HTTP API with schedule storage, templated parameters, and a REST
interface for managing schedules and job history.

---

## [1.9.7] — 2026-05-30

Python library modernization: a plain-verb facade API, CLI parity in-process,
and an Arrow columnar bridge.

### Added

An Arrow read/write bridge; a facade offering plain verbs instead of the
low-level prefixed API; several CLI operations made available in-process; and
matching additions to the C# wrapper.

### Fixed

A test-only export helper was accidentally excluded from the compiled
library; an inspect call lost the compact-format flag; and sort ignored its
direction argument.

---

## [1.9.6] — 2026-05-30

### Added — CSV export

Configurable delimiter, code page, and BOM, with the same integrity gate as
other consumer commands.

### Added — standalone encryption for every command

Previously pipeline-only; now available on any standalone export/import/
convert command, with automatic extension handling and burn-on-read
semantics.

### Added — the v1.4 security gate on every import path

Previously covered only CSV export; now covers every command that writes data
to a database.

### Fixed

An XLSX-sourced packet was created without a message ID; `--limit` failed
outright on older SQL Server compatibility levels; and a pipeline's fast-path
row storage caused rows to silently vanish on some export paths.

### Performance

Regex-based filtering and schema field lookups in the in-memory query engine,
and the compact-format encoder/decoder, were both sped up by caching and
avoiding per-row allocation.

---

## [1.9.5] — 2026-05-25

### Added

CSV export; short flag aliases; and TDTP v1.4 integrity — hashes stamped into
the packet and optionally registered with a key-server notary for
consumer-side verification.

---

## [1.9.4] — 2026-05-20

### Added

A dictionary section in the schema for token-compressing repeated long
strings; a new streaming SVG-to-TDTP converter; and a row-limit safety valve
for the in-memory fallback path when SQL pushdown fails.

### Fixed

An MSSQL table name containing special characters broke query generation and
silently fell back to a full unbounded in-memory scan; a stray timezone
suffix broke MSSQL datetime literals; and the SQL-pushdown fallback now warns
instead of failing silently.

---

## [1.9.3] — 2026-05-08

### Added

Every pipeline-exported packet now carries the pipeline's name and the
variables used to produce it; a new flag lets an importer verify those
variables match expectations before touching the database; and pipeline
configs can now take parameters directly from the command line, substituted
into SQL and YAML fields with the existing SQL validator still guarding
against injection.

### Fixed

The NULL marker wasn't recognized before parsing a timestamp value on
PostgreSQL or MSSQL import, so a literal marker reached the database driver
and failed.

---

## [1.9.2] — 2026-04-21

### Added

Full CLI integration test coverage for the MySQL adapter, matching the
structure already established for SQLite and PostgreSQL.

---

## [1.9.1] — 2026-04-07

### Fixed

PostgreSQL's time-of-day type failed to export — it was mapped to a subtype
the converter didn't actually handle. Fixed, along with making the test
fixtures' random data deterministic.

---

## [1.9.0] — 2026-04-06

### Message broker — production release

Kafka export/import moves from beta to production-ready: packets are
compressed and serialized in parallel, sent in a single batched write instead
of one round trip per packet, and import decompresses in parallel while
committing a single offset that covers everything before it. A new raw
pass-through mode saves broker messages verbatim, useful for recovery.

### Changed

Multi-part broker imports are now atomic by default; an opt-in streaming mode
trades that atomicity for constant memory on very large batches.

### Fixed

Field names containing spaces or commas weren't parseable in `--fields`, and
the same names produced invalid SQL in a projection — both now go through the
same bracket-quoting the WHERE clause already supported.

---

## [1.8.2] — 2026-04-05

### Performance — meaningfully faster import

Parts are now processed one at a time instead of all buffered in memory
first, keeping memory constant regardless of part count; row splitting for
the unescaped common case avoids per-field allocation; stateless helper
structs stopped being reallocated on every row; and the SQLite batch insert is
now prepared once and reused.

---

## [1.8.1-beta] — 2026-04-02

### Added

A field-name sanitizer for importing into databases that reject the source
system's column names — transliteration plus a symbol-replacement map,
applied only on import so export always preserves the original names; and
bracket-quoted identifier syntax in the query language for names containing
spaces or special characters.

---

## [1.8.0-beta] — 2026-03-31

### Added

S3-compatible object storage as a source and destination; a dry-run integrity
check command requiring no database connection; a config-file default for the
compression algorithm; and full CLI integration test suites for the SQLite
and PostgreSQL adapters.

---

## [1.7.1-beta] — 2025 Q4

### Added

The TDTP compact format, column projection, a metadata-inspection command, a
streaming consumer daemon, repeatable and IN-capable filtering, tail-mode
limits, special-value markers for NULL/NaN/infinity/zero-date, RabbitMQ and
MSMQ broker support, the key-server encryption layer, a standalone HTTP
viewer for encrypted data, and initial Python and C# bindings.

### Fixed

A cluster of row-count and fast-path regressions from the same period.

---

## [1.7.0] — 2025 Q4

### Added

kanzi compression, column projection on export, MSMQ broker support, and a
configurable maximum packet size.

---

## [1.6.0] — 2025 Q3

### Added

SQL-style filtering; the ETL pipeline framework; an MS Access adapter; kanzi
compression; checksums; pagination; and HTML/XLSX export and import.

---

## Version History Summary

| Version | Highlights |
|---------|-----------|
| 1.12.0 | Air-gap offline cert, seat policy, structured audit log, per-job artifacts, orchestrator LDAP auth, metrics, Docker stack |
| 1.11.0 | Full trust chain: CA → key server → license file → orchestrator dual gate; admin CLI; offline license engine |
| 1.10.0 | Tail-mode fix on MSSQL, burn marker, mode-bound HMAC, mandatory server secret, CA server, orchestrator with schedule DB |
| 1.9.7 | Arrow columnar bridge, facade API, CLI parity in-process, C# wrapper parity |
| 1.9.6 | CSV export, MSSQL tail-mode fix, XLSX message-ID fix, row-loss fix, faster filtering and compact format, standalone encryption, v1.4 security gate everywhere |
| 1.9.5 | Shorthand flags, v1.4 integrity + key-server notary |
| 1.9.4 | Schema dictionary, SVG converter, MSSQL full-scan fix, fallback row limit |
| 1.9.3 | Pipeline context in packet header, variable-expectation check, pipeline variables |
| 1.9.2 | MySQL adapter — full CLI test coverage |
| 1.9.1 | PostgreSQL time type fix, deterministic test data |
| 1.9.0 | Kafka production-ready, parallel compress/decompress, batched sends, raw pass-through import, streaming import mode |
| 1.8.2 | Faster import, streaming import, prepared-statement reuse, embedded help files |
| 1.8.1-beta | Field-name sanitization, bracket-quoted identifiers |
| 1.8.0-beta | S3 object storage, dry-run integrity check, compression config default, SQLite+PostgreSQL CLI test suites |
| 1.7.1-beta | Compact format, inspect command, listener daemon, special-value markers, key-server pipeline encryption |
| 1.7.0 | kanzi compression, field projection, MSMQ, configurable packet size |
| 1.6.0 | Query-language filtering, ETL pipeline, Access adapter, checksums, XLSX/HTML viewer |
| 1.3.1 | TDTP protocol v1.3.1 — compact format specification |
