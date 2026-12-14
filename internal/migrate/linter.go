package migrate

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/aBITnav/csql/internal/gcp"
)

// Severity describes lint rule impact.
type Severity string

const (
	SeverityError Severity = "ERROR"
	SeverityWarn  Severity = "WARN"
)

// Finding is a single zero-downtime migration violation.
type Finding struct {
	Rule        string   `json:"rule"`
	Severity    Severity `json:"severity"`
	Statement   int      `json:"statementIndex"`
	Table       string   `json:"table,omitempty"`
	Message     string   `json:"message"`
	Remediation string   `json:"remediation"`
	Snippet     string   `json:"snippet,omitempty"`
}

// Report aggregates all findings for a migration SQL script.
type Report struct {
	Safe            bool      `json:"safe"`
	ErrorCount      int       `json:"errorCount"`
	WarnCount       int       `json:"warnCount"`
	StatementCount  int       `json:"statementCount"`
	Findings        []Finding `json:"findings"`
	LiveTableLookup bool      `json:"liveTableLookup"`
}

// Options configures migration linting, optionally enriched with live Cloud SQL table sizes & active ops.
type Options struct {
	TableRowCounts   map[string]int64    // lowercase table -> approximate live rows
	LargeTableCutoff int64               // defaults to 100,000 rows
	ActiveOperations []gcp.OperationInfo // currently RUNNING/PENDING Cloud SQL admin ops
	AllowDestructive bool
}

var (
	reCreateIndex      = regexp.MustCompile(`(?is)\bCREATE\s+(?:UNIQUE\s+)?INDEX\b`)
	reConcurrently     = regexp.MustCompile(`(?is)\bCONCURRENTLY\b`)
	reIndexTarget      = regexp.MustCompile(`(?is)\bON\s+(?:ONLY\s+)?(?:[a-z0-9_]+\.)?"?([a-z][a-z0-9_]*)"?`)
	reAlterTable       = regexp.MustCompile(`(?is)\bALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?(?:[a-z0-9_]+\.)?"?([a-z][a-z0-9_]*)"?`)
	reAddConstraint    = regexp.MustCompile(`(?is)\bADD\s+CONSTRAINT\b`)
	reNotValid         = regexp.MustCompile(`(?is)\bNOT\s+VALID\b`)
	reAlterColType     = regexp.MustCompile(`(?is)\bALTER\s+(?:COLUMN\s+)?[a-z0-9_"]+\s+(?:SET\s+DATA\s+)?TYPE\b`)
	reSetLockTimeout   = regexp.MustCompile(`(?is)\bSET\s+(?:LOCAL\s+)?lock_timeout\b`)
	reSetStmtTimeout   = regexp.MustCompile(`(?is)\bSET\s+(?:LOCAL\s+)?statement_timeout\b`)
	reDestructive      = regexp.MustCompile(`(?is)\b(?:DROP\s+TABLE|DROP\s+COLUMN|TRUNCATE\s+TABLE|TRUNCATE)\b`)
	reAddColNotNull    = regexp.MustCompile(`(?is)\bADD\s+(?:COLUMN\s+)?[a-z0-9_"]+.*\bNOT\s+NULL\b`)
	reHasDefault       = regexp.MustCompile(`(?is)\bDEFAULT\b`)
	reVolatileDefault  = regexp.MustCompile(`(?is)\bDEFAULT\s+[^,;]*(?:random\s*\(|uuid_generate|gen_random_uuid)`)
)

// Lint inspects a migration SQL string against zero-downtime Cloud SQL rules.
func Lint(sqlContent string, opts Options) Report {
	if opts.LargeTableCutoff <= 0 {
		opts.LargeTableCutoff = 100_000
	}
	stmts := SplitStatements(sqlContent)
	rep := Report{
		Safe:            true,
		StatementCount:  len(stmts),
		LiveTableLookup: len(opts.TableRowCounts) > 0,
	}

	add := func(f Finding) {
		rep.Findings = append(rep.Findings, f)
		if f.Severity == SeverityError {
			rep.ErrorCount++
			rep.Safe = false
		} else {
			rep.WarnCount++
		}
	}

	// OPS001: Check active Cloud SQL Admin operations queue
	for _, op := range opts.ActiveOperations {
		st := strings.ToUpper(op.Status)
		if st == "RUNNING" || st == "PENDING" {
			add(Finding{
				Rule:        "OPS001",
				Severity:    SeverityError,
				Statement:   0,
				Message:     fmt.Sprintf("Cloud SQL control-plane operation %s (%s) is currently %s", op.Name, op.OperationType, op.Status),
				Remediation: "Wait for active Cloud SQL operations to finish (`csql ops` or pass `--wait-ops-queue`) before applying migrations/backups",
			})
		}
	}

	hasLockTimeout := false
	hasDDL := false

	for i, raw := range stmts {
		idx := i + 1
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		snip := compactSnippet(s, 100)

		if reSetLockTimeout.MatchString(s) {
			hasLockTimeout = true
			continue
		}
		if reSetStmtTimeout.MatchString(s) {
			continue
		}

		// LOCK001: CREATE INDEX without CONCURRENTLY
		if reCreateIndex.MatchString(s) {
			hasDDL = true
			if !reConcurrently.MatchString(s) {
				tbl := extractTable(reIndexTarget, s)
				rows := lookupRows(opts.TableRowCounts, tbl)
				sev := SeverityWarn
				extra := ""
				if rows >= opts.LargeTableCutoff || !rep.LiveTableLookup {
					sev = SeverityError
				}
				if rows > 0 {
					extra = fmt.Sprintf(" (live table %q has ~%d rows)", tbl, rows)
				}
				add(Finding{
					Rule:        "LOCK001",
					Severity:    sev,
					Statement:   idx,
					Table:       tbl,
					Message:     fmt.Sprintf("CREATE INDEX without CONCURRENTLY acquires a SHARE lock blocking all writes%s", extra),
					Remediation: "Use `CREATE INDEX CONCURRENTLY ...` (outside an explicit transaction block)",
					Snippet:     snip,
				})
			}
		}

		// ALTER TABLE checks
		if reAlterTable.MatchString(s) {
			hasDDL = true
			tbl := extractTable(reAlterTable, s)
			rows := lookupRows(opts.TableRowCounts, tbl)

			// LOCK002: ADD CONSTRAINT without NOT VALID
			if reAddConstraint.MatchString(s) && !reNotValid.MatchString(s) {
				sev := SeverityWarn
				if rows >= opts.LargeTableCutoff || !rep.LiveTableLookup {
					sev = SeverityError
				}
				add(Finding{
					Rule:        "LOCK002",
					Severity:    sev,
					Statement:   idx,
					Table:       tbl,
					Message:     fmt.Sprintf("ALTER TABLE %q ADD CONSTRAINT without NOT VALID scans the entire table under an ACCESS EXCLUSIVE lock", tbl),
					Remediation: "Add constraint with `NOT VALID`, then run `ALTER TABLE ... VALIDATE CONSTRAINT ...` in a separate statement",
					Snippet:     snip,
				})
			}

			// LOCK003: ALTER COLUMN TYPE
			if reAlterColType.MatchString(s) {
				add(Finding{
					Rule:        "LOCK003",
					Severity:    SeverityError,
					Statement:   idx,
					Table:       tbl,
					Message:     fmt.Sprintf("ALTER COLUMN TYPE on %q typically forces a full table rewrite under ACCESS EXCLUSIVE lock", tbl),
					Remediation: "Use expand-and-contract: add a new column, dual-write & backfill in batches, then swap",
					Snippet:     snip,
				})
			}

			// LOCK006: ADD COLUMN NOT NULL without DEFAULT or with volatile DEFAULT
			if !reAddConstraint.MatchString(s) && reAddColNotNull.MatchString(s) && !reHasDefault.MatchString(s) {
				add(Finding{
					Rule:        "LOCK006",
					Severity:    SeverityError,
					Statement:   idx,
					Table:       tbl,
					Message:     fmt.Sprintf("ADD COLUMN ... NOT NULL without DEFAULT fails on non-empty table %q", tbl),
					Remediation: "Add column as nullable or supply a non-volatile constant DEFAULT, then backfill and add CHECK (col IS NOT NULL) NOT VALID",
					Snippet:     snip,
				})
			} else if reVolatileDefault.MatchString(s) {
				add(Finding{
					Rule:        "LOCK006",
					Severity:    SeverityWarn,
					Statement:   idx,
					Table:       tbl,
					Message:     fmt.Sprintf("Volatile DEFAULT expression on %q triggers a table rewrite", tbl),
					Remediation: "Add column nullable, backfill in batches, then set default for new rows",
					Snippet:     snip,
				})
			}
		}

		// LOCK005: Destructive DDL
		if reDestructive.MatchString(s) && !opts.AllowDestructive {
			hasDDL = true
			add(Finding{
				Rule:        "LOCK005",
				Severity:    SeverityError,
				Statement:   idx,
				Message:     "Destructive DDL (DROP TABLE / DROP COLUMN / TRUNCATE) detected",
				Remediation: "Verify backups/PITR (`csql run --verify-backup`) and pass `--allow-destructive` only after explicit human approval",
				Snippet:     snip,
			})
		}
	}

	// LOCK004: Missing lock_timeout on DDL migrations
	if hasDDL && !hasLockTimeout {
		add(Finding{
			Rule:        "LOCK004",
			Severity:    SeverityWarn,
			Statement:   0,
			Message:     "Migration contains DDL statements without an explicit `SET lock_timeout` preamble",
			Remediation: "Prepend `SET lock_timeout = '3s'; SET statement_timeout = '30s';` so lock queues fail fast instead of draining backend connection pools",
		})
	}

	return rep
}

// SplitStatements splits a SQL script into individual statements while respecting
// single-quoted strings, line comments (--), and block comments (/* ... */).
func SplitStatements(sqlText string) []string {
	var stmts []string
	var cur strings.Builder
	inSingle := false
	inLineComment := false
	inBlockComment := false

	for i := 0; i < len(sqlText); i++ {
		c := sqlText[i]
		next := byte(0)
		if i+1 < len(sqlText) {
			next = sqlText[i+1]
		}

		if inLineComment {
			if c == '\n' {
				inLineComment = false
				cur.WriteByte(' ')
			}
			continue
		}
		if inBlockComment {
			if c == '*' && next == '/' {
				inBlockComment = false
				i++
				cur.WriteByte(' ')
			}
			continue
		}
		if inSingle {
			cur.WriteByte(c)
			if c == '\'' {
				if next == '\'' {
					cur.WriteByte(next)
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}

		if c == '-' && next == '-' {
			inLineComment = true
			i++
			continue
		}
		if c == '/' && next == '*' {
			inBlockComment = true
			i++
			continue
		}
		if c == '\'' {
			inSingle = true
			cur.WriteByte(c)
			continue
		}
		if c == ';' {
			trimmed := strings.TrimSpace(cur.String())
			if trimmed != "" {
				stmts = append(stmts, trimmed)
			}
			cur.Reset()
			continue
		}
		cur.WriteByte(c)
	}
	if trimmed := strings.TrimSpace(cur.String()); trimmed != "" {
		stmts = append(stmts, trimmed)
	}
	return stmts
}

func extractTable(re *regexp.Regexp, stmt string) string {
	m := re.FindStringSubmatch(stmt)
	if len(m) >= 2 {
		return strings.ToLower(m[1])
	}
	return ""
}

func lookupRows(counts map[string]int64, tbl string) int64 {
	if counts == nil || tbl == "" {
		return 0
	}
	return counts[strings.ToLower(tbl)]
}

func compactSnippet(s string, maxLen int) string {
	flat := strings.Join(strings.Fields(s), " ")
	if len(flat) > maxLen {
		return flat[:maxLen-3] + "..."
	}
	return flat
}
