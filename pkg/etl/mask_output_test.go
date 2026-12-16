package etl

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ruslano69/tdtp-framework/pkg/core/packet"
	"github.com/ruslano69/tdtp-framework/pkg/processors"
)

func maskConfig(fields map[string]any) []processors.Config {
	return []processors.Config{{Type: "field_masker", Params: map[string]any{"fields": fields}}}
}

// Опечатка в имени поля останавливает выгрузку, а не выпускает открытые данные.
func TestPipelineMask_UnknownFieldFails(t *testing.T) {
	config, destination := xlsxPipeline(t)
	config.Processors.PreExport = maskConfig(map[string]any{"surnmae": "stars"})
	err := NewProcessor(config).Execute(context.Background())
	if err == nil || !strings.Contains(err.Error(), "surnmae") {
		t.Fatalf("want an error naming the field, got %v", err)
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("output must not be written: %v", err)
	}
}

// Маска — только представление результата: отбор, сортировка и вычисления в transform идут по полным
// значениям, а замаскированная числовая колонка объявляется TEXT, и NULL в ней остаётся NULL.
func TestPipelineMask_OnlyFinalOutput(t *testing.T) {
	dir := t.TempDir()
	database := filepath.Join(dir, "in.db")
	db, err := sql.Open("sqlite", database)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE pay (id INTEGER, salary INTEGER); INSERT INTO pay VALUES (1,100000),(2,200000),(3,300000),(4,NULL)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(dir, "out.tdtp.xml")
	config := &PipelineConfig{
		Name:      "mask-final",
		Sources:   []SourceConfig{{Name: "pay", Type: "sqlite", DSN: database, Query: "SELECT id, salary FROM pay"}},
		Workspace: WorkspaceConfig{Type: "sqlite", Mode: ":memory:"},
		Transform: TransformConfig{ResultTable: "result", SQL: "SELECT id, salary, id * 10 AS rank FROM pay " +
			"WHERE salary IS NULL OR salary > 150000 ORDER BY salary IS NULL, salary"},
		Output: OutputConfig{Type: "tdtp", TDTP: &TDTPOutputConfig{Format: "xml", Destination: destination}},
	}
	config.Processors.PreExport = maskConfig(map[string]any{"salary": "stars"})
	config.SetDefaults()
	runPipeline(t, config)

	pkt, err := packet.NewParser().ParseFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	types := map[string]string{}
	for _, f := range pkt.Schema.Fields {
		types[f.Name] = f.Type
	}
	if types["salary"] != processors.MaskedFieldType || types["id"] == processors.MaskedFieldType {
		t.Fatalf("unexpected types: %v", types)
	}
	rows := pkt.GetRows()
	if len(rows) != 3 || rows[0][0] != "2" || rows[0][1] != "******" || rows[1][0] != "3" || rows[0][2] != "20" {
		t.Fatalf("filter and sort must see full values: %q", rows)
	}
	if rows[2][1] != packet.NullMarkerOf(pkt.Schema.Fields[1]) {
		t.Fatalf("NULL must stay NULL: %q", rows[2])
	}
}
