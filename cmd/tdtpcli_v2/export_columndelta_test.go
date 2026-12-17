package main

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeSequenceDB creates a table whose integer key is a long run of large,
// consecutive values, the shape a delta step shrinks.
func writeSequenceDB(t *testing.T, rows int) (dir, cfg string) {
	t.Helper()
	dir = t.TempDir()
	dbPath := filepath.Join(dir, "seq.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE events (ID INTEGER PRIMARY KEY, Kind TEXT)`); err != nil {
		t.Fatal(err)
	}
	tx, _ := db.Begin()
	for i := 0; i < rows; i++ {
		if _, err := tx.Exec(`INSERT INTO events VALUES (?, ?)`, 1000000000+i, fmt.Sprintf("k%d", i%3)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	cfg = filepath.Join(dir, "seq.yaml")
	if err := os.WriteFile(cfg, []byte("database:\n  type: sqlite\n  database: "+dbPath+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, cfg
}

func TestExportCmd_ColumnDelta(t *testing.T) {
	for _, algo := range []string{"zstd", "kanzi"} {
		t.Run(algo, func(t *testing.T) {
			dir, cfg := writeSequenceDB(t, 5000)
			out := filepath.Join(dir, "d.tdtp.xml")
			code, _, stderr := runApp(t, "--config", cfg, "export", "events", "--output", out,
				"--columnar", "--compress", "--compress-algo", algo, "--column-delta")
			if code != ExitOK {
				t.Fatalf("exit = %d: %s", code, stderr)
			}
			data, _ := os.ReadFile(out)
			if !strings.Contains(string(data), `compression="`+algo+`-col-delta-v1"`) {
				t.Fatalf("expected %s-col-delta-v1 in output", algo)
			}

			// The delta file must read back to exactly the source rows.
			rt := filepath.Join(dir, "rt.db")
			rtCfg := filepath.Join(dir, "rt.yaml")
			if err := os.WriteFile(rtCfg, []byte("database:\n  type: sqlite\n  database: "+rt+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if code, _, se := runApp(t, "--config", rtCfg, "import", out); code != ExitOK {
				t.Fatalf("import exit = %d: %s", code, se)
			}
			db, err := sql.Open("sqlite", rt)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			var n int
			var lo, hi int64
			if err := db.QueryRow(`SELECT COUNT(*), MIN(ID), MAX(ID) FROM events`).Scan(&n, &lo, &hi); err != nil {
				t.Fatal(err)
			}
			if n != 5000 || lo != 1000000000 || hi != 1000004999 {
				t.Errorf("round trip: n=%d min=%d max=%d", n, lo, hi)
			}
			if code, _, se := runApp(t, "test", out); code != ExitOK {
				t.Errorf("test exit = %d: %s", code, se)
			}
		})
	}
}

func TestExportCmd_ColumnDeltaNeedsColumnarAndCompress(t *testing.T) {
	dir, cfg := writeSequenceDB(t, 10)
	for _, args := range [][]string{
		{"--compress", "--column-delta"},
		{"--columnar", "--column-delta"},
	} {
		out := filepath.Join(dir, "x.tdtp.xml")
		argv := append([]string{"--config", cfg, "export", "events", "--output", out}, args...)
		if code, _, _ := runApp(t, argv...); code == ExitOK {
			t.Errorf("%v: expected a refusal", args)
		}
	}
}
