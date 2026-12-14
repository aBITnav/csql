package instance

import (
	"strings"
	"testing"
)

func TestParseConnectionName(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    ConnectionName
		wantErr bool
	}{
		{
			name:  "standard project",
			input: "my-gcp-project:us-central1:prod-pg-01",
			want:  ConnectionName{Project: "my-gcp-project", Region: "us-central1", Instance: "prod-pg-01"},
		},
		{
			name:  "domain-scoped project",
			input: "example.com:prod-project:europe-west1:orders-db",
			want:  ConnectionName{Project: "example.com:prod-project", Region: "europe-west1", Instance: "orders-db"},
		},
		{
			name:  "whitespace trimmed",
			input: "  my-proj-123:asia-south1:db1  ",
			want:  ConnectionName{Project: "my-proj-123", Region: "asia-south1", Instance: "db1"},
		},
		{name: "empty", input: "", wantErr: true},
		{name: "too few segments", input: "my-project:us-central1", wantErr: true},
		{name: "invalid region", input: "my-project:invalid_region:db1", wantErr: true},
		{name: "uppercase instance", input: "my-project:us-central1:DB1", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseConnectionName(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %+v", tc.input, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
			if got.String() != strings.TrimSpace(tc.input) {
				t.Fatalf("String()=%q, want %q", got.String(), strings.TrimSpace(tc.input))
			}
		})
	}
}

func TestFormatIAMUsername(t *testing.T) {
	tests := []struct {
		email  string
		engine Engine
		want   string
	}{
		{"alice@example.com", EnginePostgres, "alice@example.com"},
		{"app-sa@my-proj.iam.gserviceaccount.com", EnginePostgres, "app-sa@my-proj.iam"},
		{"alice@example.com", EngineMySQL, "alice"},
		{"app-sa@my-proj.iam.gserviceaccount.com", EngineMySQL, "app-sa"},
		{"", EnginePostgres, ""},
	}
	for _, tc := range tests {
		got := FormatIAMUsername(tc.email, tc.engine)
		if got != tc.want {
			t.Errorf("FormatIAMUsername(%q, %q) = %q, want %q", tc.email, tc.engine, got, tc.want)
		}
	}
}

func TestBuildDatabaseURLAndEnv(t *testing.T) {
	pgURL := BuildDatabaseURL(EnginePostgres, "127.0.0.1", 54321, "app-sa@my-proj.iam", "", "orders")
	if !strings.HasPrefix(pgURL, "postgresql://app-sa%40my-proj.iam@127.0.0.1:54321/orders") {
		t.Fatalf("unexpected postgres URL: %s", pgURL)
	}
	if !strings.Contains(pgURL, "sslmode=disable") {
		t.Fatalf("expected sslmode=disable in loopback postgres URL: %s", pgURL)
	}

	env := BuildChildEnv(EnginePostgres, "127.0.0.1", 54321, "app-sa@my-proj.iam", "", "orders")
	if env["PGPORT"] != "54321" || env["PGHOST"] != "127.0.0.1" || env["PGDATABASE"] != "orders" || env["DATABASE_URL"] != pgURL {
		t.Fatalf("unexpected child env: %+v", env)
	}

	myEnv := BuildChildEnv(EngineMySQL, "127.0.0.1", 33061, "alice", "s3cr3t", "shop")
	if myEnv["MYSQL_TCP_PORT"] != "33061" || myEnv["MYSQL_USER"] != "alice" || myEnv["MYSQL_PWD"] != "s3cr3t" {
		t.Fatalf("unexpected mysql child env: %+v", myEnv)
	}
}

func TestNormalizeEngine(t *testing.T) {
	if NormalizeEngine("POSTGRES_16") != EnginePostgres {
		t.Fatal("expected postgres")
	}
	if NormalizeEngine("MYSQL_8_4") != EngineMySQL {
		t.Fatal("expected mysql")
	}
	if NormalizeEngine("SQLSERVER_2022_STANDARD") != EngineSQLServer {
		t.Fatal("expected sqlserver")
	}
	if NormalizeEngine("ORACLE_19") != EngineUnknown {
		t.Fatal("expected unknown")
	}
}
