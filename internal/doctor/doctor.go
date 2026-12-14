package doctor

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/aBITnav/csql/internal/backup"
	"github.com/aBITnav/csql/internal/gcp"
	"github.com/aBITnav/csql/internal/instance"
	"github.com/aBITnav/csql/internal/tunnel"
)

// Severity describes the result of a diagnostic probe.
type Severity string

const (
	SeverityPass Severity = "PASS"
	SeverityWarn Severity = "WARN"
	SeverityFail Severity = "FAIL"
)

// Check represents one structured diagnostic finding with remediation guidance.
type Check struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Status      Severity `json:"status"`
	Detail      string   `json:"detail"`
	Remediation string   `json:"remediation,omitempty"`
}

// Report aggregates all diagnostic checks for a Cloud SQL instance.
type Report struct {
	Instance     string            `json:"instance"`
	Engine       instance.Engine   `json:"engine"`
	Healthy      bool              `json:"healthy"`
	PassCount    int               `json:"passCount"`
	WarnCount    int               `json:"warnCount"`
	FailCount    int               `json:"failCount"`
	Checks       []Check           `json:"checks"`
	Identity     *gcp.IdentityInfo `json:"identity,omitempty"`
	InstanceInfo *gcp.InstanceInfo `json:"instanceInfo,omitempty"`
}

// Options configures a diagnostic run.
type Options struct {
	ConnectionName instance.ConnectionName
	IPType         instance.IPType
	IAMAuth        bool
	SkipDialProbe  bool
	DialOverride   tunnel.DialFunc
	LookPath       func(file string) (string, error)
}

// Runner executes Cloud SQL connectivity and configuration diagnostics.
type Runner struct {
	Client gcp.AdminClient
	Now    func() time.Time
}

// NewRunner creates a diagnostic Runner.
func NewRunner(client gcp.AdminClient) *Runner {
	return &Runner{
		Client: client,
		Now:    func() time.Time { return time.Now().UTC() },
	}
}

// Run executes the full diagnostic suite and returns a structured Report.
func (r *Runner) Run(ctx context.Context, opts Options) Report {
	lookPath := opts.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	rep := Report{
		Instance: opts.ConnectionName.String(),
		Healthy:  true,
	}

	add := func(c Check) {
		rep.Checks = append(rep.Checks, c)
		switch c.Status {
		case SeverityPass:
			rep.PassCount++
		case SeverityWarn:
			rep.WarnCount++
		case SeverityFail:
			rep.FailCount++
			rep.Healthy = false
		}
	}

	// 1. GCP Caller Identity & Token Health
	ident, identErr := r.Client.DetectIdentity(ctx)
	if identErr != nil {
		add(Check{
			ID:          "auth.adc",
			Title:       "GCP Application Default Credentials",
			Status:      SeverityFail,
			Detail:      identErr.Error(),
			Remediation: "Run `gcloud auth application-default login` (or configure Workload Identity Federation in CI)",
		})
	} else {
		rep.Identity = &ident
		status := SeverityPass
		detail := fmt.Sprintf("Authenticated as %s (source=%s)", fallbackStr(ident.Principal, "ADC principal"), ident.Source)
		remediation := ""
		if !ident.TokenValid {
			status = SeverityFail
			detail = "OAuth2 access token is invalid or expired"
			remediation = "Run `gcloud auth application-default login` to refresh expired credentials"
		} else if !ident.TokenExpiry.IsZero() && time.Until(ident.TokenExpiry) < 5*time.Minute {
			status = SeverityWarn
			detail += fmt.Sprintf(" — token expires soon (%s)", time.Until(ident.TokenExpiry).Round(time.Second))
		}
		add(Check{
			ID:          "auth.adc",
			Title:       "GCP Application Default Credentials",
			Status:      status,
			Detail:      detail,
			Remediation: remediation,
		})
	}

	// 2. Cloud SQL Instance Metadata & State
	info, instErr := r.Client.GetInstance(ctx, opts.ConnectionName)
	if instErr != nil {
		add(Check{
			ID:          "instance.metadata",
			Title:       "Cloud SQL Admin API & Instance Access",
			Status:      SeverityFail,
			Detail:      instErr.Error(),
			Remediation: fmt.Sprintf("Verify `roles/cloudsql.client` IAM role on project %q and confirm connection name %s", opts.ConnectionName.Project, opts.ConnectionName.String()),
		})
		return rep
	}
	rep.InstanceInfo = &info
	rep.Engine = info.Engine

	if strings.EqualFold(info.State, "RUNNABLE") {
		add(Check{
			ID:     "instance.state",
			Title:  "Instance Operational State",
			Status: SeverityPass,
			Detail: fmt.Sprintf("%s (%s, tier=%s, availability=%s)", info.State, info.DatabaseVersion, fallbackStr(info.Tier, "unknown"), fallbackStr(info.AvailabilityType, "ZONAL")),
		})
	} else {
		add(Check{
			ID:          "instance.state",
			Title:       "Instance Operational State",
			Status:      SeverityFail,
			Detail:      fmt.Sprintf("Instance state is %q (expected RUNNABLE)", info.State),
			Remediation: fmt.Sprintf("Inspect instance status: `gcloud sql instances describe %s --project=%s`", info.Name, info.Project),
		})
	}

	// 3. IAM Database Authentication Readiness
	if opts.IAMAuth {
		if info.Engine == instance.EngineSQLServer {
			add(Check{
				ID:          "auth.iam_db",
				Title:       "IAM Database Authentication",
				Status:      SeverityFail,
				Detail:      "Cloud SQL IAM Database Authentication is not supported on SQL Server instances",
				Remediation: "Connect using native SQL Server authentication (`--iam=false --user=sqlserver`)",
			})
		} else if !info.IAMAuthEnabled {
			add(Check{
				ID:          "auth.iam_db",
				Title:       "IAM Database Authentication",
				Status:      SeverityFail,
				Detail:      "Database flag `cloudsql.iam_authentication` is not enabled on this instance",
				Remediation: fmt.Sprintf("Enable IAM auth: `gcloud sql instances patch %s --project=%s --database-flags=cloudsql.iam_authentication=on`", info.Name, info.Project),
			})
		} else {
			iamUser := ""
			if rep.Identity != nil && rep.Identity.Principal != "" {
				iamUser = instance.FormatIAMUsername(rep.Identity.Principal, info.Engine)
			}
			detail := "Flag `cloudsql.iam_authentication=on` is active"
			if iamUser != "" {
				detail += fmt.Sprintf(" (derived DB user: `%s`)", iamUser)
			}
			add(Check{
				ID:     "auth.iam_db",
				Title:  "IAM Database Authentication",
				Status: SeverityPass,
				Detail: detail,
			})
		}
	} else {
		detail := "Built-in password authentication requested"
		if info.IAMAuthEnabled {
			detail += " (tip: IAM auth is enabled on this instance — pass `--iam` for passwordless connections)"
		}
		add(Check{
			ID:     "auth.iam_db",
			Title:  "IAM Database Authentication",
			Status: SeverityPass,
			Detail: detail,
		})
	}

	// 4. Network & IP Routing Compatibility
	add(checkNetworkRouting(info, opts.IPType))

	// 5. Transport Security Posture
	if info.RequireSSL || strings.EqualFold(info.SSLMode, "ENCRYPTED_ONLY") || strings.EqualFold(info.SSLMode, "TRUSTED_CLIENT_CERTIFICATE_REQUIRED") {
		add(Check{
			ID:     "security.tls",
			Title:  "Transport Encryption Posture",
			Status: SeverityPass,
			Detail: fmt.Sprintf("Strict TLS enforced (sslMode=%s, requireSsl=%v); csql uses mTLS 1.3 automatically", fallbackStr(info.SSLMode, "ENCRYPTED_ONLY"), info.RequireSSL),
		})
	} else {
		add(Check{
			ID:          "security.tls",
			Title:       "Transport Encryption Posture",
			Status:      SeverityWarn,
			Detail:      "Instance allows unencrypted direct connections (csql itself still uses mTLS 1.3)",
			Remediation: fmt.Sprintf("Enforce encrypted-only connections: `gcloud sql instances patch %s --project=%s --require-ssl`", info.Name, info.Project),
		})
	}

	// 6. Backup & PITR Data Protection Posture
	backups, bErr := r.Client.ListBackups(ctx, opts.ConnectionName, 10)
	if bErr != nil {
		add(Check{
			ID:     "dataprotection.backups",
			Title:  "Backup & PITR Readiness",
			Status: SeverityWarn,
			Detail: fmt.Sprintf("Could not inspect backup runs: %v", bErr),
		})
	} else {
		bRep := backup.EvaluateData(info, backups, backup.DefaultPolicy(), r.Now())
		if bRep.Passed {
			add(Check{
				ID:     "dataprotection.backups",
				Title:  "Backup & PITR Readiness",
				Status: SeverityPass,
				Detail: fmt.Sprintf("Automated backups & PITR active; latest backup age: %s", fallbackStr(bRep.BackupAge, "fresh")),
			})
		} else {
			var issues []string
			var rem string
			for _, c := range bRep.Checks {
				if c.Status == backup.StatusFail {
					issues = append(issues, c.Detail)
					if rem == "" {
						rem = c.Remediation
					}
				}
			}
			add(Check{
				ID:          "dataprotection.backups",
				Title:       "Backup & PITR Readiness",
				Status:      SeverityWarn,
				Detail:      strings.Join(issues, "; "),
				Remediation: rem,
			})
		}
	}

	// 7. Engine-Specific Advisories
	add(checkEngineAdvisory(info))

	// 8. Local Database Client Binary Availability
	add(checkLocalClient(info.Engine, lookPath))

	// 9. Live End-to-End Ephemeral Tunnel Dial Probe
	if !opts.SkipDialProbe {
		srv, err := tunnel.Start(ctx, tunnel.Options{
			ConnectionName: opts.ConnectionName,
			Port:           0,
			IPType:         opts.IPType,
			IAMAuth:        opts.IAMAuth,
			LazyRefresh:    true,
			DialOverride:   opts.DialOverride,
		})
		if err != nil {
			add(Check{
				ID:          "tunnel.probe",
				Title:       "Live mTLS Dial Probe",
				Status:      SeverityFail,
				Detail:      fmt.Sprintf("Failed to initialize Cloud SQL dialer: %v", err),
				Remediation: "Confirm network egress to sqladmin.googleapis.com and TCP port 3307 on the target instance IP",
			})
		} else {
			latency, probeErr := srv.Probe(ctx)
			_ = srv.Close()
			if probeErr != nil {
				add(Check{
					ID:          "tunnel.probe",
					Title:       "Live mTLS Dial Probe",
					Status:      SeverityFail,
					Detail:      fmt.Sprintf("mTLS dial handshake failed: %v", probeErr),
					Remediation: networkDialHint(info, opts.IPType),
				})
			} else {
				add(Check{
					ID:     "tunnel.probe",
					Title:  "Live mTLS Dial Probe",
					Status: SeverityPass,
					Detail: fmt.Sprintf("mTLS 1.3 handshake succeeded in %s", latency.Round(time.Millisecond)),
				})
			}
		}
	}

	return rep
}

func checkNetworkRouting(info gcp.InstanceInfo, requested instance.IPType) Check {
	available := []string{}
	if info.PublicIP != "" {
		available = append(available, "public="+info.PublicIP)
	}
	if info.PrivateIP != "" {
		available = append(available, "private="+info.PrivateIP)
	}
	if info.PSCEnabled {
		available = append(available, "psc="+fallbackStr(info.PSCDnsName, "enabled"))
	}

	switch requested {
	case instance.IPTypePublic:
		if info.PublicIP == "" {
			return Check{
				ID:          "network.ip",
				Title:       "Network & IP Routing",
				Status:      SeverityFail,
				Detail:      fmt.Sprintf("Requested --ip-type=public, but instance has no public IP (available: %s)", strings.Join(available, ", ")),
				Remediation: "Pass `--ip-type=private` or `--ip-type=psc` from within an authorized VPC/VPN",
			}
		}
	case instance.IPTypePrivate:
		if info.PrivateIP == "" {
			return Check{
				ID:          "network.ip",
				Title:       "Network & IP Routing",
				Status:      SeverityFail,
				Detail:      fmt.Sprintf("Requested --ip-type=private, but instance has no Private IP (available: %s)", strings.Join(available, ", ")),
				Remediation: "Pass `--ip-type=public` or enable Private Services Access on the instance",
			}
		}
	case instance.IPTypePSC:
		if !info.PSCEnabled {
			return Check{
				ID:          "network.ip",
				Title:       "Network & IP Routing",
				Status:      SeverityFail,
				Detail:      "Requested --ip-type=psc, but Private Service Connect is not enabled on this instance",
				Remediation: "Pass `--ip-type=private` or `--ip-type=public`",
			}
		}
	}

	if len(available) == 0 {
		return Check{
			ID:     "network.ip",
			Title:  "Network & IP Routing",
			Status: SeverityFail,
			Detail: "Instance reports no reachable Public, Private, or PSC endpoints",
		}
	}

	return Check{
		ID:     "network.ip",
		Title:  "Network & IP Routing",
		Status: SeverityPass,
		Detail: fmt.Sprintf("Mode=%s | Endpoints: %s", fallbackStr(string(requested), "auto"), strings.Join(available, ", ")),
	}
}

func checkEngineAdvisory(info gcp.InstanceInfo) Check {
	v := strings.ToUpper(info.DatabaseVersion)
	switch {
	case strings.HasPrefix(v, "MYSQL_8_4"):
		return Check{
			ID:     "engine.advisory",
			Title:  "Engine & Driver Compatibility",
			Status: SeverityWarn,
			Detail: "MySQL 8.4 defaults to `caching_sha2_password`; older MySQL clients or Unix-socket flows may reject auth handshakes — TCP loopback via csql avoids Unix-socket plugin issues",
		}
	case info.Engine == instance.EnginePostgres:
		return Check{
			ID:     "engine.advisory",
			Title:  "Engine & Driver Compatibility",
			Status: SeverityPass,
			Detail: fmt.Sprintf("%s detected — compatible with psql, pgcli, pgx, Prisma, Drizzle, and IAM AuthN", info.DatabaseVersion),
		}
	case info.Engine == instance.EngineMySQL:
		return Check{
			ID:     "engine.advisory",
			Title:  "Engine & Driver Compatibility",
			Status: SeverityPass,
			Detail: fmt.Sprintf("%s detected — compatible with mysql CLI, mycli, and IAM AuthN", info.DatabaseVersion),
		}
	default:
		return Check{
			ID:     "engine.advisory",
			Title:  "Engine & Driver Compatibility",
			Status: SeverityPass,
			Detail: fmt.Sprintf("Database engine: %s", fallbackStr(info.DatabaseVersion, "unknown")),
		}
	}
}

func checkLocalClient(engine instance.Engine, lookPath func(string) (string, error)) Check {
	var candidates []string
	var installHint string
	switch engine {
	case instance.EnginePostgres:
		candidates = []string{"psql", "pgcli"}
		installHint = "Install psql via `brew install libpq` (macOS) or `apt install postgresql-client` (Linux)"
	case instance.EngineMySQL:
		candidates = []string{"mysql", "mycli"}
		installHint = "Install mysql client via `brew install mysql-client` (macOS) or `apt install default-mysql-client` (Linux)"
	case instance.EngineSQLServer:
		candidates = []string{"sqlcmd"}
		installHint = "Install sqlcmd via `brew install sqlcmd`"
	default:
		candidates = []string{"psql", "mysql"}
		installHint = "Install psql or mysql client for interactive shell sessions"
	}

	var found []string
	for _, bin := range candidates {
		if p, err := lookPath(bin); err == nil {
			found = append(found, fmt.Sprintf("%s (%s)", bin, p))
		}
	}
	if len(found) == 0 {
		return Check{
			ID:          "local.clients",
			Title:       "Local Database CLI Clients",
			Status:      SeverityWarn,
			Detail:      fmt.Sprintf("None of [%s] found in PATH (csql proxy & csql run still work without them)", strings.Join(candidates, ", ")),
			Remediation: installHint,
		}
	}
	return Check{
		ID:     "local.clients",
		Title:  "Local Database CLI Clients",
		Status: SeverityPass,
		Detail: "Found: " + strings.Join(found, ", "),
	}
}

func networkDialHint(info gcp.InstanceInfo, requested instance.IPType) string {
	if requested == instance.IPTypePrivate || (info.PublicIP == "" && info.PrivateIP != "") {
		return "Instance uses Private IP — ensure this machine has VPC/VPN/IAP connectivity to " + info.PrivateIP + ":3307"
	}
	return "Verify outbound TCP 3307 is not blocked by corporate firewall and that IAM role `roles/cloudsql.client` is granted"
}

func fallbackStr(val, def string) string {
	if strings.TrimSpace(val) == "" {
		return def
	}
	return val
}
