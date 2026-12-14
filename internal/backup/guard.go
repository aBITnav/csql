package backup

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/aBITnav/csql/internal/gcp"
	"github.com/aBITnav/csql/internal/instance"
)

// Policy defines the data-protection requirements verified before a risky operation.
type Policy struct {
	RequireAutomatedBackups bool          `json:"requireAutomatedBackups"`
	RequirePITR             bool          `json:"requirePITR"`
	MaxBackupAge            time.Duration `json:"maxBackupAge"`
}

// DefaultPolicy returns enterprise-safe pre-migration defaults.
func DefaultPolicy() Policy {
	return Policy{
		RequireAutomatedBackups: true,
		RequirePITR:             true,
		MaxBackupAge:            24 * time.Hour,
	}
}

// CheckStatus represents pass/warn/fail for an individual safety check.
type CheckStatus string

const (
	StatusPass CheckStatus = "PASS"
	StatusWarn CheckStatus = "WARN"
	StatusFail CheckStatus = "FAIL"
)

// CheckItem records one evaluated data-protection invariant.
type CheckItem struct {
	Name        string      `json:"name"`
	Status      CheckStatus `json:"status"`
	Detail      string      `json:"detail"`
	Remediation string      `json:"remediation,omitempty"`
}

// Report summarizes backup and PITR safety for a Cloud SQL instance.
type Report struct {
	Instance        string          `json:"instance"`
	Engine          instance.Engine `json:"engine"`
	Passed          bool            `json:"passed"`
	EvaluatedAt     time.Time       `json:"evaluatedAt"`
	LatestBackup    *gcp.BackupInfo `json:"latestBackup,omitempty"`
	BackupAge       string          `json:"backupAge,omitempty"`
	TriggeredBackup *gcp.OperationInfo `json:"triggeredBackup,omitempty"`
	Checks          []CheckItem     `json:"checks"`
}

// Guard evaluates Cloud SQL backup & PITR safety policies and can optionally
// trigger an on-demand pre-migration snapshot.
type Guard struct {
	Client       gcp.AdminClient
	Now          func() time.Time
	PollInterval time.Duration
}

// NewGuard constructs a Guard with production defaults.
func NewGuard(client gcp.AdminClient) *Guard {
	return &Guard{
		Client:       client,
		Now:          func() time.Time { return time.Now().UTC() },
		PollInterval: 3 * time.Second,
	}
}

// Evaluate checks instance backup configuration and latest successful backup freshness.
func (g *Guard) Evaluate(ctx context.Context, cn instance.ConnectionName, policy Policy) (Report, error) {
	now := g.Now()
	info, err := g.Client.GetInstance(ctx, cn)
	if err != nil {
		return Report{}, err
	}
	backups, err := g.Client.ListBackups(ctx, cn, 20)
	if err != nil {
		return Report{}, err
	}

	return EvaluateData(info, backups, policy, now), nil
}

// EnsureSafe evaluates the backup policy and, if takeBackup is true, creates an
// on-demand Cloud SQL backup and waits for completion before re-verifying.
func (g *Guard) EnsureSafe(ctx context.Context, cn instance.ConnectionName, policy Policy, takeBackup bool, description string) (Report, error) {
	if takeBackup {
		op, err := g.Client.TriggerBackup(ctx, cn, description)
		if err != nil {
			return Report{}, err
		}
		doneOp, err := g.Client.WaitOperation(ctx, cn.Project, op.Name, g.PollInterval)
		if err != nil {
			return Report{
				Instance:        cn.String(),
				Passed:          false,
				EvaluatedAt:     g.Now(),
				TriggeredBackup: &doneOp,
			}, err
		}
		report, err := g.Evaluate(ctx, cn, policy)
		if err != nil {
			return Report{}, err
		}
		report.TriggeredBackup = &doneOp
		return report, nil
	}

	return g.Evaluate(ctx, cn, policy)
}

// EvaluateData is a pure deterministic policy evaluator for unit testing and reuse.
func EvaluateData(info gcp.InstanceInfo, backups []gcp.BackupInfo, policy Policy, now time.Time) Report {
	report := Report{
		Instance:    info.ConnectionName,
		Engine:      info.Engine,
		Passed:      true,
		EvaluatedAt: now,
	}

	// 1. Automated Backups Enabled
	if info.BackupsEnabled {
		detail := "Automated backups enabled"
		if info.BackupRetentionCount > 0 {
			detail = fmt.Sprintf("Automated backups enabled (retaining %d backups)", info.BackupRetentionCount)
		}
		report.Checks = append(report.Checks, CheckItem{
			Name:   "Automated Backups",
			Status: StatusPass,
			Detail: detail,
		})
	} else {
		st := StatusWarn
		if policy.RequireAutomatedBackups {
			st = StatusFail
			report.Passed = false
		}
		report.Checks = append(report.Checks, CheckItem{
			Name:        "Automated Backups",
			Status:      st,
			Detail:      "Automated backups are disabled on this instance",
			Remediation: fmt.Sprintf("gcloud sql instances patch %s --project=%s --backup-start-time=02:00", info.Name, info.Project),
		})
	}

	// 2. Point-in-Time Recovery (PITR)
	if info.PITREnabled {
		detail := "Point-in-Time Recovery (PITR) enabled"
		if info.TransactionLogDays > 0 {
			detail = fmt.Sprintf("Point-in-Time Recovery enabled (%d days transaction log retention)", info.TransactionLogDays)
		}
		report.Checks = append(report.Checks, CheckItem{
			Name:   "Point-in-Time Recovery (PITR)",
			Status: StatusPass,
			Detail: detail,
		})
	} else {
		st := StatusWarn
		if policy.RequirePITR {
			st = StatusFail
			report.Passed = false
		}
		flag := "--enable-point-in-time-recovery"
		if info.Engine == instance.EngineMySQL {
			flag = "--enable-bin-log"
		}
		report.Checks = append(report.Checks, CheckItem{
			Name:        "Point-in-Time Recovery (PITR)",
			Status:      st,
			Detail:      "PITR / transaction log recovery is disabled",
			Remediation: fmt.Sprintf("gcloud sql instances patch %s --project=%s %s", info.Name, info.Project, flag),
		})
	}

	// 3. Latest Successful Backup Freshness (RPO Check)
	latest := findLatestSuccessful(backups)
	if latest == nil {
		st := StatusFail
		if policy.MaxBackupAge <= 0 && !policy.RequireAutomatedBackups {
			st = StatusWarn
		} else {
			report.Passed = false
		}
		report.Checks = append(report.Checks, CheckItem{
			Name:        "Latest Successful Backup (RPO)",
			Status:      st,
			Detail:      "No SUCCESSFUL backup runs found",
			Remediation: fmt.Sprintf("csql backup create -i %s  (or run with --take-backup)", info.ConnectionName),
		})
	} else {
		report.LatestBackup = latest
		refTime := latest.EndTime
		if refTime.IsZero() {
			refTime = latest.StartTime
		}
		age := now.Sub(refTime)
		if age < 0 {
			age = 0
		}
		report.BackupAge = age.Round(time.Minute).String()

		if policy.MaxBackupAge > 0 && age > policy.MaxBackupAge {
			report.Passed = false
			report.Checks = append(report.Checks, CheckItem{
				Name:        "Latest Successful Backup (RPO)",
				Status:      StatusFail,
				Detail:      fmt.Sprintf("Latest backup #%d (%s) is %s old — exceeds RPO threshold of %s", latest.ID, latest.Type, age.Round(time.Minute), policy.MaxBackupAge),
				Remediation: fmt.Sprintf("Run with --take-backup or `csql backup create -i %s` before migrating", info.ConnectionName),
			})
		} else {
			report.Checks = append(report.Checks, CheckItem{
				Name:   "Latest Successful Backup (RPO)",
				Status: StatusPass,
				Detail: fmt.Sprintf("Backup #%d (%s) succeeded %s ago (within %s RPO)", latest.ID, latest.Type, age.Round(time.Minute), policy.MaxBackupAge),
			})
		}
	}

	return report
}

func findLatestSuccessful(backups []gcp.BackupInfo) *gcp.BackupInfo {
	var ok []gcp.BackupInfo
	for _, b := range backups {
		if strings.EqualFold(b.Status, "SUCCESSFUL") {
			ok = append(ok, b)
		}
	}
	if len(ok) == 0 {
		return nil
	}
	sort.Slice(ok, func(i, j int) bool {
		ti := ok[i].EndTime
		if ti.IsZero() {
			ti = ok[i].StartTime
		}
		tj := ok[j].EndTime
		if tj.IsZero() {
			tj = ok[j].StartTime
		}
		return ti.After(tj)
	})
	latest := ok[0]
	return &latest
}
