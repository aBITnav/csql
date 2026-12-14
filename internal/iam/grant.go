package iam

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/aBITnav/csql/internal/instance"
)

// Preset defines standardized least-privilege database role grants.
type Preset string

const (
	PresetAgentReadOnly Preset = "agent-readonly"
	PresetDevReadOnly   Preset = "dev-readonly"
	PresetAppReadWrite  Preset = "app-readwrite"
	PresetMigrator      Preset = "migrator"
)

// GrantSpec specifies inputs for generating or applying Cloud SQL IAM + DB grants.
type GrantSpec struct {
	ConnectionName instance.ConnectionName
	Engine         instance.Engine
	Database       string
	Member         string   // e.g. "serviceAccount:agent@proj.iam.gserviceaccount.com" or "user:alice@example.com"
	Preset         Preset
	Schemas        []string // defaults to ["public"] for Postgres
	ExcludeTables  []string // tables explicitly revoked / excluded (e.g. users_pii, oauth_tokens)
}

// GrantPlan is the complete, auditable set of GCP IAM commands + Cloud SQL user + SQL statements.
type GrantPlan struct {
	Member           string   `json:"member"`
	PrincipalEmail   string   `json:"principalEmail"`
	IsServiceAccount bool     `json:"isServiceAccount"`
	DBUser           string   `json:"dbUser"`
	Preset           Preset   `json:"preset"`
	GCloudCommands   []string `json:"gcloudCommands"`
	SQLStatements    []string `json:"sqlStatements"`
	Notes            []string `json:"notes,omitempty"`
}

var safeIdentRe = regexp.MustCompile(`^[a-zA-Z0-9_@.\-]+$`)

// ParsePreset validates a role preset name.
func ParsePreset(raw string) (Preset, error) {
	switch Preset(strings.ToLower(strings.TrimSpace(raw))) {
	case PresetAgentReadOnly:
		return PresetAgentReadOnly, nil
	case PresetDevReadOnly, "readonly", "ro":
		return PresetDevReadOnly, nil
	case PresetAppReadWrite, "readwrite", "rw":
		return PresetAppReadWrite, nil
	case PresetMigrator:
		return PresetMigrator, nil
	default:
		return "", fmt.Errorf("unsupported preset %q (supported: agent-readonly, dev-readonly, app-readwrite, migrator)", raw)
	}
}

// BuildGrantPlan generates deterministic, least-privilege GCP IAM commands and SQL GRANT/REVOKE statements.
func BuildGrantPlan(spec GrantSpec) (GrantPlan, error) {
	rawMember := strings.TrimSpace(spec.Member)
	if rawMember == "" {
		return GrantPlan{}, fmt.Errorf("--member is required (e.g., serviceAccount:agent@proj.iam.gserviceaccount.com or user:alice@example.com)")
	}

	email := rawMember
	isSA := false
	switch {
	case strings.HasPrefix(rawMember, "serviceAccount:"):
		email = strings.TrimPrefix(rawMember, "serviceAccount:")
		isSA = true
	case strings.HasPrefix(rawMember, "user:"):
		email = strings.TrimPrefix(rawMember, "user:")
	default:
		if strings.HasSuffix(email, ".gserviceaccount.com") {
			isSA = true
			rawMember = "serviceAccount:" + email
		} else {
			rawMember = "user:" + email
		}
	}

	dbUser := instance.FormatIAMUsername(email, spec.Engine)
	if !safeIdentRe.MatchString(dbUser) {
		return GrantPlan{}, fmt.Errorf("derived database username %q contains unsafe characters", dbUser)
	}

	dbName := strings.TrimSpace(spec.Database)
	if dbName == "" {
		dbName = spec.Engine.DefaultDatabase()
		if dbName == "" {
			dbName = "app"
		}
	}
	if !safeIdentRe.MatchString(dbName) {
		return GrantPlan{}, fmt.Errorf("database name %q contains unsafe characters", dbName)
	}

	schemas := spec.Schemas
	if len(schemas) == 0 {
		schemas = []string{"public"}
	}
	for _, s := range schemas {
		if !safeIdentRe.MatchString(s) {
			return GrantPlan{}, fmt.Errorf("schema name %q contains unsafe characters", s)
		}
	}

	plan := GrantPlan{
		Member:           rawMember,
		PrincipalEmail:   email,
		IsServiceAccount: isSA,
		DBUser:           dbUser,
		Preset:           spec.Preset,
		GCloudCommands: []string{
			fmt.Sprintf("gcloud projects add-iam-policy-binding %s --member=%q --role=roles/cloudsql.client", spec.ConnectionName.Project, rawMember),
			fmt.Sprintf("gcloud projects add-iam-policy-binding %s --member=%q --role=roles/cloudsql.instanceUser", spec.ConnectionName.Project, rawMember),
		},
	}

	switch spec.Engine {
	case instance.EnginePostgres:
		qUser := quotePGIdent(dbUser)
		qDB := quotePGIdent(dbName)
		plan.SQLStatements = append(plan.SQLStatements,
			fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s;", qDB, qUser),
		)
		for _, sch := range schemas {
			qSch := quotePGIdent(sch)
			plan.SQLStatements = append(plan.SQLStatements, fmt.Sprintf("GRANT USAGE ON SCHEMA %s TO %s;", qSch, qUser))
			switch spec.Preset {
			case PresetAgentReadOnly, PresetDevReadOnly:
				plan.SQLStatements = append(plan.SQLStatements,
					fmt.Sprintf("GRANT SELECT ON ALL TABLES IN SCHEMA %s TO %s;", qSch, qUser),
					fmt.Sprintf("ALTER DEFAULT PRIVILEGES IN SCHEMA %s GRANT SELECT ON TABLES TO %s;", qSch, qUser),
				)
			case PresetAppReadWrite:
				plan.SQLStatements = append(plan.SQLStatements,
					fmt.Sprintf("GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA %s TO %s;", qSch, qUser),
					fmt.Sprintf("GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA %s TO %s;", qSch, qUser),
					fmt.Sprintf("ALTER DEFAULT PRIVILEGES IN SCHEMA %s GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO %s;", qSch, qUser),
				)
			case PresetMigrator:
				plan.SQLStatements = append(plan.SQLStatements,
					fmt.Sprintf("GRANT CREATE ON SCHEMA %s TO %s;", qSch, qUser),
					fmt.Sprintf("GRANT ALL PRIVILEGES ON ALL TABLES IN SCHEMA %s TO %s;", qSch, qUser),
					fmt.Sprintf("GRANT ALL PRIVILEGES ON ALL SEQUENCES IN SCHEMA %s TO %s;", qSch, qUser),
				)
			}
			for _, ex := range spec.ExcludeTables {
				cleanEx := strings.TrimSpace(ex)
				if cleanEx == "" {
					continue
				}
				if !safeIdentRe.MatchString(cleanEx) {
					return GrantPlan{}, fmt.Errorf("excluded table %q contains unsafe characters", cleanEx)
				}
				plan.SQLStatements = append(plan.SQLStatements,
					fmt.Sprintf("REVOKE ALL PRIVILEGES ON TABLE %s.%s FROM %s;", qSch, quotePGIdent(cleanEx), qUser),
				)
			}
		}
		if spec.Preset == PresetAgentReadOnly {
			plan.SQLStatements = append(plan.SQLStatements,
				fmt.Sprintf("ALTER ROLE %s SET default_transaction_read_only = on;", qUser),
				fmt.Sprintf("ALTER ROLE %s SET statement_timeout = '15s';", qUser),
			)
			plan.Notes = append(plan.Notes, "Engine-level `default_transaction_read_only = on` and 15s statement_timeout enforce hard agent guardrails inside PostgreSQL itself.")
		}

	case instance.EngineMySQL:
		qUser := fmt.Sprintf("'%s'@'%%'", dbUser)
		qDB := quoteMySQLIdent(dbName)
		switch spec.Preset {
		case PresetAgentReadOnly, PresetDevReadOnly:
			plan.SQLStatements = append(plan.SQLStatements,
				fmt.Sprintf("GRANT SELECT ON %s.* TO %s;", qDB, qUser),
			)
		case PresetAppReadWrite:
			plan.SQLStatements = append(plan.SQLStatements,
				fmt.Sprintf("GRANT SELECT, INSERT, UPDATE, DELETE ON %s.* TO %s;", qDB, qUser),
			)
		case PresetMigrator:
			plan.SQLStatements = append(plan.SQLStatements,
				fmt.Sprintf("GRANT SELECT, INSERT, UPDATE, DELETE, CREATE, ALTER, INDEX, DROP ON %s.* TO %s;", qDB, qUser),
			)
		}
		plan.SQLStatements = append(plan.SQLStatements, "FLUSH PRIVILEGES;")
		if len(spec.ExcludeTables) > 0 {
			plan.Notes = append(plan.Notes, "MySQL does not support negative table REVOKEs on a wildcard db.* grant; for strict table exclusions, grant SELECT explicitly per approved table or view.")
		}

	default:
		return GrantPlan{}, fmt.Errorf("IAM DB grant automation is supported for postgres and mysql (got %q)", spec.Engine)
	}

	return plan, nil
}

func quotePGIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

func quoteMySQLIdent(s string) string {
	return "`" + strings.ReplaceAll(s, "`", "``") + "`"
}
