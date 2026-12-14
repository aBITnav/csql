package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aBITnav/csql/internal/instance"
	"gopkg.in/yaml.v3"
)

const (
	// DefaultConfigFileName is the project-level configuration file searched upward from CWD.
	DefaultConfigFileName = ".csql.yaml"
	// AltConfigFileName is an alternate filename also supported during discovery.
	AltConfigFileName = ".csql.yml"
)

// Config represents the root `.csql.yaml` schema.
type Config struct {
	Version        int                `yaml:"version" json:"version"`
	DefaultProject string             `yaml:"default_project,omitempty" json:"default_project,omitempty"`
	DefaultProfile string             `yaml:"default_profile,omitempty" json:"default_profile,omitempty"`
	Profiles       map[string]Profile `yaml:"profiles" json:"profiles"`
}

// Profile defines a named Cloud SQL connection profile (e.g., dev, staging, prod).
type Profile struct {
	Instance      string       `yaml:"instance" json:"instance"`
	Database      string       `yaml:"database,omitempty" json:"database,omitempty"`
	User          string       `yaml:"user,omitempty" json:"user,omitempty"`
	IAMAuth       bool         `yaml:"iam_auth,omitempty" json:"iam_auth,omitempty"`
	IPType        string       `yaml:"ip_type,omitempty" json:"ip_type,omitempty"`
	Port          int          `yaml:"port,omitempty" json:"port,omitempty"`
	Protected     bool         `yaml:"protected,omitempty" json:"protected,omitempty"`
	LazyRefresh   bool         `yaml:"lazy_refresh,omitempty" json:"lazy_refresh,omitempty"`
	BackupPolicy  BackupPolicy `yaml:"backup_policy,omitempty" json:"backup_policy,omitempty"`
	Description   string       `yaml:"description,omitempty" json:"description,omitempty"`
}

// BackupPolicy specifies pre-migration Data Protection verification rules for a profile.
type BackupPolicy struct {
	RequireAutomatedBackups bool   `yaml:"require_automated_backups,omitempty" json:"require_automated_backups,omitempty"`
	RequirePITR             bool   `yaml:"require_pitr,omitempty" json:"require_pitr,omitempty"`
	MaxBackupAge            string `yaml:"max_backup_age,omitempty" json:"max_backup_age,omitempty"`
}

// ParsedMaxBackupAge returns the parsed duration or default 24h.
func (b BackupPolicy) ParsedMaxBackupAge() (time.Duration, error) {
	if strings.TrimSpace(b.MaxBackupAge) == "" {
		return 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(b.MaxBackupAge)
	if err != nil {
		return 0, fmt.Errorf("invalid max_backup_age %q: %w", b.MaxBackupAge, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("max_backup_age must be positive, got %s", d)
	}
	return d, nil
}

// Discover searches for `.csql.yaml` or `.csql.yml` starting at startDir and walking
// upward to the filesystem root, then falling back to `~/.csql.yaml`.
func Discover(startDir string) (string, error) {
	dir := startDir
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return "", err
		}
	}

	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}

	for {
		for _, name := range []string{DefaultConfigFileName, AltConfigFileName} {
			candidate := filepath.Join(absDir, name)
			if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
				return candidate, nil
			}
		}
		parent := filepath.Dir(absDir)
		if parent == absDir {
			break
		}
		absDir = parent
	}

	if home, err := os.UserHomeDir(); err == nil && home != "" {
		for _, name := range []string{DefaultConfigFileName, AltConfigFileName} {
			candidate := filepath.Join(home, name)
			if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
				return candidate, nil
			}
		}
	}

	return "", os.ErrNotExist
}

// Load reads, expands environment variables, parses, and validates a Config file.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config %s: %w", path, err)
	}
	return Parse(raw)
}

// Parse parses YAML bytes (with ${ENV} expansion) and validates the config schema.
func Parse(raw []byte) (*Config, error) {
	expanded := os.ExpandEnv(string(raw))
	var cfg Config
	if err := yaml.Unmarshal([]byte(expanded), &cfg); err != nil {
		return nil, fmt.Errorf("parsing yaml config: %w", err)
	}
	if cfg.Version == 0 {
		cfg.Version = 1
	}
	if cfg.Profiles == nil {
		cfg.Profiles = make(map[string]Profile)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Validate ensures all configured profiles have valid connection names, ports, IP types, and backup durations.
func (c *Config) Validate() error {
	if c.Version != 1 {
		return fmt.Errorf("unsupported config version %d (supported: 1)", c.Version)
	}
	if c.DefaultProfile != "" {
		if _, ok := c.Profiles[c.DefaultProfile]; !ok {
			return fmt.Errorf("default_profile %q is not defined in profiles", c.DefaultProfile)
		}
	}
	for name, p := range c.Profiles {
		if strings.TrimSpace(p.Instance) == "" {
			return fmt.Errorf("profile %q: instance is required", name)
		}
		if _, err := instance.ParseConnectionName(p.Instance); err != nil {
			return fmt.Errorf("profile %q: %w", name, err)
		}
		if p.Port < 0 || p.Port > 65535 {
			return fmt.Errorf("profile %q: port %d out of valid range 0-65535", name, p.Port)
		}
		if _, err := instance.ParseIPType(p.IPType); err != nil {
			return fmt.Errorf("profile %q: %w", name, err)
		}
		if _, err := p.BackupPolicy.ParsedMaxBackupAge(); err != nil {
			return fmt.Errorf("profile %q: %w", name, err)
		}
	}
	return nil
}

// ResolveProfile retrieves a named profile (or DefaultProfile if name is empty).
func (c *Config) ResolveProfile(name string) (string, Profile, error) {
	if c == nil {
		return "", Profile{}, errors.New("no config loaded")
	}
	target := strings.TrimSpace(name)
	if target == "" {
		target = c.DefaultProfile
	}
	if target == "" {
		return "", Profile{}, errors.New("no profile specified and default_profile is empty")
	}
	p, ok := c.Profiles[target]
	if !ok {
		return "", Profile{}, fmt.Errorf("profile %q not found (available: %s)", target, strings.Join(c.ProfileNames(), ", "))
	}
	return target, p, nil
}

// ProfileNames returns sorted profile names.
func (c *Config) ProfileNames() []string {
	if c == nil {
		return nil
	}
	names := make([]string, 0, len(c.Profiles))
	for k := range c.Profiles {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// ExampleYAML returns a production-ready `.csql.yaml` starter template.
func ExampleYAML(project string) string {
	if project == "" {
		project = "my-gcp-project"
	}
	return fmt.Sprintf(`# csql configuration — https://github.com/aBITnav/csql
# Supports ${ENV_VAR} expansion. Commit safely (never store database passwords here).
version: 1
default_project: %s
default_profile: dev

profiles:
  dev:
    description: "Development PostgreSQL instance"
    instance: "%s:us-central1:dev-pg"
    database: "app"
    iam_auth: true
    ip_type: "auto"
    port: 0 # 0 = auto-select collision-free local port

  staging:
    description: "Staging PostgreSQL instance (Private IP)"
    instance: "%s:us-central1:staging-pg"
    database: "app"
    iam_auth: true
    ip_type: "private"
    backup_policy:
      require_automated_backups: true
      require_pitr: true
      max_backup_age: "24h"

  prod:
    description: "Production PostgreSQL (protected + backup-verified)"
    instance: "%s:us-central1:prod-pg"
    database: "app"
    iam_auth: true
    ip_type: "private"
    protected: true # requires interactive confirmation or --yes
    backup_policy:
      require_automated_backups: true
      require_pitr: true
      max_backup_age: "12h"
`, project, project, project, project)
}
