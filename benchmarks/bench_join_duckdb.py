#!/usr/bin/env python3
"""
Scenario 3 — Python + DuckDB JOIN benchmark.

Reads three TDTP XML files exported from bench_join.db (Users, Orders, Products),
loads them into DuckDB in-memory via pyarrow or direct XML scan, then runs the
same 3-table JOIN used in the Go benchmark.

Usage:
  python3 benchmarks/bench_join_duckdb.py [path/to/bench_join.db]

Requirements:
  pip install duckdb pyarrow
"""

import sys
import time
import sqlite3
import tempfile
import os

try:
    import duckdb
    import pyarrow as pa
except ImportError as e:
    print(f"Missing dependency: {e}")
    print("Install with: pip install duckdb pyarrow")
    sys.exit(1)

DB_PATH = "/tmp/claude-0/s/239888079539/scratchpad/bench_join.db"
if len(sys.argv) > 1:
    DB_PATH = sys.argv[1]

JOIN_SQL = """
SELECT u.Name, u.City, o.OrderID, o.Amount, o.Status,
       p.Name AS Product, p.Category, p.Price
FROM Orders o
JOIN Users    u ON o.UserID    = u.ID
JOIN Products p ON o.ProductID = p.ProductID
WHERE u.IsActive = 1
ORDER BY o.Amount DESC
"""


def read_sqlite_to_arrow(db_path: str, table: str) -> pa.Table:
    """Read a SQLite table into a PyArrow table (via Python sqlite3)."""
    conn = sqlite3.connect(db_path)
    cur = conn.execute(f"SELECT * FROM {table}")
    col_names = [d[0] for d in cur.description]
    rows = cur.fetchall()
    conn.close()

    if not rows:
        return pa.table({c: [] for c in col_names})

    cols = {col_names[i]: [r[i] for r in rows] for i in range(len(col_names))}
    return pa.table(cols)


def bench_duckdb(db_path: str, runs: int = 5) -> tuple[float, float, int]:
    """Run DuckDB JOIN benchmark, return (avg_ms, min_ms, row_count)."""
    # Load tables as Arrow once (outside the timed loop — simulates pre-loaded data)
    # For a fair comparison with the TDTP round-trip we include the load in the timer.
    times = []
    row_count = 0

    for _ in range(runs):
        t0 = time.perf_counter()

        # --- load phase: SQLite → Arrow tables --------------------------------
        users_arr    = read_sqlite_to_arrow(db_path, "Users")
        orders_arr   = read_sqlite_to_arrow(db_path, "Orders")
        products_arr = read_sqlite_to_arrow(db_path, "Products")

        # --- query phase: DuckDB JOIN on Arrow tables -------------------------
        con = duckdb.connect()
        # Register Arrow tables — zero-copy, DuckDB reads buffers directly
        con.register("Users",    users_arr)
        con.register("Orders",   orders_arr)
        con.register("Products", products_arr)

        result = con.execute(JOIN_SQL).fetchall()
        row_count = len(result)
        con.close()

        elapsed_ms = (time.perf_counter() - t0) * 1000
        times.append(elapsed_ms)

    avg_ms = sum(times) / len(times)
    min_ms = min(times)
    return avg_ms, min_ms, row_count


def bench_duckdb_sqlite_scan(db_path: str, runs: int = 5) -> tuple[float, float, int]:
    """DuckDB with native sqlite_scan extension (no Arrow conversion)."""
    times = []
    row_count = 0

    for _ in range(runs):
        t0 = time.perf_counter()

        con = duckdb.connect()
        try:
            con.execute("INSTALL sqlite; LOAD sqlite;")
        except Exception:
            pass  # already installed

        users_sql    = f"SELECT * FROM sqlite_scan('{db_path}', 'Users')"
        orders_sql   = f"SELECT * FROM sqlite_scan('{db_path}', 'Orders')"
        products_sql = f"SELECT * FROM sqlite_scan('{db_path}', 'Products')"

        query = f"""
        SELECT u.Name, u.City, o.OrderID, o.Amount, o.Status,
               p.Name AS Product, p.Category, p.Price
        FROM ({orders_sql}) o
        JOIN ({users_sql})    u ON o.UserID    = u.ID
        JOIN ({products_sql}) p ON o.ProductID = p.ProductID
        WHERE u.IsActive = 1
        ORDER BY o.Amount DESC
        """
        result = con.execute(query).fetchall()
        row_count = len(result)
        con.close()

        elapsed_ms = (time.perf_counter() - t0) * 1000
        times.append(elapsed_ms)

    avg_ms = sum(times) / len(times)
    min_ms = min(times)
    return avg_ms, min_ms, row_count


if __name__ == "__main__":
    print(f"DuckDB {duckdb.__version__}  •  PyArrow {pa.__version__}")
    print(f"Database: {DB_PATH}\n")

    runs = 5
    print(f"{'Scenario':<45}  {'Avg':>8}  {'Min':>8}  {'Rows':>6}")
    print("-" * 75)

    avg, mn, rows = bench_duckdb(DB_PATH, runs)
    print(f"{'3a. DuckDB + Arrow (sqlite3→Arrow→DuckDB)':<45}  {avg:>7.1f}ms  {mn:>7.1f}ms  {rows:>6}")

    try:
        avg2, mn2, rows2 = bench_duckdb_sqlite_scan(DB_PATH, runs)
        print(f"{'3b. DuckDB sqlite_scan (native extension)':<45}  {avg2:>7.1f}ms  {mn2:>7.1f}ms  {rows2:>6}")
    except Exception as e:
        print(f"3b. DuckDB sqlite_scan: FAILED — {e}")

    print()
    print("Go benchmark results (from bench_join, 5000 users / 50k orders / 200 products):")
    print("  2. Direct SQLite JOIN (Go):   ~130ms avg  ~122ms min")
    print("  1. TDTP round-trip (Go):      ~624ms avg  ~594ms min  (export+parse+load+query)")
