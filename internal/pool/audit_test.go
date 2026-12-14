package pool

import (
	"testing"

	"github.com/aBITnav/csql/internal/dbinspect"
)

func TestEvaluateOversubscribedFleetAndIdleInTxLeaks(t *testing.T) {
	rep := Evaluate(AuditInput{
		Health: dbinspect.DBHealth{
			MaxConnections:   200,
			TotalConnections: 40,
			ConnectionPct:    20.0,
		},
		ActiveQueries: []dbinspect.ActiveQuery{
			{PID: "101", State: "idle in transaction", DurationSec: 120},
			{PID: "102", State: "active", DurationSec: 2},
		},
		MaxAppReplicas:     30,
		PoolSizePerReplica: 10,
	})

	// 200 max - 15 reserved = 185 available. 30 * 10 = 300 -> oversubscribed by 115, recommended = floor(185/30) = 6.
	if rep.AvailableForApps != 185 {
		t.Fatalf("got AvailableForApps=%d, want 185", rep.AvailableForApps)
	}
	if rep.WorstCaseAppConns != 300 || rep.OversubscribedBy != 115 {
		t.Fatalf("got worst=%d oversub=%d, want 300/115", rep.WorstCaseAppConns, rep.OversubscribedBy)
	}
	if rep.RecommendedPoolPerInst != 6 {
		t.Fatalf("got RecommendedPoolPerInst=%d, want 6", rep.RecommendedPoolPerInst)
	}
	if rep.IdleInTxLeaks != 1 || rep.Status != "CRITICAL" {
		t.Fatalf("expected 1 leak and CRITICAL status, got %+v", rep)
	}
}

func TestEvaluateHealthyFleet(t *testing.T) {
	rep := Evaluate(AuditInput{
		Health: dbinspect.DBHealth{
			MaxConnections:   200,
			TotalConnections: 25,
			ConnectionPct:    12.5,
		},
		MaxAppReplicas:     10,
		PoolSizePerReplica: 10,
	})
	if rep.Status != "HEALTHY" || rep.OversubscribedBy != 0 || rep.IdleInTxLeaks != 0 {
		t.Fatalf("expected HEALTHY fleet, got %+v", rep)
	}
}
