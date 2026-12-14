package gcp

import (
	"context"
	"time"

	"github.com/aBITnav/csql/internal/instance"
)

// InstanceInfo is a clean, engine-normalized snapshot of a Cloud SQL instance.
type InstanceInfo struct {
	ConnectionName        string          `json:"connectionName"`
	Project               string          `json:"project"`
	Region                string          `json:"region"`
	Name                  string          `json:"name"`
	DatabaseVersion       string          `json:"databaseVersion"`
	Engine                instance.Engine `json:"engine"`
	State                 string          `json:"state"`
	Tier                  string          `json:"tier"`
	Edition               string          `json:"edition,omitempty"`
	AvailabilityType      string          `json:"availabilityType,omitempty"`
	PublicIP              string          `json:"publicIP,omitempty"`
	PrivateIP             string          `json:"privateIP,omitempty"`
	PSCEnabled            bool            `json:"pscEnabled"`
	PSCDnsName            string          `json:"pscDnsName,omitempty"`
	RequireSSL            bool            `json:"requireSSL"`
	SSLMode               string          `json:"sslMode,omitempty"`
	IAMAuthEnabled        bool            `json:"iamAuthEnabled"`
	BackupsEnabled        bool            `json:"backupsEnabled"`
	PITREnabled           bool            `json:"pitrEnabled"`
	BackupRetentionCount  int64             `json:"backupRetentionCount,omitempty"`
	TransactionLogDays    int64             `json:"transactionLogDays,omitempty"`
	DiskSizeGB            int64             `json:"diskSizeGB,omitempty"`
	DiskType              string            `json:"diskType,omitempty"`
	DiskAutoResize        bool              `json:"diskAutoResize"`
	CMEKKeyName           string            `json:"cmekKeyName,omitempty"`
	ReplicaNames          []string          `json:"replicaNames,omitempty"`
	MasterInstanceName    string            `json:"masterInstanceName,omitempty"`
	MaintenanceWindow     string            `json:"maintenanceWindow,omitempty"`
	Labels                map[string]string `json:"labels,omitempty"`
	DatabaseFlags         map[string]string `json:"databaseFlags,omitempty"`
}

// CloneRequest describes an ephemeral Cloud SQL Fast Clone / PITR branch request.
type CloneRequest struct {
	DestinationName string            `json:"destinationName"`
	PointInTime     *time.Time        `json:"pointInTime,omitempty"`
	Labels          map[string]string `json:"labels,omitempty"`
	Tier            string            `json:"tier,omitempty"`
}

// BackupInfo captures metadata for a Cloud SQL backup run.
type BackupInfo struct {
	ID          int64     `json:"id"`
	Status      string    `json:"status"` // SUCCESSFUL, RUNNING, FAILED, ENQUEUED, etc.
	Type        string    `json:"type"`   // AUTOMATED, ON_DEMAND
	Description string    `json:"description,omitempty"`
	StartTime   time.Time `json:"startTime"`
	EndTime     time.Time `json:"endTime,omitempty"`
	Location    string    `json:"location,omitempty"`
}

// OperationInfo represents a Cloud SQL long-running operation.
type OperationInfo struct {
	Name          string    `json:"name"`
	OperationType string    `json:"operationType"`
	Status        string    `json:"status"` // PENDING, RUNNING, DONE
	InsertTime    time.Time `json:"insertTime,omitempty"`
	StartTime     time.Time `json:"startTime,omitempty"`
	EndTime       time.Time `json:"endTime,omitempty"`
	User          string    `json:"user,omitempty"`
	ErrorMessage  string    `json:"errorMessage,omitempty"`
}

// TokenInfo captures a short-lived GCP OAuth2 token for IAM DB authentication.
type TokenInfo struct {
	AccessToken string    `json:"accessToken"`
	TokenType   string    `json:"tokenType"`
	Expiry      time.Time `json:"expiry"`
	Principal   string    `json:"principal,omitempty"`
}

// IdentityInfo captures the currently authenticated GCP caller principal.
type IdentityInfo struct {
	Principal        string `json:"principal"`
	Source           string `json:"source"` // adc, metadata, gcloud, env
	QuotaProject     string `json:"quotaProject,omitempty"`
	TokenValid       bool   `json:"tokenValid"`
	TokenExpiry      time.Time `json:"tokenExpiry,omitempty"`
	IsServiceAccount bool   `json:"isServiceAccount"`
}

// AdminClient abstracts all Cloud SQL Admin API interactions so every command,
// diagnostic check, and backup guard is 100% unit-testable without real GCP credentials.
type AdminClient interface {
	ListInstances(ctx context.Context, project string) ([]InstanceInfo, error)
	GetInstance(ctx context.Context, cn instance.ConnectionName) (InstanceInfo, error)
	ListBackups(ctx context.Context, cn instance.ConnectionName, limit int64) ([]BackupInfo, error)
	ListOperations(ctx context.Context, cn instance.ConnectionName, limit int64) ([]OperationInfo, error)
	TriggerBackup(ctx context.Context, cn instance.ConnectionName, description string) (OperationInfo, error)
	CloneInstance(ctx context.Context, src instance.ConnectionName, req CloneRequest) (OperationInfo, error)
	PatchInstance(ctx context.Context, cn instance.ConnectionName, tier string, labels map[string]string) (OperationInfo, error)
	DeleteInstance(ctx context.Context, cn instance.ConnectionName) (OperationInfo, error)
	CreateIAMUser(ctx context.Context, cn instance.ConnectionName, dbUser string, isServiceAccount bool) (OperationInfo, error)
	WaitOperation(ctx context.Context, project, opName string, pollInterval time.Duration) (OperationInfo, error)
	DetectIdentity(ctx context.Context) (IdentityInfo, error)
	AccessToken(ctx context.Context) (TokenInfo, error)
}
