package diff

import (
	"strings"
	"testing"

	"github.com/aBITnav/csql/internal/schema"
)

func TestCompareDetectsDriftAndGeneratesSafeLintedMigration(t *testing.T) {
	staging := []schema.TableDef{
		{
			Schema: "public", Name: "orders", ApproxRows: 1000,
			Columns: []schema.ColumnDef{
				{Name: "id", Type: "bigint", PrimaryKey: true},
				{Name: "status", Type: "text", Nullable: false},
				{Name: "currency", Type: "varchar(3)", Nullable: false},
				{Name: "customer_id", Type: "bigint", Nullable: true, ForeignKey: "customers.id"},
			},
			Indexes: []string{"orders_pkey", "idx_orders_status"},
		},
		{
			Schema: "public", Name: "invoices",
			Columns: []schema.ColumnDef{
				{Name: "id", Type: "bigint", PrimaryKey: true},
				{Name: "total_cents", Type: "bigint", Nullable: false},
			},
		},
	}

	prod := []schema.TableDef{
		{
			Schema: "public", Name: "orders", ApproxRows: 2_000_000,
			Columns: []schema.ColumnDef{
				{Name: "id", Type: "bigint", PrimaryKey: true},
				{Name: "status", Type: "text", Nullable: true},
				{Name: "legacy_code", Type: "text", Nullable: true},
			},
			Indexes: []string{"orders_pkey", "idx_orders_old"},
		},
		{
			Schema: "public", Name: "temp_backup",
			Columns: []schema.ColumnDef{{Name: "id", Type: "bigint", PrimaryKey: true}},
		},
	}

	rep := Compare("staging", staging, "prod", prod)
	if !rep.HasDrift {
		t.Fatal("expected HasDrift=true")
	}
	if len(rep.AddedTables) != 1 || rep.AddedTables[0] != "public.invoices" {
		t.Fatalf("expected AddedTables=[public.invoices], got %v", rep.AddedTables)
	}
	if len(rep.DroppedTables) != 1 || rep.DroppedTables[0] != "public.temp_backup" {
		t.Fatalf("expected DroppedTables=[public.temp_backup], got %v", rep.DroppedTables)
	}
	if len(rep.TableDiffs) != 1 || len(rep.TableDiffs[0].ColumnChanges) != 4 {
		t.Fatalf("expected 4 column changes on orders, got %+v", rep.TableDiffs)
	}
	for _, want := range []string{
		"SET lock_timeout = '3s';",
		"CREATE TABLE IF NOT EXISTS public.invoices",
		"NOT VALID;",
		"VALIDATE CONSTRAINT",
		"DROP INDEX CONCURRENTLY IF EXISTS idx_orders_old;",
	} {
		if !strings.Contains(rep.MigrationSQL, want) {
			t.Errorf("generated MigrationSQL missing %q:\n%s", want, rep.MigrationSQL)
		}
	}
	if rep.LintReport == nil || !rep.LintReport.Safe {
		t.Fatalf("expected auto-generated drift SQL to pass zero-downtime linter safely, got %+v", rep.LintReport)
	}
}

func TestCompareIdenticalSchemasHasNoDrift(t *testing.T) {
	tbls := []schema.TableDef{
		{
			Schema: "public", Name: "users",
			Columns: []schema.ColumnDef{{Name: "id", Type: "bigint", PrimaryKey: true}},
		},
	}
	rep := Compare("staging", tbls, "prod", tbls)
	if rep.HasDrift || rep.MigrationSQL != "" {
		t.Fatalf("expected zero drift, got %+v", rep)
	}
}
