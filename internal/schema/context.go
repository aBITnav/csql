package schema

import (
	"context"
	"database/sql"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strings"

	"github.com/aBITnav/csql/internal/dbinspect"
	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/redact"
)

// ColumnDef describes a single table column in compact agent-friendly form.
type ColumnDef struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	Nullable   bool   `json:"nullable,omitempty"`
	PrimaryKey bool   `json:"pk,omitempty"`
	ForeignKey string `json:"fk,omitempty"` // e.g. "users.id"
	PII        string `json:"pii,omitempty"`
}

// TableDef captures full schema + operational hints for one table.
type TableDef struct {
	Schema     string      `json:"schema"`
	Name       string      `json:"name"`
	ApproxRows int64       `json:"approxRows,omitempty"`
	SizeHuman  string      `json:"sizeHuman,omitempty"`
	Columns    []ColumnDef `json:"columns"`
	Indexes    []string    `json:"indexes,omitempty"`
}

// Graph holds the complete or FK-filtered schema neighborhood.
type Graph struct {
	Engine       instance.Engine `json:"engine"`
	Database     string          `json:"database"`
	TotalTables  int             `json:"totalTablesInDb"`
	SelectedSeed []string        `json:"seedTables,omitempty"`
	Depth        int             `json:"depth"`
	Tables       []TableDef      `json:"tables"`
}

// FilterNeighborhood walks the undirected foreign-key graph up to `depth` hops
// starting from seedTables, returning a deterministic, sorted subset of tables.
func FilterNeighborhood(all []TableDef, seedTables []string, depth int) []TableDef {
	if len(seedTables) == 0 {
		out := append([]TableDef(nil), all...)
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
		return out
	}
	if depth < 0 {
		depth = 0
	}

	byName := make(map[string]TableDef, len(all))
	adj := make(map[string]map[string]struct{}, len(all))
	for _, t := range all {
		k := strings.ToLower(t.Name)
		byName[k] = t
		if adj[k] == nil {
			adj[k] = make(map[string]struct{})
		}
	}

	// Build undirected FK adjacency map
	for _, t := range all {
		src := strings.ToLower(t.Name)
		for _, c := range t.Columns {
			if c.ForeignKey == "" {
				continue
			}
			refTable, _, _ := strings.Cut(c.ForeignKey, ".")
			dst := strings.ToLower(strings.TrimSpace(refTable))
			if _, ok := byName[dst]; ok && dst != src {
				adj[src][dst] = struct{}{}
				adj[dst][src] = struct{}{}
			}
		}
	}

	visited := make(map[string]int)
	queue := make([]string, 0, len(seedTables))
	for _, s := range seedTables {
		k := strings.ToLower(strings.TrimSpace(s))
		if idx := strings.LastIndex(k, "."); idx >= 0 {
			k = k[idx+1:]
		}
		if _, ok := byName[k]; ok {
			if _, seen := visited[k]; !seen {
				visited[k] = 0
				queue = append(queue, k)
			}
		}
	}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		d := visited[cur]
		if d >= depth {
			continue
		}
		for next := range adj[cur] {
			if _, seen := visited[next]; !seen {
				visited[next] = d + 1
				queue = append(queue, next)
			}
		}
	}

	result := make([]TableDef, 0, len(visited))
	for k := range visited {
		result = append(result, byName[k])
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

// RenderCompact formats the schema graph in an ultra-dense LLM-friendly syntax (~90% smaller than pg_dump).
func RenderCompact(g Graph, maxTokens int) (string, bool) {
	var b strings.Builder
	fmt.Fprintf(&b, "# Schema Context (%s/%s | %d of %d tables)\n", g.Engine, g.Database, len(g.Tables), g.TotalTables)
	if len(g.SelectedSeed) > 0 {
		fmt.Fprintf(&b, "# Seed: %s (FK depth=%d)\n", strings.Join(g.SelectedSeed, ", "), g.Depth)
	}

	truncated := false
	maxChars := 0
	if maxTokens > 0 {
		maxChars = maxTokens * 4
	}

	for _, t := range g.Tables {
		var tb strings.Builder
		meta := ""
		if t.ApproxRows > 0 || t.SizeHuman != "" {
			meta = fmt.Sprintf(" (~%d rows, %s)", t.ApproxRows, t.SizeHuman)
		}
		fmt.Fprintf(&tb, "\n%s.%s%s\n", t.Schema, t.Name, meta)
		for _, c := range t.Columns {
			flags := []string{}
			if c.PrimaryKey {
				flags = append(flags, "PK")
			}
			if c.ForeignKey != "" {
				flags = append(flags, "FK->"+c.ForeignKey)
			}
			if !c.Nullable && !c.PrimaryKey {
				flags = append(flags, "NOT NULL")
			}
			if c.PII != "" {
				flags = append(flags, "PII:"+c.PII)
			}
			suffix := ""
			if len(flags) > 0 {
				suffix = " [" + strings.Join(flags, ", ") + "]"
			}
			fmt.Fprintf(&tb, "  - %s: %s%s\n", c.Name, c.Type, suffix)
		}
		if len(t.Indexes) > 0 {
			fmt.Fprintf(&tb, "  indexes: %s\n", strings.Join(t.Indexes, "; "))
		}

		if maxChars > 0 && b.Len()+tb.Len() > maxChars {
			truncated = true
			fmt.Fprintf(&b, "\n# ... truncated at --max-tokens=%d budget (narrow with --tables)\n", maxTokens)
			break
		}
		b.WriteString(tb.String())
	}

	return b.String(), truncated
}

// RenderMermaid emits a clean Mermaid `erDiagram` representing tables and FK relationships.
func RenderMermaid(g Graph) string {
	var b strings.Builder
	b.WriteString("erDiagram\n")
	for _, t := range g.Tables {
		fmt.Fprintf(&b, "    %s {\n", t.Name)
		for _, c := range t.Columns {
			key := ""
			if c.PrimaryKey {
				key = " PK"
			} else if c.ForeignKey != "" {
				key = " FK"
			}
			cleanType := strings.ReplaceAll(c.Type, " ", "_")
			fmt.Fprintf(&b, "        %s %s%s\n", cleanType, c.Name, key)
		}
		b.WriteString("    }\n")
	}
	for _, t := range g.Tables {
		for _, c := range t.Columns {
			if c.ForeignKey != "" {
				refTable, _, _ := strings.Cut(c.ForeignKey, ".")
				fmt.Fprintf(&b, "    %s }o--|| %s : %s\n", t.Name, refTable, c.Name)
			}
		}
	}
	return b.String()
}

var (
	reSQLTable    = regexp.MustCompile(`(?i)\b(?:FROM|JOIN|INTO|UPDATE|TABLE)\s+(?:ONLY\s+)?(?:[a-z0-9_]+\.)?"?([a-z][a-z0-9_]{1,62})"?`)
	reModelTable  = regexp.MustCompile(`(?i)(?:__tablename__|tableName|@@map|pgTable|mysqlTable)\s*[\(:=]\s*['"]([a-z][a-z0-9_]{1,62})['"]`)
)

// ExtractTablesFromDiffText parses SQL/ORM table identifiers referenced in a git diff.
func ExtractTablesFromDiffText(diffText string) []string {
	seen := make(map[string]struct{})
	skip := map[string]bool{
		"select": true, "where": true, "values": true, "set": true, "index": true,
		"exists": true, "if": true, "not": true, "null": true, "only": true,
	}
	for _, re := range []*regexp.Regexp{reSQLTable, reModelTable} {
		for _, m := range re.FindAllStringSubmatch(diffText, -1) {
			if len(m) < 2 {
				continue
			}
			name := strings.ToLower(m[1])
			if !skip[name] {
				seen[name] = struct{}{}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ExtractTablesFromGitDiff runs `git diff HEAD` in repoDir and extracts referenced table names.
func ExtractTablesFromGitDiff(ctx context.Context, repoDir string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "git", "diff", "HEAD")
	if repoDir != "" {
		cmd.Dir = repoDir
	}
	out, err := cmd.Output()
	if err != nil {
		// Fallback to unstaged diff if HEAD doesn't exist yet
		cmd2 := exec.CommandContext(ctx, "git", "diff")
		if repoDir != "" {
			cmd2.Dir = repoDir
		}
		out, err = cmd2.Output()
		if err != nil {
			return nil, fmt.Errorf("reading git diff: %w", err)
		}
	}
	return ExtractTablesFromDiffText(string(out)), nil
}

// LoadLiveTables queries PostgreSQL or MySQL information_schema to assemble TableDefs with PKs, FKs, indexes & PII tags.
func LoadLiveTables(ctx context.Context, db *sql.DB, engine instance.Engine) ([]TableDef, error) {
	switch engine {
	case instance.EnginePostgres:
		return loadPostgresTables(ctx, db)
	case instance.EngineMySQL:
		return loadMySQLTables(ctx, db)
	case instance.EngineSQLServer:
		return loadSQLServerTables(ctx, db)
	default:
		return nil, fmt.Errorf("schema context extraction is supported for postgres, mysql, and sqlserver (got %q)", engine)
	}
}

func loadPostgresTables(ctx context.Context, db *sql.DB) ([]TableDef, error) {
	tableMap := make(map[string]*TableDef)

	// 1. Columns
	colRows, err := db.QueryContext(ctx, `
		SELECT table_schema, table_name, column_name, data_type, is_nullable
		FROM information_schema.columns
		WHERE table_schema NOT IN ('pg_catalog', 'information_schema')
		ORDER BY table_schema, table_name, ordinal_position
	`)
	if err != nil {
		return nil, fmt.Errorf("querying postgres columns: %w", err)
	}
	defer colRows.Close()

	for colRows.Next() {
		var sch, tbl, col, dt, nullable string
		if err := colRows.Scan(&sch, &tbl, &col, &dt, &nullable); err != nil {
			return nil, err
		}
		key := sch + "." + tbl
		td, ok := tableMap[key]
		if !ok {
			td = &TableDef{Schema: sch, Name: tbl}
			tableMap[key] = td
		}
		piiCat, _ := redact.IsSensitiveColumn(col)
		td.Columns = append(td.Columns, ColumnDef{
			Name:     col,
			Type:     dt,
			Nullable: strings.EqualFold(nullable, "YES"),
			PII:      piiCat,
		})
	}
	if err := colRows.Err(); err != nil {
		return nil, err
	}

	// 2. Primary keys & Foreign keys
	fkRows, err := db.QueryContext(ctx, `
		SELECT
			tc.table_schema, tc.table_name, kcu.column_name, tc.constraint_type,
			COALESCE(ccu.table_name, ''), COALESCE(ccu.column_name, '')
		FROM information_schema.table_constraints tc
		JOIN information_schema.key_column_usage kcu
			ON tc.constraint_name = kcu.constraint_name AND tc.table_schema = kcu.table_schema
		LEFT JOIN information_schema.constraint_column_usage ccu
			ON ccu.constraint_name = tc.constraint_name AND ccu.table_schema = tc.table_schema AND tc.constraint_type = 'FOREIGN KEY'
		WHERE tc.table_schema NOT IN ('pg_catalog', 'information_schema')
			AND tc.constraint_type IN ('PRIMARY KEY', 'FOREIGN KEY')
	`)
	if err == nil {
		defer fkRows.Close()
		for fkRows.Next() {
			var sch, tbl, col, ctype, refTbl, refCol string
			if err := fkRows.Scan(&sch, &tbl, &col, &ctype, &refTbl, &refCol); err == nil {
				if td, ok := tableMap[sch+"."+tbl]; ok {
					for i := range td.Columns {
						if td.Columns[i].Name == col {
							if ctype == "PRIMARY KEY" {
								td.Columns[i].PrimaryKey = true
							} else if ctype == "FOREIGN KEY" && refTbl != "" {
								td.Columns[i].ForeignKey = refTbl + "." + refCol
							}
						}
					}
				}
			}
		}
	}

	// 3. Approx rows & sizes
	statRows, err := db.QueryContext(ctx, `
		SELECT schemaname, relname, n_live_tup, pg_total_relation_size(relid)
		FROM pg_stat_user_tables
	`)
	if err == nil {
		defer statRows.Close()
		for statRows.Next() {
			var sch, tbl string
			var rows, sz int64
			if err := statRows.Scan(&sch, &tbl, &rows, &sz); err == nil {
				if td, ok := tableMap[sch+"."+tbl]; ok {
					td.ApproxRows = rows
					td.SizeHuman = dbinspect.HumanBytes(sz)
				}
			}
		}
	}

	// 4. Indexes
	idxRows, err := db.QueryContext(ctx, `
		SELECT schemaname, tablename, indexname
		FROM pg_indexes
		WHERE schemaname NOT IN ('pg_catalog', 'information_schema')
	`)
	if err == nil {
		defer idxRows.Close()
		for idxRows.Next() {
			var sch, tbl, idx string
			if err := idxRows.Scan(&sch, &tbl, &idx); err == nil {
				if td, ok := tableMap[sch+"."+tbl]; ok {
					td.Indexes = append(td.Indexes, idx)
				}
			}
		}
	}

	out := make([]TableDef, 0, len(tableMap))
	for _, td := range tableMap {
		out = append(out, *td)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func loadMySQLTables(ctx context.Context, db *sql.DB) ([]TableDef, error) {
	tableMap := make(map[string]*TableDef)
	rows, err := db.QueryContext(ctx, `
		SELECT TABLE_SCHEMA, TABLE_NAME, COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE, COLUMN_KEY
		FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys')
		ORDER BY TABLE_SCHEMA, TABLE_NAME, ORDINAL_POSITION
	`)
	if err != nil {
		return nil, fmt.Errorf("querying mysql columns: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var sch, tbl, col, dt, nullable, key string
		if err := rows.Scan(&sch, &tbl, &col, &dt, &nullable, &key); err != nil {
			return nil, err
		}
		k := sch + "." + tbl
		td, ok := tableMap[k]
		if !ok {
			td = &TableDef{Schema: sch, Name: tbl}
			tableMap[k] = td
		}
		piiCat, _ := redact.IsSensitiveColumn(col)
		td.Columns = append(td.Columns, ColumnDef{
			Name:       col,
			Type:       dt,
			Nullable:   strings.EqualFold(nullable, "YES"),
			PrimaryKey: key == "PRI",
			PII:        piiCat,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]TableDef, 0, len(tableMap))
	for _, td := range tableMap {
		out = append(out, *td)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func loadSQLServerTables(ctx context.Context, db *sql.DB) ([]TableDef, error) {
	tableMap := make(map[string]*TableDef)
	rows, err := db.QueryContext(ctx, `
		SELECT TABLE_SCHEMA, TABLE_NAME, COLUMN_NAME, DATA_TYPE, IS_NULLABLE
		FROM INFORMATION_SCHEMA.COLUMNS
		WHERE TABLE_SCHEMA NOT IN ('sys', 'INFORMATION_SCHEMA')
		ORDER BY TABLE_SCHEMA, TABLE_NAME, ORDINAL_POSITION
	`)
	if err != nil {
		return nil, fmt.Errorf("querying sqlserver columns: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var sch, tbl, col, dt, nullable string
		if err := rows.Scan(&sch, &tbl, &col, &dt, &nullable); err != nil {
			return nil, err
		}
		k := sch + "." + tbl
		td, ok := tableMap[k]
		if !ok {
			td = &TableDef{Schema: sch, Name: tbl}
			tableMap[k] = td
		}
		piiCat, _ := redact.IsSensitiveColumn(col)
		td.Columns = append(td.Columns, ColumnDef{
			Name:     col,
			Type:     dt,
			Nullable: strings.EqualFold(nullable, "YES"),
			PII:      piiCat,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]TableDef, 0, len(tableMap))
	for _, td := range tableMap {
		out = append(out, *td)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
