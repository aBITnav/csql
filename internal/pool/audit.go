package pool

import (
	"fmt"
	"math"

	"github.com/aBITnav/csql/internal/dbinspect"
)

// AuditInput captures fleet scaling parameters and live DB health metrics.
type AuditInput struct {
	Health             dbinspect.DBHealth
	ActiveQueries      []dbinspect.ActiveQuery
	MaxAppReplicas     int
	PoolSizePerReplica int
	ReservedAdminConns int // defaults to 15 (Cloud SQL superuser + replication + admin headroom)
	IdleTxWarnSeconds  float64
}

// AuditReport summarizes connection pool saturation math, leak signals, and concrete tuning guidance.
type AuditReport struct {
	MaxConnections         int      `json:"maxConnections"`
	ReservedAdminConns     int      `json:"reservedAdminConnections"`
	AvailableForApps       int      `json:"availableForApps"`
	CurrentTotalConns      int      `json:"currentTotalConnections"`
	CurrentUsagePct        float64  `json:"currentUsagePercent"`
	MaxAppReplicas         int      `json:"maxAppReplicas,omitempty"`
	PoolSizePerReplica     int      `json:"poolSizePerReplica,omitempty"`
	WorstCaseAppConns      int      `json:"worstCaseAppConnections,omitempty"`
	OversubscribedBy       int      `json:"oversubscribedBy,omitempty"`
	RecommendedPoolPerInst int      `json:"recommendedPoolPerReplica,omitempty"`
	IdleInTxLeaks          int      `json:"idleInTransactionLeaks"`
	Status                 string   `json:"status"` // HEALTHY, WARN, CRITICAL
	Recommendations        []string `json:"recommendations"`
}

// Evaluate computes worst-case connection pool math and inspects live sessions for leaks.
func Evaluate(in AuditInput) AuditReport {
	if in.ReservedAdminConns <= 0 {
		in.ReservedAdminConns = 15
	}
	if in.IdleTxWarnSeconds <= 0 {
		in.IdleTxWarnSeconds = 60
	}

	avail := in.Health.MaxConnections - in.ReservedAdminConns
	if avail < 0 {
		avail = 0
	}

	rep := AuditReport{
		MaxConnections:     in.Health.MaxConnections,
		ReservedAdminConns: in.ReservedAdminConns,
		AvailableForApps:   avail,
		CurrentTotalConns:  in.Health.TotalConnections,
		CurrentUsagePct:    in.Health.ConnectionPct,
		MaxAppReplicas:     in.MaxAppReplicas,
		PoolSizePerReplica: in.PoolSizePerReplica,
		Status:             "HEALTHY",
	}

	// 1. Live utilization check
	if in.Health.ConnectionPct >= 85 {
		rep.Status = "CRITICAL"
		rep.Recommendations = append(rep.Recommendations,
			fmt.Sprintf("Live connection usage is %.1f%% (%d/%d) — enable Cloud SQL Managed Connection Pooling (Enterprise Plus) or PgBouncer immediately",
				in.Health.ConnectionPct, in.Health.TotalConnections, in.Health.MaxConnections))
	} else if in.Health.ConnectionPct >= 70 {
		rep.Status = "WARN"
		rep.Recommendations = append(rep.Recommendations,
			fmt.Sprintf("Live connection usage is elevated at %.1f%% (%d/%d)", in.Health.ConnectionPct, in.Health.TotalConnections, in.Health.MaxConnections))
	}

	// 2. Fleet worst-case math (Cloud Run / GKE HPA scale-out)
	if in.MaxAppReplicas > 0 {
		rec := int(math.Floor(float64(avail) / float64(in.MaxAppReplicas)))
		if rec < 1 {
			rec = 1
		}
		rep.RecommendedPoolPerInst = rec

		if in.PoolSizePerReplica > 0 {
			worst := in.MaxAppReplicas * in.PoolSizePerReplica
			rep.WorstCaseAppConns = worst
			if worst > avail {
				rep.OversubscribedBy = worst - avail
				rep.Status = "CRITICAL"
				rep.Recommendations = append(rep.Recommendations,
					fmt.Sprintf("Worst-case fleet demand (%d replicas × %d pool = %d) exceeds available slots (%d) by %d — lower per-replica pool size to <= %d or enable Managed Connection Pooling / PgBouncer",
						in.MaxAppReplicas, in.PoolSizePerReplica, worst, avail, rep.OversubscribedBy, rec))
			} else {
				rep.Recommendations = append(rep.Recommendations,
					fmt.Sprintf("Fleet capacity safe: worst-case %d connections fits within %d available slots (headroom: %d)", worst, avail, avail-worst))
			}
		}
	}

	// 3. Detect long-lived `idle in transaction` leaks
	for _, q := range in.ActiveQueries {
		if q.State == "idle in transaction" && q.DurationSec >= in.IdleTxWarnSeconds {
			rep.IdleInTxLeaks++
		}
	}
	if rep.IdleInTxLeaks > 0 {
		if rep.Status == "HEALTHY" {
			rep.Status = "WARN"
		}
		rep.Recommendations = append(rep.Recommendations,
			fmt.Sprintf("Detected %d long-running `idle in transaction` session(s) (>= %.0fs) — set `idle_in_transaction_session_timeout = '60s'` on Cloud SQL to auto-reap leaked transactions",
				rep.IdleInTxLeaks, in.IdleTxWarnSeconds))
	}

	if len(rep.Recommendations) == 0 {
		rep.Recommendations = append(rep.Recommendations, "Connection pool utilization and session hygiene look healthy.")
	}
	return rep
}
