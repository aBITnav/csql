package skill

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Target represents a supported AI coding agent / IDE platform.
type Target string

const (
	TargetAntigravity Target = "antigravity"
	TargetClaude      Target = "claude"
	TargetCursor      Target = "cursor"
	TargetCodex       Target = "codex"
)

// InstallOptions controls generated MCP and Agent Skill files.
type InstallOptions struct {
	Target   Target
	BaseDir  string // project workspace root
	Profile  string // optional .csql.yaml profile name (default: prod/dev)
	Instance string // optional explicit project:region:instance
	ReadOnly bool
	MaskPII  bool
	MaxCost  float64
	Binary   string // defaults to "csql"
}

// GeneratedFile describes a file written by Install.
type GeneratedFile struct {
	Path        string `json:"path"`
	Description string `json:"description"`
}

// ParseTarget normalizes the target CLI flag.
func ParseTarget(raw string) (Target, error) {
	switch Target(strings.ToLower(strings.TrimSpace(raw))) {
	case TargetAntigravity:
		return TargetAntigravity, nil
	case TargetClaude, "claude-code":
		return TargetClaude, nil
	case TargetCursor:
		return TargetCursor, nil
	case TargetCodex, "gemini", "gemini-cli":
		return TargetCodex, nil
	default:
		return "", fmt.Errorf("unsupported target %q (supported: antigravity, claude, cursor, codex)", raw)
	}
}

// Install writes ready-to-use MCP configuration and Agent Skill documentation for the chosen tool.
func Install(opts InstallOptions) ([]GeneratedFile, error) {
	if opts.BaseDir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		opts.BaseDir = wd
	}
	if opts.Binary == "" {
		opts.Binary = "csql"
	}
	if opts.MaxCost <= 0 {
		opts.MaxCost = 50000
	}

	mcpArgs := buildMCPArgs(opts)
	var files []GeneratedFile

	writeFile := func(relPath, content, desc string) error {
		full := filepath.Join(opts.BaseDir, relPath)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			return err
		}
		files = append(files, GeneratedFile{Path: full, Description: desc})
		return nil
	}

	mcpConfigJSON, err := renderMCPJSON(opts.Binary, mcpArgs)
	if err != nil {
		return nil, err
	}
	skillMD := renderSkillMarkdown(opts)

	switch opts.Target {
	case TargetAntigravity:
		if err := writeFile(".agent/skills/csql/SKILL.md", skillMD, "Antigravity Agent Skill for safe Cloud SQL workflows"); err != nil {
			return nil, err
		}
		if err := writeFile(".agent/csql_mcp_config.json", mcpConfigJSON, "Antigravity MCP server snippet for `csql mcp`"); err != nil {
			return nil, err
		}
	case TargetClaude:
		if err := writeFile(".mcp.json", mcpConfigJSON, "Claude Code project MCP server configuration"); err != nil {
			return nil, err
		}
		if err := writeFile(".claude/skills/csql/SKILL.md", skillMD, "Claude Code skill instructions for `csql`"); err != nil {
			return nil, err
		}
	case TargetCursor:
		if err := writeFile(".cursor/mcp.json", mcpConfigJSON, "Cursor project MCP server configuration"); err != nil {
			return nil, err
		}
		if err := writeFile(".cursor/rules/csql.mdc", skillMD, "Cursor rule guiding safe Cloud SQL inspection and migrations"); err != nil {
			return nil, err
		}
	case TargetCodex:
		if err := writeFile(".codex/skills/csql/SKILL.md", skillMD, "Codex / Gemini CLI Agent Skill for `csql`"); err != nil {
			return nil, err
		}
		if err := writeFile(".codex/csql_mcp_config.json", mcpConfigJSON, "MCP server configuration for `csql mcp`"); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unsupported target %q", opts.Target)
	}

	return files, nil
}

func buildMCPArgs(opts InstallOptions) []string {
	args := []string{"mcp"}
	if opts.Instance != "" {
		args = append(args, "-i", opts.Instance)
	} else if opts.Profile != "" {
		args = append(args, "-p", opts.Profile)
	}
	if opts.ReadOnly {
		args = append(args, "--read-only")
	}
	if opts.MaskPII {
		args = append(args, "--mask-pii")
	}
	args = append(args, "--max-cost", fmt.Sprintf("%.0f", opts.MaxCost))
	return args
}

func renderMCPJSON(binary string, args []string) (string, error) {
	payload := map[string]any{
		"mcpServers": map[string]any{
			"csql": map[string]any{
				"command": binary,
				"args":    args,
			},
		},
	}
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b) + "\n", nil
}

func renderSkillMarkdown(opts InstallOptions) string {
	return fmt.Sprintf(`---
name: csql-cloud-sql
description: Safe, guardrailed Google Cloud SQL inspection, schema context, EXPLAIN tuning, zero-downtime migration linting, and ephemeral branching via csql.
---

# Cloud SQL Agent Workflow (`+"`csql`"+`)

Always prefer `+"`csql`"+` (or its mounted `+"`csql`"+` MCP tools) over raw `+"`psql`"+`/`+"`mysql`"+` when working with Google Cloud SQL:

1. **Fetch Minimal Schema Context First:**
   - Run `+"`csql context --from-git-diff --depth 1 --agent`"+` (or `+"`csql_schema_context`"+` via MCP) instead of `+"`pg_dump`"+`.
2. **Never Leak PII or Run Unbounded Queries:**
   - Use `+"`csql query --read-only --mask-pii --max-rows 50`"+` (or `+"`csql_safe_query`"+` via MCP) so queries are cost-checked via `+"`EXPLAIN`"+` and PII columns are pseudonymized before entering context.
3. **Lint & Backup-Verify Every Migration:**
   - Run `+"`csql lint-migration <file.sql> --agent`"+` before applying DDL to catch blocking locks (`+"`CREATE INDEX`"+` without `+"`CONCURRENTLY`"+`, missing `+"`lock_timeout`"+`, active Cloud SQL ops).
   - Execute migrations with `+"`csql run --verify-backup --wait-ops-queue -- <migrate-cmd>`"+`.
4. **Diagnose & Self-Heal Connectivity:**
   - If any DB call fails, run `+"`csql doctor --agent`"+` and act on the structured `+"`errorCode`"+` and `+"`nextCommands`"+`.
5. **Isolate Destructive Experiments:**
   - Spin up a TTL-labeled Fast Clone with `+"`csql branch create <name> --from <instance> --ttl 4h`"+` and clean up via `+"`csql branch destroy <name>`"+`.

*(Generated by `+"`csql skill install --target %s`"+`)*
`, opts.Target)
}
