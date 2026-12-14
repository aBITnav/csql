package diff

import (
	"fmt"
	"sort"
	"strings"

	"github.com/aBITnav/csql/internal/migrate"
	"github.com/aBITnav/csql/internal/schema"
)

// ColumnChange records a column-level structural difference between source and target schemas.
type ColumnChange struct {
	Column       string `json:"column"`
	Kind         string `json:"kind"` // ADDED, DROPPED, TYPE_CHANGED, NULLABILITY_CHANGED, FK_CHANGED
	SourceDetail string `json:"sourceDetail,omitempty"`
	TargetDetail string `json:"targetDetail,omitempty"`
}

// TableDiff captures structural differences inside a table present in both environments.
type TableDiff struct {
	Schema         string         `json:"schema"`
	Table          string         `json:"table"`
	ColumnChanges  []ColumnChange `json:"columnChanges,omitempty"`
	AddedIndexes   []string       `json:"addedIndexes,omitempty"`
	DroppedIndexes []string       `json:"droppedIndexes,omitempty"`
}

// Report captures the complete structural drift between source (desired) and target (current) schemas,
// plus a zero-downtime migration SQL plan automatically linted by `internal/migrate`.
type Report struct {
	SourceLabel   string          `json:"source"`
	TargetLabel   string          `json:"target"`
	HasDrift      bool            `json:"hasDrift"`
	AddedTables   []string        `json:"addedTables,omitempty"`
	DroppedTables []string        `json:"droppedTables,omitempty"`
	TableDiffs    []TableDiff     `json:"tableDiffs,omitempty"`
	MigrationSQL  string          `json:"migrationSql,omitempty"`
	LintReport    *migrate.Report `json:"lintReport,omitempty"`
}

// Compare computes structural schema drift to evolve `target` (e.g., prod) toward `source` (e.g., staging),
// generates safe DDL migration SQL, and runs the zero-downtime migration linter over the generated plan.
func Compare(sourceLabel string, source []schema.TableDef, targetLabel string, target []schema.TableDef) Report {
	rep := Report{
		SourceLabel: sourceLabel,
		TargetLabel: targetLabel,
	}

	srcMap := make(map[string]schema.TableDef, len(source))
	tgtMap := make(map[string]schema.TableDef, len(target))
	tgtRows := make(map[string]int64, len(target))
	for _, t := range source {
		srcMap[strings.ToLower(t.Name)] = t
	}
	for _, t := range target {
		k := strings.ToLower(t.Name)
		tgtMap[k] = t
		tgtRows[k] = t.ApproxRows
	}

	var stmts []string

	// 1. Tables present in source (desired) but missing from target
	srcKeys := sortedKeys(srcMap)
	for _, k := range srcKeys {
		st := srcMap[k]
		if _, ok := tgtMap[k]; !ok {
			rep.HasDrift = true
			rep.AddedTables = append(rep.AddedTables, qualifiedName(st.Schema, st.Name))
			stmts = append(stmts, buildCreateTableSQL(st))
		}
	}

	// 2. Tables present in target but absent in source (flag for human review)
	tgtKeys := sortedKeys(tgtMap)
	for _, k := range tgtKeys {
		tt := tgtMap[k]
		if _, ok := srcMap[k]; !ok {
			rep.HasDrift = true
			rep.DroppedTables = append(rep.DroppedTables, qualifiedName(tt.Schema, tt.Name))
			stmts = append(stmts, fmt.Sprintf("-- Review before dropping extra table in %s:\n-- DROP TABLE IF EXISTS %s;", targetLabel, qualifiedName(tt.Schema, tt.Name)))
		}
	}

	// 3. Tables present in both: diff columns & indexes
	for _, k := range srcKeys {
		st := srcMap[k]
		tt, ok := tgtMap[k]
		if !ok {
			continue
		}
		td := TableDiff{Schema: tt.Schema, Table: tt.Name}
		qTbl := qualifiedName(tt.Schema, tt.Name)

		srcCols := make(map[string]schema.ColumnDef, len(st.Columns))
		tgtCols := make(map[string]schema.ColumnDef, len(tt.Columns))
		for _, c := range st.Columns {
			srcCols[strings.ToLower(c.Name)] = c
		}
		for _, c := range tt.Columns {
			tgtCols[strings.ToLower(c.Name)] = c
		}

		for _, c := range st.Columns {
			ck := strings.ToLower(c.Name)
			tc, exists := tgtCols[ck]
			if !exists {
				td.ColumnChanges = append(td.ColumnChanges, ColumnChange{
					Column:       c.Name,
					Kind:         "ADDED",
					SourceDetail: colDesc(c),
				})
				// Always emit safe nullable add first if NOT NULL to prevent lock outage on non-empty tables.
				if !c.Nullable {
					stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s; -- Backfill then enforce NOT NULL via CHECK NOT VALID", qTbl, c.Name, c.Type))
				} else {
					stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s;", qTbl, c.Name, c.Type))
				}
				continue
			}
			if !strings.EqualFold(c.Type, tc.Type) {
				td.ColumnChanges = append(td.ColumnChanges, ColumnChange{
					Column:       c.Name,
					Kind:         "TYPE_CHANGED",
					SourceDetail: c.Type,
					TargetDetail: tc.Type,
				})
				stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s TYPE %s;", qTbl, c.Name, c.Type))
			}
			if c.Nullable != tc.Nullable {
				td.ColumnChanges = append(td.ColumnChanges, ColumnChange{
					Column:       c.Name,
					Kind:         "NULLABILITY_CHANGED",
					SourceDetail: nullLabel(c.Nullable),
					TargetDetail: nullLabel(tc.Nullable),
				})
				if c.Nullable {
					stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP NOT NULL;", qTbl, c.Name))
				} else {
					chk := fmt.Sprintf("chk_%s_%s_not_null", tt.Name, c.Name)
					stmts = append(stmts,
						fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s IS NOT NULL) NOT VALID;", qTbl, chk, c.Name),
						fmt.Sprintf("ALTER TABLE %s VALIDATE CONSTRAINT %s;", qTbl, chk),
					)
				}
			}
			if c.ForeignKey != tc.ForeignKey && c.ForeignKey != "" {
				td.ColumnChanges = append(td.ColumnChanges, ColumnChange{
					Column:       c.Name,
					Kind:         "FK_CHANGED",
					SourceDetail: c.ForeignKey,
					TargetDetail: tc.ForeignKey,
				})
				refTbl, refCol, _ := strings.Cut(c.ForeignKey, ".")
				fkName := fmt.Sprintf("fk_%s_%s", tt.Name, c.Name)
				stmts = append(stmts,
					fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s(%s) NOT VALID;", qTbl, fkName, c.Name, refTbl, refCol),
					fmt.Sprintf("ALTER TABLE %s VALIDATE CONSTRAINT %s;", qTbl, fkName),
				)
			}
		}

		for _, tc := range tt.Columns {
			if _, exists := srcCols[strings.ToLower(tc.Name)]; !exists {
				td.ColumnChanges = append(td.ColumnChanges, ColumnChange{
					Column:       tc.Name,
					Kind:         "DROPPED",
					TargetDetail: colDesc(tc),
				})
				stmts = append(stmts, fmt.Sprintf("-- Review before dropping extra column:\n-- ALTER TABLE %s DROP COLUMN %s;", qTbl, tc.Name))
			}
		}

		// Index diff
		srcIdx := toSet(st.Indexes)
		tgtIdx := toSet(tt.Indexes)
		for _, idx := range st.Indexes {
			if !tgtIdx[strings.ToLower(idx)] {
				td.AddedIndexes = append(td.AddedIndexes, idx)
				stmts = append(stmts, fmt.Sprintf("-- Missing index on %s: recreate with CREATE INDEX CONCURRENTLY %s ON %s (...);", qTbl, idx, qTbl))
			}
		}
		for _, idx := range tt.Indexes {
			if !srcIdx[strings.ToLower(idx)] {
				td.DroppedIndexes = append(td.DroppedIndexes, idx)
				stmts = append(stmts, fmt.Sprintf("DROP INDEX CONCURRENTLY IF EXISTS %s;", idx))
			}
		}

		if len(td.ColumnChanges) > 0 || len(td.AddedIndexes) > 0 || len(td.DroppedIndexes) > 0 {
			rep.HasDrift = true
			rep.TableDiffs = append(rep.TableDiffs, td)
		}
	}

	if len(stmts) > 0 {
		var b strings.Builder
		fmt.Fprintf(&b, "-- Schema drift migration: %s -> %s (generated by csql diff)\n", targetLabel, sourceLabel)
		b.WriteString("SET lock_timeout = '3s';\nSET statement_timeout = '30s';\n\n")
		for _, s := range stmts {
			b.WriteString(s)
			b.WriteString("\n")
		}
		rep.MigrationSQL = b.String()
		lr := migrate.Lint(rep.MigrationSQL, migrate.Options{TableRowCounts: tgtRows})
		rep.LintReport = &lr
	}

	return rep
}

func buildCreateTableSQL(t schema.TableDef) string {
	var cols []string
	for _, c := range t.Columns {
		def := fmt.Sprintf("  %s %s", c.Name, c.Type)
		if c.PrimaryKey {
			def += " PRIMARY KEY"
		} else if !c.Nullable {
			def += " NOT NULL"
		}
		cols = append(cols, def)
	}
	return fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s (\n%s\n);", qualifiedName(t.Schema, t.Name), strings.Join(cols, ",\n"))
}

func qualifiedName(sch, tbl string) string {
	if sch == "" {
		return tbl
	}
	return sch + "." + tbl
}

func colDesc(c schema.ColumnDef) string {
	return fmt.Sprintf("%s (%s)", c.Type, nullLabel(c.Nullable))
}

func nullLabel(nullable bool) string {
	if nullable {
		return "NULL"
	}
	return "NOT NULL"
}

func sortedKeys(m map[string]schema.TableDef) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func toSet(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[strings.ToLower(s)] = true
	}
	return m
}
