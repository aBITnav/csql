package launcher

import (
	"strings"
	"testing"

	"github.com/aBITnav/csql/internal/instance"
)

func TestBuildCLISpecPostgresAndMySQL(t *testing.T) {
	pgSpec, err := BuildCLISpec(Target{
		Engine:   instance.EnginePostgres,
		Host:     "127.0.0.1",
		Port:     54329,
		User:     "app@proj.iam",
		Database: "billing",
		IAMAuth:  true,
		Extra:    []string{"-c", "SELECT 1"},
	})
	if err != nil {
		t.Fatalf("BuildCLISpec(postgres) failed: %v", err)
	}
	if pgSpec.Binary != "psql" {
		t.Fatalf("got binary %q, want psql", pgSpec.Binary)
	}
	joined := strings.Join(pgSpec.Args, " ")
	if !strings.Contains(joined, "-h 127.0.0.1 -p 54329 -U app@proj.iam -d billing -c SELECT 1") {
		t.Fatalf("unexpected psql args: %s", joined)
	}

	mySpec, err := BuildCLISpec(Target{
		Engine:   instance.EngineMySQL,
		Port:     33069,
		User:     "alice",
		Database: "shop",
		IAMAuth:  true,
	})
	if err != nil {
		t.Fatalf("BuildCLISpec(mysql) failed: %v", err)
	}
	if mySpec.Binary != "mysql" || !strings.Contains(strings.Join(mySpec.Args, " "), "--enable-cleartext-plugin") {
		t.Fatalf("expected mysql --enable-cleartext-plugin for IAM auth, got %+v", mySpec)
	}
}

func TestBuildGUIInstruction(t *testing.T) {
	tp, err := BuildGUIInstruction(GUITablePlus, Target{
		Engine:   instance.EnginePostgres,
		Host:     "127.0.0.1",
		Port:     54321,
		User:     "dev@example.com",
		Database: "app",
	}, "darwin")
	if err != nil {
		t.Fatalf("BuildGUIInstruction(tableplus) failed: %v", err)
	}
	if tp.Command != "open" || !strings.HasPrefix(tp.ConnectionURI, "postgresql://") {
		t.Fatalf("unexpected tableplus instruction: %+v", tp)
	}

	db, err := BuildGUIInstruction(GUIDBeaver, Target{
		Engine:   instance.EngineMySQL,
		Host:     "127.0.0.1",
		Port:     33061,
		User:     "dev",
		Database: "orders",
	}, "linux")
	if err != nil {
		t.Fatalf("BuildGUIInstruction(dbeaver) failed: %v", err)
	}
	if db.Command != "dbeaver" || !strings.Contains(strings.Join(db.Args, " "), "driver=mysql8") {
		t.Fatalf("unexpected dbeaver instruction: %+v", db)
	}
}

func TestMergeEnvOverridesCleanly(t *testing.T) {
	merged := MergeEnv([]string{"PATH=/usr/bin", "DATABASE_URL=old"}, map[string]string{
		"DATABASE_URL": "postgresql://127.0.0.1:5432/app",
		"PGPORT":       "5432",
	})
	found := map[string]string{}
	for _, kv := range merged {
		k, v, _ := strings.Cut(kv, "=")
		found[k] = v
	}
	if found["DATABASE_URL"] != "postgresql://127.0.0.1:5432/app" || found["PGPORT"] != "5432" || found["PATH"] != "/usr/bin" {
		t.Fatalf("unexpected merged env: %+v", found)
	}
}
