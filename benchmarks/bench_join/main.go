// bench_join: compare three JOIN strategies for 3 related tables.
//
//   Scenario 1 — TDTP round-trip:
//     SQLite source → export each table as TDTP packets (in-memory bytes) →
//     parse back → load into SQLite :memory: → JOIN query
//
//   Scenario 2 — Direct SQLite (baseline):
//     JOIN query straight on the source SQLite file
//
// Run:
//   go build -tags nokafka,nosqlite -o /tmp/bench_join ./benchmarks/bench_join/
//   /tmp/bench_join /path/to/bench_join.db
package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"time"

	sqliteadapter "github.com/ruslano69/tdtp-framework/pkg/adapters/sqlite"
	"github.com/ruslano69/tdtp-framework/pkg/core/packet"
	_ "modernc.org/sqlite"
)

const joinSQL = `
SELECT u.Name, u.City, o.OrderID, o.Amount, o.Status,
       p.Name AS Product, p.Category, p.Price
FROM Orders o
JOIN Users    u ON o.UserID    = u.ID
JOIN Products p ON o.ProductID = p.ProductID
WHERE u.IsActive = 1
ORDER BY o.Amount DESC
`

func main() {
	dbPath := "/tmp/claude-0/s/239888079539/scratchpad/bench_join.db"
	if len(os.Args) > 1 {
		dbPath = os.Args[1]
	}

	fmt.Printf("Database: %s\n\n", dbPath)

	// warm-up read so OS cache is hot for both scenarios
	warmup(dbPath)

	runs := 5
	fmt.Printf("%-38s  %8s  %8s  %6s\n", "Scenario", "Avg", "Min", "Rows")
	fmt.Println("----------------------------------------------------------------------")

	// Scenario 2 — Direct SQLite JOIN (baseline)
	{
		avg, min, rows := runN(runs, func() (int, error) {
			return benchDirect(dbPath)
		})
		fmt.Printf("%-38s  %8s  %8s  %6d\n", "2. Direct SQLite JOIN", avg, min, rows)
	}

	// Scenario 1 — TDTP round-trip + SQLite :memory: JOIN
	{
		avg, min, rows := runN(runs, func() (int, error) {
			return benchTDTPRoundtrip(dbPath)
		})
		fmt.Printf("%-38s  %8s  %8s  %6d\n", "1. TDTP round-trip + mem JOIN", avg, min, rows)
	}

	fmt.Println()
	fmt.Println("Note: Python + DuckDB benchmark → run bench_join_duckdb.py")
}

// ---- Scenario 2: direct query on source file --------------------------------

func benchDirect(dbPath string) (int, error) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return 0, err
	}
	defer func() { _ = db.Close() }()
	return queryDB(context.Background(), db, joinSQL)
}

func queryDB(ctx context.Context, db *sql.DB, query string) (int, error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()

	cols, _ := rows.Columns()
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	var n int
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return 0, err
		}
		n++
	}
	return n, rows.Err()
}

func bulkInsert(ctx context.Context, db *sql.DB, table string, schema packet.Schema, rows [][]string) error {
	if len(rows) == 0 {
		return nil
	}
	ncols := len(schema.Fields)
	cols := make([]string, ncols)
	for i, f := range schema.Fields {
		cols[i] = `"` + f.Name + `"`
	}
	ph := "(" + strings.Repeat("?,", ncols)[:ncols*2-1] + ")"
	q := fmt.Sprintf("INSERT INTO %q (%s) VALUES %s", table, strings.Join(cols, ","), ph)

	// Prepared statement + explicit transaction: parse once, commit once.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	stmt, err := tx.PrepareContext(ctx, q)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()

	args := make([]any, ncols)
	for _, row := range rows {
		for i := 0; i < ncols; i++ {
			if i < len(row) {
				args[i] = row[i]
			} else {
				args[i] = nil
			}
		}
		if _, err := stmt.ExecContext(ctx, args...); err != nil {
			return err
		}
	}

	committed = true
	return tx.Commit()
}

// ---- Scenario 1: TDTP round-trip + SQLite :memory: JOIN --------------------

func benchTDTPRoundtrip(dbPath string) (int, error) {
	ctx := context.Background()

	// --- export phase: source SQLite → TDTP packets (bytes) -----------------
	src, err := sqliteadapter.NewAdapter(dbPath)
	if err != nil {
		return 0, fmt.Errorf("open source: %w", err)
	}
	defer func() { _ = src.Close(ctx) }()

	tables := []string{"Users", "Orders", "Products"}
	type tableData struct {
		name   string
		schema packet.Schema
		parts  [][]byte
	}
	exported := make([]tableData, 0, len(tables))

	gen := packet.NewGenerator()

	for _, tbl := range tables {
		schema, err := src.GetTableSchema(ctx, tbl)
		if err != nil {
			return 0, fmt.Errorf("schema %s: %w", tbl, err)
		}
		rows, err := src.ReadAllRows(ctx, tbl, schema)
		if err != nil {
			return 0, fmt.Errorf("read %s: %w", tbl, err)
		}
		pkts, err := gen.GenerateReference(tbl, schema, rows)
		if err != nil {
			return 0, fmt.Errorf("generate %s: %w", tbl, err)
		}
		parts := make([][]byte, 0, len(pkts))
		for _, pkt := range pkts {
			var buf bytes.Buffer
			if err := gen.WriteToWriter(pkt, &buf); err != nil {
				return 0, fmt.Errorf("serialize %s: %w", tbl, err)
			}
			parts = append(parts, buf.Bytes())
		}
		exported = append(exported, tableData{tbl, schema, parts})
	}

	// --- parse phase: bytes → DataPackets (collect all parts) ----------------
	parser := packet.NewParser()
	type parsed struct {
		name   string
		schema packet.Schema
		rows   [][]string
	}
	parsedTables := make([]parsed, 0, len(exported))

	for _, e := range exported {
		var allRows [][]string
		var schema packet.Schema
		for _, part := range e.parts {
			pkt, err := parser.ParseBytes(part)
			if err != nil {
				return 0, fmt.Errorf("parse %s: %w", e.name, err)
			}
			schema = pkt.Schema
			allRows = append(allRows, pkt.GetRows()...)
		}
		parsedTables = append(parsedTables, parsed{e.name, schema, allRows})
	}

	// --- load phase: DataPackets → SQLite :memory: ---------------------------
	memDB, err := sqliteadapter.NewAdapter(":memory:")
	if err != nil {
		return 0, fmt.Errorf("open memory: %w", err)
	}
	defer func() { _ = memDB.Close(ctx) }()

	db := memDB.DB()
	for _, pt := range parsedTables {
		if err := memDB.CreateTable(ctx, pt.name, pt.schema); err != nil {
			return 0, fmt.Errorf("create %s: %w", pt.name, err)
		}
		if err := bulkInsert(ctx, db, pt.name, pt.schema, pt.rows); err != nil {
			return 0, fmt.Errorf("insert %s: %w", pt.name, err)
		}
	}

	// --- query phase: JOIN on the populated :memory: DB ----------------------
	return queryDB(ctx, db, joinSQL)
}

// ---- helpers ----------------------------------------------------------------

func warmup(dbPath string) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return
	}
	defer func() { _ = db.Close() }()
	var n int
	_ = db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM Orders").Scan(&n)
}

func runN(n int, fn func() (int, error)) (avg, min time.Duration, rows int) {
	var total time.Duration
	minD := time.Duration(1<<63 - 1)
	for i := 0; i < n; i++ {
		t0 := time.Now()
		r, err := fn()
		d := time.Since(t0)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			continue
		}
		rows = r
		total += d
		if d < minD {
			minD = d
		}
	}
	return total / time.Duration(n), minD, rows
}
