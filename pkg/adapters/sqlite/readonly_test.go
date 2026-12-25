package sqlite

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ruslano69/tdtp-framework/pkg/adapters"
	"github.com/ruslano69/tdtp-framework/pkg/adapters/base"
)

func TestReadOnlyFieldsNeedTheFlag(t *testing.T) {
	ctx := context.Background()
	a, err := adapters.New(ctx, adapters.Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "ro.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close(ctx) }()
	for _, sql := range []string{
		`CREATE TABLE t (id INTEGER PRIMARY KEY AUTOINCREMENT, a INTEGER,
			v INTEGER GENERATED ALWAYS AS (a * 2) VIRTUAL, s INTEGER GENERATED ALWAYS AS (a * 3) STORED)`,
		`INSERT INTO t (a) VALUES (10)`,
	} {
		if _, err := a.(*Adapter).db.ExecContext(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		include       bool
		columns, rows string
	}{
		{false, "id,a", "1|10"},
		{true, "id,a,v,s", "1|10|20|30"},
	} {
		packets, err := a.ExportTable(base.WithIncludeReadOnlyFields(ctx, tc.include), "t")
		if err != nil {
			t.Fatal(err)
		}
		var columns []string
		for _, f := range packets[0].Schema.Fields {
			columns = append(columns, f.Name)
		}
		if got := strings.Join(columns, ","); got != tc.columns {
			t.Errorf("include=%v: columns %s, want %s", tc.include, got, tc.columns)
		}
		if got := strings.Join(packets[0].GetRows()[0], "|"); got != tc.rows {
			t.Errorf("include=%v: row %s, want %s", tc.include, got, tc.rows)
		}
	}
}
