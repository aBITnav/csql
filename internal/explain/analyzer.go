package explain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"

	"github.com/aBITnav/csql/internal/instance"
)

// Issue describes a concrete performance bottleneck discovered in a query plan.
type Issue struct {
	Code           string `json:"code"`
	Severity       string `json:"severity"` // WARN, HIGH
	Relation       string `json:"relation,omitempty"`
	Message        string `json:"message"`
	Recommendation string `json:"recommendation"`
}

// PlanNode is a flattened, agent-readable representation of a query execution node.
type PlanNode struct {
	NodeType        string  `json:"nodeType"`
	Relation        string  `json:"relation,omitempty"`
	IndexName       string  `json:"indexName,omitempty"`
	StartupCost     float64 `json:"startupCost"`
	TotalCost       float64 `json:"totalCost"`
	PlanRows        float64 `json:"planRows"`
	ActualRows      float64 `json:"actualRows,omitempty"`
	ActualTimeMs    float64 `json:"actualTimeMs,omitempty"`
	Filter          string  `json:"filter,omitempty"`
	SortSpaceType   string  `json:"sortSpaceType,omitempty"`
	SharedHitBlocks int64   `json:"sharedHitBlocks,omitempty"`
	SharedReadBlks  int64   `json:"sharedReadBlocks,omitempty"`
}

// Report summarizes an EXPLAIN (or EXPLAIN ANALYZE) run with actionable DBA insights.
type Report struct {
	Engine            instance.Engine `json:"engine"`
	Analyzed          bool            `json:"analyzed"`
	TotalCost         float64         `json:"totalCost"`
	ExecutionTimeMs   float64         `json:"executionTimeMs,omitempty"`
	PlanningTimeMs    float64         `json:"planningTimeMs,omitempty"`
	HasLargeSeqScan   bool            `json:"hasLargeSeqScan"`
	Nodes             []PlanNode      `json:"nodes"`
	Issues            []Issue         `json:"issues,omitempty"`
	CandidateIndexes  []string        `json:"candidateIndexes,omitempty"`
	RawPlanJSON       string          `json:"rawPlanJson,omitempty"`
}

type pgExplainRoot struct {
	Plan          pgPlanNode `json:"Plan"`
	PlanningTime  float64    `json:"Planning Time"`
	ExecutionTime float64    `json:"Execution Time"`
}

type pgPlanNode struct {
	NodeType        string       `json:"Node Type"`
	RelationName    string       `json:"Relation Name"`
	IndexName       string       `json:"Index Name"`
	StartupCost     float64      `json:"Startup Cost"`
	TotalCost       float64      `json:"Total Cost"`
	PlanRows        float64      `json:"Plan Rows"`
	ActualRows      float64      `json:"Actual Rows"`
	ActualTotalTime float64      `json:"Actual Total Time"`
	Filter          string       `json:"Filter"`
	SortSpaceType   string       `json:"Sort Space Type"`
	SharedHitBlocks int64        `json:"Shared Hit Blocks"`
	SharedReadBlks  int64        `json:"Shared Read Blocks"`
	Plans           []pgPlanNode `json:"Plans"`
}

var reFilterCol = regexp.MustCompile(`\(([a-z_][a-z0-9_]*)\s*(?:=|>=|<=|>|<|~~|ILIKE|LIKE)`)

// ParsePostgresPlanJSON parses the JSON output of PostgreSQL `EXPLAIN (FORMAT JSON)`
// (or `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON)`) into a structured Report with recommendations.
func ParsePostgresPlanJSON(raw string, analyzed bool) (Report, error) {
	var roots []pgExplainRoot
	if err := json.Unmarshal([]byte(raw), &roots); err != nil {
		return Report{}, fmt.Errorf("parsing postgres EXPLAIN JSON: %w", err)
	}
	if len(roots) == 0 {
		return Report{}, errors.New("empty EXPLAIN JSON array")
	}

	r := roots[0]
	rep := Report{
		Engine:          instance.EnginePostgres,
		Analyzed:        analyzed,
		TotalCost:       math.Round(r.Plan.TotalCost*100) / 100,
		PlanningTimeMs:  math.Round(r.PlanningTime*100) / 100,
		ExecutionTimeMs: math.Round(r.ExecutionTime*100) / 100,
		RawPlanJSON:     raw,
	}

	seenIdx := make(map[string]struct{})
	var walk func(n pgPlanNode)
	walk = func(n pgPlanNode) {
		pn := PlanNode{
			NodeType:        n.NodeType,
			Relation:        n.RelationName,
			IndexName:       n.IndexName,
			StartupCost:     n.StartupCost,
			TotalCost:       n.TotalCost,
			PlanRows:        n.PlanRows,
			ActualRows:      n.ActualRows,
			ActualTimeMs:    n.ActualTotalTime,
			Filter:          n.Filter,
			SortSpaceType:   n.SortSpaceType,
			SharedHitBlocks: n.SharedHitBlocks,
			SharedReadBlks:  n.SharedReadBlks,
		}
		rep.Nodes = append(rep.Nodes, pn)

		// 1. Sequential scan on large table with a selective filter
		if n.NodeType == "Seq Scan" && (n.PlanRows >= 10000 || n.TotalCost >= 5000) {
			rep.HasLargeSeqScan = true
			rec := fmt.Sprintf("Inspect predicates on %q and consider adding a targeted B-Tree or GIN index", n.RelationName)
			if cols := extractFilterColumns(n.Filter); len(cols) > 0 && n.RelationName != "" {
				idxSQL := fmt.Sprintf("CREATE INDEX CONCURRENTLY idx_%s_%s ON %s (%s);",
					n.RelationName, strings.Join(cols, "_"), n.RelationName, strings.Join(cols, ", "))
				if _, dup := seenIdx[idxSQL]; !dup {
					seenIdx[idxSQL] = struct{}{}
					rep.CandidateIndexes = append(rep.CandidateIndexes, idxSQL)
				}
				rec = "Consider candidate index: " + idxSQL
			}
			rep.Issues = append(rep.Issues, Issue{
				Code:           "SEQ_SCAN_LARGE_TABLE",
				Severity:       "HIGH",
				Relation:       n.RelationName,
				Message:        fmt.Sprintf("Sequential scan on %q (planRows=%.0f, cost=%.1f, filter=%q)", n.RelationName, n.PlanRows, n.TotalCost, n.Filter),
				Recommendation: rec,
			})
		}

		// 2. External disk sort spill
		if strings.EqualFold(n.SortSpaceType, "Disk") {
			rep.Issues = append(rep.Issues, Issue{
				Code:           "EXTERNAL_DISK_SORT",
				Severity:       "HIGH",
				Relation:       n.RelationName,
				Message:        "Sort spilled to temporary disk storage (Sort Space Type = Disk)",
				Recommendation: "Add an index matching the ORDER BY clause or increase session `work_mem`",
			})
		}

		// 3. Planner row-estimate drift (>10x divergence when analyzed)
		if analyzed && n.PlanRows > 0 && n.ActualRows > 0 {
			ratio := n.ActualRows / n.PlanRows
			if ratio >= 10 || ratio <= 0.1 {
				rep.Issues = append(rep.Issues, Issue{
					Code:           "STALE_STATISTICS",
					Severity:       "WARN",
					Relation:       n.RelationName,
					Message:        fmt.Sprintf("Row estimate diverged significantly on %s (planned=%.0f vs actual=%.0f)", n.NodeType, n.PlanRows, n.ActualRows),
					Recommendation: fmt.Sprintf("Run `ANALYZE %s;` or create extended statistics (`CREATE STATISTICS`) for correlated columns", n.RelationName),
				})
			}
		}

		for _, child := range n.Plans {
			walk(child)
		}
	}

	walk(r.Plan)
	return rep, nil
}

// RunPostgresExplain executes EXPLAIN (FORMAT JSON) — or EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON)
// inside a rolled-back READ ONLY transaction — and returns a structured Report.
func RunPostgresExplain(ctx context.Context, db *sql.DB, sqlText string, analyze bool) (Report, error) {
	q := strings.TrimSpace(sqlText)
	if q == "" {
		return Report{}, errors.New("SQL query cannot be empty")
	}

	prefix := "EXPLAIN (FORMAT JSON) "
	if analyze {
		prefix = "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "
	}

	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Report{}, fmt.Errorf("starting read-only EXPLAIN transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var raw string
	if err := tx.QueryRowContext(ctx, prefix+q).Scan(&raw); err != nil {
		return Report{}, fmt.Errorf("running EXPLAIN: %w", err)
	}
	return ParsePostgresPlanJSON(raw, analyze)
}

// HypoPGResult captures before/after planner costs when simulating a candidate index with hypopg.
type HypoPGResult struct {
	IndexSQL       string  `json:"indexSql"`
	CostBefore     float64 `json:"costBefore"`
	CostAfter      float64 `json:"costAfter"`
	ReductionPct   float64 `json:"reductionPercent"`
	AdoptedByPlan  bool    `json:"adoptedByPlanner"`
}

// SimulateWithHypoPG tests a candidate CREATE INDEX statement using the PostgreSQL `hypopg`
// extension (zero disk space, zero table lock) and returns the exact planner cost delta.
func SimulateWithHypoPG(ctx context.Context, db *sql.DB, querySQL, indexSQL string) (HypoPGResult, error) {
	var hasHypo bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_extension WHERE extname = 'hypopg')`).Scan(&hasHypo); err != nil || !hasHypo {
		return HypoPGResult{}, errors.New("hypopg extension is not installed on this database")
	}

	beforeRep, err := RunPostgresExplain(ctx, db, querySQL, false)
	if err != nil {
		return HypoPGResult{}, err
	}

	// hypopg indexes live only in the current backend session; use a single pinned connection.
	conn, err := db.Conn(ctx)
	if err != nil {
		return HypoPGResult{}, err
	}
	defer conn.Close()
	defer func() { _, _ = conn.ExecContext(context.Background(), `SELECT hypopg_reset()`) }()

	cleanIdx := strings.ReplaceAll(indexSQL, "CONCURRENTLY ", "")
	var oid int64
	var idxName string
	if err := conn.QueryRowContext(ctx, `SELECT indexrelid, indexname FROM hypopg_create_index($1)`, cleanIdx).Scan(&oid, &idxName); err != nil {
		return HypoPGResult{}, fmt.Errorf("hypopg_create_index failed: %w", err)
	}

	var rawAfter string
	if err := conn.QueryRowContext(ctx, `EXPLAIN (FORMAT JSON) `+querySQL).Scan(&rawAfter); err != nil {
		return HypoPGResult{}, err
	}
	afterRep, err := ParsePostgresPlanJSON(rawAfter, false)
	if err != nil {
		return HypoPGResult{}, err
	}

	adopted := strings.Contains(rawAfter, idxName)
	reduction := 0.0
	if beforeRep.TotalCost > 0 {
		reduction = math.Round(((beforeRep.TotalCost-afterRep.TotalCost)/beforeRep.TotalCost)*10000) / 100
	}

	return HypoPGResult{
		IndexSQL:      indexSQL,
		CostBefore:    beforeRep.TotalCost,
		CostAfter:     afterRep.TotalCost,
		ReductionPct:  reduction,
		AdoptedByPlan: adopted,
	}, nil
}

func extractFilterColumns(filter string) []string {
	matches := reFilterCol.FindAllStringSubmatch(filter, -1)
	seen := make(map[string]struct{})
	var cols []string
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		c := strings.ToLower(m[1])
		if _, dup := seen[c]; !dup {
			seen[c] = struct{}{}
			cols = append(cols, c)
		}
		if len(cols) >= 3 {
			break
		}
	}
	return cols
}
