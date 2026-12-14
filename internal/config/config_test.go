package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestExampleYAMLValidatesCleanly(t *testing.T) {
	raw := ExampleYAML("acme-prod")
	cfg, err := Parse([]byte(raw))
	if err != nil {
		t.Fatalf("ExampleYAML should always be valid: %v", err)
	}
	if cfg.DefaultProject != "acme-prod" {
		t.Fatalf("got default_project=%q, want acme-prod", cfg.DefaultProject)
	}
	name, prof, err := cfg.ResolveProfile("prod")
	if err != nil {
		t.Fatalf("ResolveProfile(prod) failed: %v", err)
	}
	if name != "prod" || !prof.Protected || !prof.IAMAuth {
		t.Fatalf("unexpected prod profile: %+v", prof)
	}
	d, err := prof.BackupPolicy.ParsedMaxBackupAge()
	if err != nil || d != 12*time.Hour {
		t.Fatalf("expected 12h max_backup_age, got %s, err=%v", d, err)
	}
}

func TestDiscoverWalksParentDirectories(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "services", "billing", "migrations")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(root, DefaultConfigFileName)
	if err := os.WriteFile(cfgPath, []byte(ExampleYAML("demo-proj")), 0o644); err != nil {
		t.Fatal(err)
	}

	found, err := Discover(nested)
	if err != nil {
		t.Fatalf("Discover failed: %v", err)
	}
	if found != cfgPath {
		t.Fatalf("got %s, want %s", found, cfgPath)
	}
}

func TestEnvExpansionAndValidationErrors(t *testing.T) {
	t.Setenv("TEST_CSQL_PROJ", "env-proj-123")
	yml := `
version: 1
default_profile: dev
profiles:
  dev:
    instance: "${TEST_CSQL_PROJ}:us-central1:main-pg"
    iam_auth: true
`
	cfg, err := Parse([]byte(yml))
	if err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}
	if cfg.Profiles["dev"].Instance != "env-proj-123:us-central1:main-pg" {
		t.Fatalf("env expansion failed: %q", cfg.Profiles["dev"].Instance)
	}

	bad := `
version: 1
profiles:
  broken:
    instance: "not-a-valid-conn"
`
	if _, err := Parse([]byte(bad)); err == nil {
		t.Fatal("expected validation error for bad connection name")
	}
}
