package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"cloud.google.com/go/compute/metadata"
	"github.com/aBITnav/csql/internal/instance"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/option"
	sqladmin "google.golang.org/api/sqladmin/v1"
)

// SQLAdminClient implements AdminClient using the official Google Cloud SQL Admin API v1.
type SQLAdminClient struct {
	svc        *sqladmin.Service
	httpClient *http.Client
	tokenInfo  string // overrideable for testing
}

// ClientOptions configures SQLAdminClient creation.
type ClientOptions struct {
	Endpoint        string
	HTTPClient      *http.Client
	CredentialsFile string
	QuotaProject    string
	TokenInfoURL    string
}

// NewSQLAdminClient constructs a production AdminClient authenticated via ADC
// (gcloud user credentials, Workload Identity Federation, GCE metadata, or service account).
func NewSQLAdminClient(ctx context.Context, opts ClientOptions) (*SQLAdminClient, error) {
	var apiOpts []option.ClientOption
	if opts.Endpoint != "" {
		apiOpts = append(apiOpts, option.WithEndpoint(opts.Endpoint))
	}
	if opts.HTTPClient != nil {
		apiOpts = append(apiOpts, option.WithHTTPClient(opts.HTTPClient))
	}
	if opts.CredentialsFile != "" {
		apiOpts = append(apiOpts, option.WithCredentialsFile(opts.CredentialsFile))
	}
	if opts.QuotaProject != "" {
		apiOpts = append(apiOpts, option.WithQuotaProject(opts.QuotaProject))
	}

	svc, err := sqladmin.NewService(ctx, apiOpts...)
	if err != nil {
		return nil, fmt.Errorf("initializing Cloud SQL Admin client: %w", err)
	}

	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 8 * time.Second}
	}
	tokenInfoURL := opts.TokenInfoURL
	if tokenInfoURL == "" {
		tokenInfoURL = "https://oauth2.googleapis.com/tokeninfo"
	}

	return &SQLAdminClient{
		svc:        svc,
		httpClient: hc,
		tokenInfo:  tokenInfoURL,
	}, nil
}

// ListInstances returns all Cloud SQL instances in the specified GCP project.
func (c *SQLAdminClient) ListInstances(ctx context.Context, project string) ([]InstanceInfo, error) {
	project = strings.TrimSpace(project)
	if project == "" {
		return nil, errors.New("GCP project is required (pass --project, set GOOGLE_CLOUD_PROJECT, or configure default_project in .csql.yaml)")
	}

	resp, err := c.svc.Instances.List(project).Context(ctx).Do()
	if err != nil {
		return nil, fmt.Errorf("listing Cloud SQL instances in project %q: %w", project, err)
	}

	out := make([]InstanceInfo, 0, len(resp.Items))
	for _, item := range resp.Items {
		if item == nil {
			continue
		}
		out = append(out, mapDatabaseInstance(item))
	}
	return out, nil
}

// GetInstance fetches metadata for a single Cloud SQL instance.
func (c *SQLAdminClient) GetInstance(ctx context.Context, cn instance.ConnectionName) (InstanceInfo, error) {
	item, err := c.svc.Instances.Get(cn.Project, cn.Instance).Context(ctx).Do()
	if err != nil {
		return InstanceInfo{}, fmt.Errorf("getting Cloud SQL instance %s: %w", cn.String(), err)
	}
	return mapDatabaseInstance(item), nil
}

// ListBackups fetches recent backup runs for a Cloud SQL instance, newest first.
func (c *SQLAdminClient) ListBackups(ctx context.Context, cn instance.ConnectionName, limit int64) ([]BackupInfo, error) {
	if limit <= 0 {
		limit = 10
	}
	resp, err := c.svc.BackupRuns.List(cn.Project, cn.Instance).MaxResults(limit).Context(ctx).Do()
	if err != nil {
		return nil, fmt.Errorf("listing backups for %s: %w", cn.String(), err)
	}

	out := make([]BackupInfo, 0, len(resp.Items))
	for _, br := range resp.Items {
		if br == nil {
			continue
		}
		bi := BackupInfo{
			ID:          br.Id,
			Status:      br.Status,
			Type:        br.Type,
			Description: br.Description,
			Location:    br.Location,
		}
		if t, err := time.Parse(time.RFC3339, br.StartTime); err == nil {
			bi.StartTime = t
		}
		if t, err := time.Parse(time.RFC3339, br.EndTime); err == nil {
			bi.EndTime = t
		}
		out = append(out, bi)
	}
	return out, nil
}

// ListOperations returns recent Cloud SQL Admin operations (backups, failovers, patches, maintenance).
func (c *SQLAdminClient) ListOperations(ctx context.Context, cn instance.ConnectionName, limit int64) ([]OperationInfo, error) {
	if limit <= 0 {
		limit = 20
	}
	resp, err := c.svc.Operations.List(cn.Project).Instance(cn.Instance).MaxResults(limit).Context(ctx).Do()
	if err != nil {
		return nil, fmt.Errorf("listing operations for %s: %w", cn.String(), err)
	}
	out := make([]OperationInfo, 0, len(resp.Items))
	for _, op := range resp.Items {
		if op == nil {
			continue
		}
		out = append(out, mapOperation(op))
	}
	return out, nil
}

// AccessToken retrieves a fresh short-lived OAuth2 access token usable as an IAM DB password
// (equivalent to `aws rds generate-db-auth-token` / `az account get-access-token`).
func (c *SQLAdminClient) AccessToken(ctx context.Context) (TokenInfo, error) {
	creds, err := google.FindDefaultCredentials(ctx, "https://www.googleapis.com/auth/sqlservice.login")
	if err != nil {
		return TokenInfo{}, fmt.Errorf("finding ADC credentials for sqlservice.login: %w", err)
	}
	tok, err := creds.TokenSource.Token()
	if err != nil {
		return TokenInfo{}, fmt.Errorf("minting Cloud SQL IAM login token: %w", err)
	}
	principal := ""
	if ident, idErr := c.DetectIdentity(ctx); idErr == nil {
		principal = ident.Principal
	}
	return TokenInfo{
		AccessToken: tok.AccessToken,
		TokenType:   tok.TokenType,
		Expiry:      tok.Expiry,
		Principal:   principal,
	}, nil
}

// TriggerBackup initiates an on-demand backup run via the Cloud SQL Admin API.
func (c *SQLAdminClient) TriggerBackup(ctx context.Context, cn instance.ConnectionName, description string) (OperationInfo, error) {
	if strings.TrimSpace(description) == "" {
		description = fmt.Sprintf("csql on-demand pre-migration snapshot (%s)", time.Now().UTC().Format(time.RFC3339))
	}
	op, err := c.svc.BackupRuns.Insert(cn.Project, cn.Instance, &sqladmin.BackupRun{
		Description: description,
	}).Context(ctx).Do()
	if err != nil {
		return OperationInfo{}, fmt.Errorf("triggering backup for %s: %w", cn.String(), err)
	}
	return mapOperation(op), nil
}

// CloneInstance creates a Cloud SQL Fast Clone (or Point-in-Time Recovery clone) via instances.clone.
func (c *SQLAdminClient) CloneInstance(ctx context.Context, src instance.ConnectionName, req CloneRequest) (OperationInfo, error) {
	cloneCtx := &sqladmin.CloneContext{
		DestinationInstanceName: req.DestinationName,
	}
	if req.PointInTime != nil && !req.PointInTime.IsZero() {
		cloneCtx.PointInTime = req.PointInTime.UTC().Format(time.RFC3339)
	}
	op, err := c.svc.Instances.Clone(src.Project, src.Instance, &sqladmin.InstancesCloneRequest{
		CloneContext: cloneCtx,
	}).Context(ctx).Do()
	if err != nil {
		return OperationInfo{}, fmt.Errorf("cloning %s -> %s: %w", src.String(), req.DestinationName, err)
	}
	return mapOperation(op), nil
}

// PatchInstance updates tier and/or userLabels on a Cloud SQL instance (used for branch right-sizing & TTL tags).
func (c *SQLAdminClient) PatchInstance(ctx context.Context, cn instance.ConnectionName, tier string, labels map[string]string) (OperationInfo, error) {
	settings := &sqladmin.Settings{}
	if tier != "" {
		settings.Tier = tier
	}
	if len(labels) > 0 {
		settings.UserLabels = labels
	}
	op, err := c.svc.Instances.Patch(cn.Project, cn.Instance, &sqladmin.DatabaseInstance{
		Settings: settings,
	}).Context(ctx).Do()
	if err != nil {
		return OperationInfo{}, fmt.Errorf("patching instance %s: %w", cn.String(), err)
	}
	return mapOperation(op), nil
}

// DeleteInstance permanently deletes an ephemeral Cloud SQL instance (used by `csql branch destroy|reap`).
func (c *SQLAdminClient) DeleteInstance(ctx context.Context, cn instance.ConnectionName) (OperationInfo, error) {
	op, err := c.svc.Instances.Delete(cn.Project, cn.Instance).Context(ctx).Do()
	if err != nil {
		return OperationInfo{}, fmt.Errorf("deleting instance %s: %w", cn.String(), err)
	}
	return mapOperation(op), nil
}

// CreateIAMUser registers a Cloud SQL IAM user or service account login on the instance.
func (c *SQLAdminClient) CreateIAMUser(ctx context.Context, cn instance.ConnectionName, dbUser string, isServiceAccount bool) (OperationInfo, error) {
	userType := "CLOUD_IAM_USER"
	if isServiceAccount {
		userType = "CLOUD_IAM_SERVICE_ACCOUNT"
	}
	op, err := c.svc.Users.Insert(cn.Project, cn.Instance, &sqladmin.User{
		Name: dbUser,
		Type: userType,
	}).Context(ctx).Do()
	if err != nil {
		return OperationInfo{}, fmt.Errorf("creating Cloud SQL IAM user %q on %s: %w", dbUser, cn.String(), err)
	}
	return mapOperation(op), nil
}

// WaitOperation polls a Cloud SQL operation until status reaches DONE or ctx expires.
func (c *SQLAdminClient) WaitOperation(ctx context.Context, project, opName string, pollInterval time.Duration) (OperationInfo, error) {
	if pollInterval <= 0 {
		pollInterval = 3 * time.Second
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		op, err := c.svc.Operations.Get(project, opName).Context(ctx).Do()
		if err != nil {
			return OperationInfo{}, fmt.Errorf("polling operation %s: %w", opName, err)
		}
		info := mapOperation(op)
		if info.Status == "DONE" {
			if info.ErrorMessage != "" {
				return info, fmt.Errorf("operation %s failed: %s", opName, info.ErrorMessage)
			}
			return info, nil
		}

		select {
		case <-ctx.Done():
			return info, ctx.Err()
		case <-ticker.C:
		}
	}
}

// DetectIdentity inspects the active ADC/metadata/gcloud credentials and resolves
// the caller's email principal and token validity.
func (c *SQLAdminClient) DetectIdentity(ctx context.Context) (IdentityInfo, error) {
	creds, err := google.FindDefaultCredentials(ctx, sqladmin.SqlserviceAdminScope, "https://www.googleapis.com/auth/userinfo.email")
	if err != nil {
		return IdentityInfo{}, fmt.Errorf("no Application Default Credentials found (run `gcloud auth application-default login`): %w", err)
	}

	info := IdentityInfo{
		Source:       "adc",
		QuotaProject: creds.ProjectID,
	}

	// 1. Check JSON credentials for service account client_email.
	if len(creds.JSON) > 0 {
		var parsed struct {
			ClientEmail string `json:"client_email"`
			Type        string `json:"type"`
		}
		if json.Unmarshal(creds.JSON, &parsed) == nil && parsed.ClientEmail != "" {
			info.Principal = parsed.ClientEmail
			info.IsServiceAccount = strings.HasSuffix(parsed.ClientEmail, ".gserviceaccount.com")
		}
	}

	// 2. Fetch live access token to verify expiry & resolve user email if needed.
	tok, err := creds.TokenSource.Token()
	if err != nil {
		return info, fmt.Errorf("refreshing ADC OAuth2 token: %w", err)
	}
	info.TokenValid = tok.Valid()
	info.TokenExpiry = tok.Expiry

	if info.Principal == "" && tok.AccessToken != "" {
		if email, err := c.resolveTokenEmail(ctx, tok.AccessToken); err == nil && email != "" {
			info.Principal = email
			info.IsServiceAccount = strings.HasSuffix(email, ".gserviceaccount.com")
		}
	}

	// 3. Fallback to GCE metadata server when running on Cloud Run / GKE / GCE.
	if info.Principal == "" && metadata.OnGCE() {
		if email, err := metadata.EmailWithContext(ctx, "default"); err == nil && email != "" {
			info.Principal = email
			info.Source = "metadata"
			info.IsServiceAccount = true
		}
	}

	// 4. Final fallback to active gcloud config account (local dev convenience).
	if info.Principal == "" {
		if email := detectGcloudAccount(ctx); email != "" {
			info.Principal = email
			info.Source = "gcloud"
			info.IsServiceAccount = strings.HasSuffix(email, ".gserviceaccount.com")
		}
	}

	return info, nil
}

func (c *SQLAdminClient) resolveTokenEmail(ctx context.Context, accessToken string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.tokenInfo+"?access_token="+accessToken, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("tokeninfo HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", err
	}
	return strings.TrimSpace(payload.Email), nil
}

// DetectDefaultProject resolves the active GCP project from flag -> env -> gcloud config.
func DetectDefaultProject(ctx context.Context, explicit, cfgDefault string) string {
	if s := strings.TrimSpace(explicit); s != "" {
		return s
	}
	for _, envKey := range []string{"GOOGLE_CLOUD_PROJECT", "GCLOUD_PROJECT", "CLOUDSDK_CORE_PROJECT"} {
		if s := strings.TrimSpace(os.Getenv(envKey)); s != "" {
			return s
		}
	}
	if s := strings.TrimSpace(cfgDefault); s != "" {
		return s
	}
	if out, err := exec.CommandContext(ctx, "gcloud", "config", "get-value", "project").Output(); err == nil {
		val := strings.TrimSpace(string(out))
		if val != "" && val != "(unset)" {
			return val
		}
	}
	return ""
}

func detectGcloudAccount(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "gcloud", "config", "get-value", "account").Output()
	if err != nil {
		return ""
	}
	val := strings.TrimSpace(string(out))
	if val == "(unset)" {
		return ""
	}
	return val
}

func mapDatabaseInstance(item *sqladmin.DatabaseInstance) InstanceInfo {
	info := InstanceInfo{
		ConnectionName:  item.ConnectionName,
		Project:         item.Project,
		Region:          item.Region,
		Name:            item.Name,
		DatabaseVersion:    item.DatabaseVersion,
		Engine:             instance.NormalizeEngine(item.DatabaseVersion),
		State:              item.State,
		PSCDnsName:         item.DnsName,
		ReplicaNames:       item.ReplicaNames,
		MasterInstanceName: item.MasterInstanceName,
		DatabaseFlags:      make(map[string]string),
	}
	if item.DiskEncryptionConfiguration != nil {
		info.CMEKKeyName = item.DiskEncryptionConfiguration.KmsKeyName
	}

	for _, ip := range item.IpAddresses {
		if ip == nil {
			continue
		}
		switch strings.ToUpper(ip.Type) {
		case "PRIMARY":
			info.PublicIP = ip.IpAddress
		case "PRIVATE":
			info.PrivateIP = ip.IpAddress
		}
	}

	if item.Settings != nil {
		info.Tier = item.Settings.Tier
		info.Edition = item.Settings.Edition
		info.AvailabilityType = item.Settings.AvailabilityType
		info.DiskSizeGB = item.Settings.DataDiskSizeGb
		info.DiskType = item.Settings.DataDiskType
		if len(item.Settings.UserLabels) > 0 {
			info.Labels = make(map[string]string, len(item.Settings.UserLabels))
			for k, v := range item.Settings.UserLabels {
				info.Labels[k] = v
			}
		}
		if item.Settings.StorageAutoResize != nil {
			info.DiskAutoResize = *item.Settings.StorageAutoResize
		}
		if mw := item.Settings.MaintenanceWindow; mw != nil && mw.Day > 0 {
			days := []string{"", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}
			dayStr := fmt.Sprintf("Day%d", mw.Day)
			if mw.Day >= 1 && mw.Day <= 7 {
				dayStr = days[mw.Day]
			}
			info.MaintenanceWindow = fmt.Sprintf("%s %02d:00 UTC (%s)", dayStr, mw.Hour, mw.UpdateTrack)
		}

		if item.Settings.IpConfiguration != nil {
			info.RequireSSL = item.Settings.IpConfiguration.RequireSsl
			info.SSLMode = item.Settings.IpConfiguration.SslMode
			if item.Settings.IpConfiguration.PscConfig != nil {
				info.PSCEnabled = item.Settings.IpConfiguration.PscConfig.PscEnabled
			}
		}

		if item.Settings.BackupConfiguration != nil {
			bc := item.Settings.BackupConfiguration
			info.BackupsEnabled = bc.Enabled
			// PostgreSQL uses PointInTimeRecoveryEnabled; MySQL uses BinaryLogEnabled.
			info.PITREnabled = bc.PointInTimeRecoveryEnabled || bc.BinaryLogEnabled
			info.TransactionLogDays = bc.TransactionLogRetentionDays
			if bc.BackupRetentionSettings != nil {
				info.BackupRetentionCount = bc.BackupRetentionSettings.RetainedBackups
			}
		}

		for _, flag := range item.Settings.DatabaseFlags {
			if flag == nil {
				continue
			}
			info.DatabaseFlags[flag.Name] = flag.Value
			if flag.Name == "cloudsql.iam_authentication" && strings.EqualFold(flag.Value, "on") {
				info.IAMAuthEnabled = true
			}
		}
	}

	return info
}

func mapOperation(op *sqladmin.Operation) OperationInfo {
	if op == nil {
		return OperationInfo{}
	}
	info := OperationInfo{
		Name:          op.Name,
		OperationType: op.OperationType,
		Status:        op.Status,
		User:          op.User,
	}
	if t, err := time.Parse(time.RFC3339, op.InsertTime); err == nil {
		info.InsertTime = t
	}
	if t, err := time.Parse(time.RFC3339, op.StartTime); err == nil {
		info.StartTime = t
	}
	if t, err := time.Parse(time.RFC3339, op.EndTime); err == nil {
		info.EndTime = t
	}
	if op.Error != nil && len(op.Error.Errors) > 0 {
		msgs := make([]string, 0, len(op.Error.Errors))
		for _, e := range op.Error.Errors {
			if e != nil && e.Message != "" {
				msgs = append(msgs, fmt.Sprintf("%s: %s", e.Code, e.Message))
			}
		}
		info.ErrorMessage = strings.Join(msgs, "; ")
	}
	return info
}
