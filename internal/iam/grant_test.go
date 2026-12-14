package iam

import (
	"strings"
	"testing"

	"github.com/aBITnav/csql/internal/instance"
)

func TestBuildGrantPlanPostgresAgentReadOnlyWithExclusions(t *testing.T) {
	cn, _ := instance.ParseConnectionName("acme-proj:us-central1:prod-pg")
	plan, err := BuildGrantPlan(GrantSpec{
		ConnectionName: cn,
		Engine:         instance.EnginePostgres,
		Database:       "orders",
		Member:         "serviceAccount:agent-bot@acme-proj.iam.gserviceaccount.com",
		Preset:         PresetAgentReadOnly,
		ExcludeTables:  []string{"users_pii", "oauth_tokens"},
	})
	if err != nil {
		t.Fatalf("BuildGrantPlan failed: %v", err)
	}
	if !plan.IsServiceAccount || plan.DBUser != "agent-bot@acme-proj.iam" {
		t.Fatalf("unexpected principal/dbUser: %+v", plan)
	}
	if len(plan.GCloudCommands) != 2 {
		t.Fatalf("expected 2 gcloud IAM commands, got %v", plan.GCloudCommands)
	}

	joined := strings.Join(plan.SQLStatements, "\n")
	for _, want := range []string{
		`GRANT CONNECT ON DATABASE "orders" TO "agent-bot@acme-proj.iam";`,
		`GRANT SELECT ON ALL TABLES IN SCHEMA "public" TO "agent-bot@acme-proj.iam";`,
		`ALTER DEFAULT PRIVILEGES IN SCHEMA "public" GRANT SELECT ON TABLES TO "agent-bot@acme-proj.iam";`,
		`REVOKE ALL PRIVILEGES ON TABLE "public"."users_pii" FROM "agent-bot@acme-proj.iam";`,
		`REVOKE ALL PRIVILEGES ON TABLE "public"."oauth_tokens" FROM "agent-bot@acme-proj.iam";`,
		`ALTER ROLE "agent-bot@acme-proj.iam" SET default_transaction_read_only = on;`,
		`ALTER ROLE "agent-bot@acme-proj.iam" SET statement_timeout = '15s';`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing expected SQL statement %q in:\n%s", want, joined)
		}
	}
}

func TestBuildGrantPlanMySQLAndUnsafeIdentifierRejection(t *testing.T) {
	cn, _ := instance.ParseConnectionName("acme-proj:us-central1:prod-mysql")
	plan, err := BuildGrantPlan(GrantSpec{
		ConnectionName: cn,
		Engine:         instance.EngineMySQL,
		Database:       "billing",
		Member:         "user:alice@example.com",
		Preset:         PresetAppReadWrite,
	})
	if err != nil {
		t.Fatalf("MySQL BuildGrantPlan failed: %v", err)
	}
	if plan.DBUser != "alice" || !strings.Contains(strings.Join(plan.SQLStatements, "\n"), "GRANT SELECT, INSERT, UPDATE, DELETE ON `billing`.* TO 'alice'@'%';") {
		t.Fatalf("unexpected MySQL grant plan: %+v", plan)
	}

	// Reject SQL injection attempts in table exclusion / database names
	if _, err := BuildGrantPlan(GrantSpec{
		ConnectionName: cn,
		Engine:         instance.EnginePostgres,
		Database:       "orders; DROP TABLE users;",
		Member:         "user:alice@example.com",
		Preset:         PresetDevReadOnly,
	}); err == nil {
		t.Fatal("expected error for unsafe database identifier")
	}

	if _, err := ParsePreset("superadmin"); err == nil {
		t.Fatal("expected error for unsupported preset")
	}
}
