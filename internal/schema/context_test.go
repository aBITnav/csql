package schema

import (
	"strings"
	"testing"

	"github.com/aBITnav/csql/internal/instance"
)

func sampleTables() []TableDef {
	return []TableDef{
		{
			Schema: "public", Name: "users", ApproxRows: 50000, SizeHuman: "24.0 MiB",
			Columns: []ColumnDef{
				{Name: "id", Type: "bigint", PrimaryKey: true},
				{Name: "email", Type: "text", PII: "EMAIL"},
			},
			Indexes: []string{"users_pkey", "idx_users_email"},
		},
		{
			Schema: "public", Name: "orders", ApproxRows: 250000, SizeHuman: "180.0 MiB",
			Columns: []ColumnDef{
				{Name: "id", Type: "bigint", PrimaryKey: true},
				{Name: "user_id", Type: "bigint", ForeignKey: "users.id"},
				{Name: "status", Type: "text"},
			},
		},
		{
			Schema: "public", Name: "order_items", ApproxRows: 900000, SizeHuman: "410.0 MiB",
			Columns: []ColumnDef{
				{Name: "id", Type: "bigint", PrimaryKey: true},
				{Name: "order_id", Type: "bigint", ForeignKey: "orders.id"},
				{Name: "product_id", Type: "bigint", ForeignKey: "products.id"},
			},
		},
		{
			Schema: "public", Name: "products", ApproxRows: 10000, SizeHuman: "4.0 MiB",
			Columns: []ColumnDef{
				{Name: "id", Type: "bigint", PrimaryKey: true},
				{Name: "sku", Type: "text"},
			},
		},
		{
			Schema: "public", Name: "audit_logs", ApproxRows: 5000000, SizeHuman: "2.1 GiB",
			Columns: []ColumnDef{
				{Name: "id", Type: "bigint", PrimaryKey: true},
			},
		},
	}
}

func TestFilterNeighborhoodUndirectedHops(t *testing.T) {
	all := sampleTables()

	// Depth 0: only seed table
	d0 := FilterNeighborhood(all, []string{"public.orders"}, 0)
	if len(d0) != 1 || d0[0].Name != "orders" {
		t.Fatalf("depth 0 expected [orders], got %+v", d0)
	}

	// Depth 1 from orders: orders + users (outgoing FK) + order_items (incoming FK), NOT products or audit_logs
	d1 := FilterNeighborhood(all, []string{"orders"}, 1)
	if len(d1) != 3 {
		t.Fatalf("depth 1 expected 3 tables (order_items, orders, users), got %d: %+v", len(d1), d1)
	}

	// Depth 2 from orders reaches products via order_items, still excludes disconnected audit_logs
	d2 := FilterNeighborhood(all, []string{"orders"}, 2)
	if len(d2) != 4 {
		t.Fatalf("depth 2 expected 4 tables, got %d", len(d2))
	}
	for _, tbl := range d2 {
		if tbl.Name == "audit_logs" {
			t.Fatal("disconnected audit_logs should not appear in FK neighborhood")
		}
	}
}

func TestRenderCompactAndMermaid(t *testing.T) {
	g := Graph{
		Engine:       instance.EnginePostgres,
		Database:     "shop",
		TotalTables:  5,
		SelectedSeed: []string{"orders"},
		Depth:        1,
		Tables:       FilterNeighborhood(sampleTables(), []string{"orders"}, 1),
	}

	compact, truncated := RenderCompact(g, 0)
	if truncated {
		t.Fatal("did not expect truncation with maxTokens=0")
	}
	for _, want := range []string{"public.users", "PII:EMAIL", "FK->users.id", "idx_users_email"} {
		if !strings.Contains(compact, want) {
			t.Fatalf("compact digest missing %q:\n%s", want, compact)
		}
	}

	// Strict token budget triggers clean truncation notice
	small, wasTrunc := RenderCompact(g, 40)
	if !wasTrunc || !strings.Contains(small, "truncated at --max-tokens=40") {
		t.Fatalf("expected truncation at 40 tokens, got truncated=%v:\n%s", wasTrunc, small)
	}

	mermaid := RenderMermaid(g)
	if !strings.HasPrefix(mermaid, "erDiagram\n") || !strings.Contains(mermaid, "orders }o--|| users : user_id") {
		t.Fatalf("unexpected Mermaid output:\n%s", mermaid)
	}
}

func TestExtractTablesFromDiffText(t *testing.T) {
	diff := `
+ SELECT * FROM public.orders JOIN users ON users.id = orders.user_id
+ UPDATE "invoices" SET paid = true
+ model Account { @@map("billing_accounts") }
+ __tablename__ = 'sessions'
+ export const t = pgTable('feature_flags', {})
`
	got := ExtractTablesFromDiffText(diff)
	joined := strings.Join(got, ",")
	for _, want := range []string{"billing_accounts", "feature_flags", "invoices", "orders", "sessions", "users"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected table %q in extracted list %v", want, got)
		}
	}
}
