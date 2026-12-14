package explain

import (
	"strings"
	"testing"
)

func TestParsePostgresPlanJSONDetectsBottlenecksAndSuggestsIndex(t *testing.T) {
	rawPlan := `[
	  {
	    "Plan": {
	      "Node Type": "Sort",
	      "Startup Cost": 12450.25,
	      "Total Cost": 12950.75,
	      "Plan Rows": 15000,
	      "Actual Rows": 14800,
	      "Actual Total Time": 412.6,
	      "Sort Space Type": "Disk",
	      "Plans": [
	        {
	          "Node Type": "Seq Scan",
	          "Relation Name": "orders",
	          "Startup Cost": 0.0,
	          "Total Cost": 11200.0,
	          "Plan Rows": 500,
	          "Actual Rows": 14800,
	          "Actual Total Time": 280.1,
	          "Filter": "((tenant_id = 42) AND (status = 'PENDING'::text))",
	          "Shared Hit Blocks": 100,
	          "Shared Read Blocks": 4200
	        }
	      ]
	    },
	    "Planning Time": 0.42,
	    "Execution Time": 415.88
	  }
	]`

	rep, err := ParsePostgresPlanJSON(rawPlan, true)
	if err != nil {
		t.Fatalf("ParsePostgresPlanJSON failed: %v", err)
	}
	if !rep.HasLargeSeqScan || rep.TotalCost != 12950.75 || rep.ExecutionTimeMs != 415.88 {
		t.Fatalf("unexpected report summary: %+v", rep)
	}
	if len(rep.CandidateIndexes) != 1 || !strings.Contains(rep.CandidateIndexes[0], "CREATE INDEX CONCURRENTLY idx_orders_tenant_id_status ON orders (tenant_id, status);") {
		t.Fatalf("unexpected candidate indexes: %#v", rep.CandidateIndexes)
	}

	codes := map[string]bool{}
	for _, iss := range rep.Issues {
		codes[iss.Code] = true
	}
	for _, want := range []string{"SEQ_SCAN_LARGE_TABLE", "EXTERNAL_DISK_SORT", "STALE_STATISTICS"} {
		if !codes[want] {
			t.Errorf("expected issue code %s, got %+v", want, rep.Issues)
		}
	}
}

func TestParsePostgresPlanJSONCleanIndexScan(t *testing.T) {
	rawPlan := `[
	  {
	    "Plan": {
	      "Node Type": "Index Scan",
	      "Index Name": "idx_orders_tenant_status",
	      "Relation Name": "orders",
	      "Startup Cost": 0.43,
	      "Total Cost": 12.85,
	      "Plan Rows": 25,
	      "Actual Rows": 22,
	      "Actual Total Time": 0.34
	    },
	    "Planning Time": 0.15,
	    "Execution Time": 0.38
	  }
	]`
	rep, err := ParsePostgresPlanJSON(rawPlan, true)
	if err != nil {
		t.Fatalf("ParsePostgresPlanJSON failed: %v", err)
	}
	if rep.HasLargeSeqScan || len(rep.Issues) != 0 || len(rep.CandidateIndexes) != 0 {
		t.Fatalf("expected clean plan with 0 issues, got %+v", rep)
	}
}
